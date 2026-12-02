package payload_archive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const partSize = 5 << 20

var ErrUnavailable = errors.New("payload archive unavailable")
var ErrNotFound = errors.New("payload archive not found")
var ErrInvalidArchive = errors.New("invalid payload archive locator")

type s3Storage struct {
	client   *s3.Client
	uploader *manager.Uploader
	bucket   string
	prefix   string
}

func newS3Storage(cfg system_setting.PayloadArchiveConfig) *s3Storage {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	client := s3.New(s3.Options{
		Region:                     cfg.S3.S3Region,
		BaseEndpoint:               aws.String(cfg.S3.S3Endpoint),
		Credentials:                aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(cfg.S3.S3AccessKey, cfg.S3.S3SecretKey, "")),
		UsePathStyle:               cfg.UsePathStyle,
		Retryer:                    aws.NopRetryer{},
		HTTPClient:                 &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	uploader := manager.NewUploader(multipartClient{client}, func(u *manager.Uploader) {
		u.PartSize = partSize
		u.Concurrency = 1
	})
	return &s3Storage{client: client, uploader: uploader, bucket: cfg.S3.S3Bucket, prefix: cfg.S3.S3Prefix}
}

// The uploader calls Abort with the same context that may have timed out.
// Give that cleanup request its own short deadline.
type multipartClient struct{ *s3.Client }

func (c multipartClient) AbortMultipartUpload(ctx context.Context, input *s3.AbortMultipartUploadInput, opts ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return c.Client.AbortMultipartUpload(cleanup, input, opts...)
}

func (s *s3Storage) key(requestID string, userID int) (string, error) {
	if len(requestID) < 14 || len(requestID) > 64 || userID <= 0 {
		return "", ErrInvalidArchive
	}
	for _, ch := range requestID {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch == '-') {
			return "", ErrInvalidArchive
		}
	}
	date, err := time.Parse("20060102150405", requestID[:14])
	if err != nil {
		return "", ErrInvalidArchive
	}
	return path.Join(s.prefix, date.Format("2006/01/02"), "u_"+strconv.Itoa(userID), requestID), nil
}

func (s *s3Storage) upload(ctx context.Context, job *captureJob) error {
	prefix, err := s.key(job.meta.RequestID, job.meta.UserID)
	if err != nil {
		return err
	}
	for _, object := range []struct {
		name            string
		contentType     string
		contentEncoding string
		body            *SpillBuffer
	}{
		{"request.gz", job.meta.RequestContentType, job.meta.RequestContentEncoding, &job.request},
		{"response.gz", job.meta.ResponseContentType, job.meta.ResponseContentEncoding, &job.response},
	} {
		if object.body.size == 0 {
			continue
		}
		reader, size, err := object.body.OpenReader()
		if err != nil {
			return err
		}
		input := &s3.PutObjectInput{Bucket: &s.bucket, Key: aws.String(prefix + "/" + object.name), Body: reader,
			ContentLength: &size, ContentEncoding: aws.String("gzip"), ContentType: aws.String(object.contentType)}
		if object.contentEncoding != "" {
			input.Metadata = map[string]string{"original-content-encoding": object.contentEncoding}
		}
		err = s.put(ctx, input, reader)
		_ = reader.Close()
		if err != nil {
			return err
		}
	}
	meta, err := common.Marshal(job.meta)
	if err != nil {
		return err
	}
	reader := bytes.NewReader(meta)
	input := &s3.PutObjectInput{Bucket: &s.bucket, Key: aws.String(prefix + "/meta.json"), Body: reader,
		ContentLength: aws.Int64(int64(len(meta))), ContentType: aws.String("application/json")}
	// Publish metadata after both bodies are available.
	return s.put(ctx, input, reader)
}

func (s *s3Storage) put(ctx context.Context, input *s3.PutObjectInput, reader io.Seeker) error {
	size := aws.ToInt64(input.ContentLength)
	// Allow time for each serial part while keeping an upper bound on retries.
	parts := min(60, max(1, (size-1)/partSize+1))
	timeout := time.Duration(parts) * 30 * time.Second
	for attempt, delay := range [...]time.Duration{500 * time.Millisecond, 2 * time.Second, 0} {
		if _, err := reader.Seek(0, io.SeekStart); err != nil {
			return err
		}
		uploadCtx, cancel := context.WithTimeout(ctx, timeout)
		var err error
		if size >= partSize {
			_, err = s.uploader.Upload(uploadCtx, input)
		} else {
			_, err = s.client.PutObject(uploadCtx, input)
		}
		cancel()
		if err == nil || attempt == 2 || !retryableUpload(err) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	return nil
}

func retryableUpload(err error) bool {
	var response *smithyhttp.ResponseError
	if errors.As(err, &response) {
		status := response.HTTPStatusCode()
		return status == 429 || status >= 500
	}
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) || errors.Is(err, io.ErrUnexpectedEOF)
}

func Open(ctx context.Context, requestID string, userID int, part string) (io.ReadCloser, string, error) {
	store := current.Load()
	if store == nil {
		return nil, "", ErrUnavailable
	}
	if base, index, ok := strings.Cut(requestID, "-ws-"); ok {
		if _, err := strconv.ParseUint(index, 10, 64); err != nil {
			return nil, "", ErrInvalidArchive
		}
		requestID = base
	}
	prefix, err := store.storage.key(requestID, userID)
	if err != nil {
		return nil, "", err
	}
	var name string
	switch part {
	case "meta":
		name = "meta.json"
	case "request", "response":
		name = part + ".gz"
	default:
		return nil, "", ErrInvalidArchive
	}
	out, err := store.storage.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &store.storage.bucket, Key: aws.String(prefix + "/" + name)})
	if err != nil {
		var response *smithyhttp.ResponseError
		if errors.As(err, &response) && response.HTTPStatusCode() == http.StatusNotFound {
			return nil, "", ErrNotFound
		}
		return nil, "", ErrUnavailable
	}
	return out.Body, out.Metadata["original-content-encoding"], nil
}
