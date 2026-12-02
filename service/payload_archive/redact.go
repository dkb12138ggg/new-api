package payload_archive

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

type payloadWriter struct{ body *SpillBuffer }

func (w payloadWriter) Write(p []byte) (int, error) {
	if err := w.body.append(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Look ahead only as far as the MIME prefix. Consume the base64 alphabet
// incrementally so a single data URL can be larger than available memory.
func redactMedia(in *bufio.Reader, output io.Writer) error {
	out := bufio.NewWriterSize(output, 32<<10)
	for {
		ch, err := in.ReadByte()
		if err == io.EOF {
			return out.Flush()
		}
		if err != nil {
			return err
		}
		if ch == 'd' {
			ahead, _ := in.Peek(160)
			end := bytes.Index(ahead, []byte(";base64,"))
			if end > 4 && bytes.HasPrefix(ahead, []byte("ata:")) {
				mediaType := string(ahead[4:end])
				if binaryType(mediaType) && !strings.ContainsAny(mediaType, "\"'\\ ") {
					_, _ = in.Discard(end + len(";base64,"))
					var size int64
					for {
						next, readErr := in.ReadByte()
						if readErr != nil {
							if readErr != io.EOF {
								return readErr
							}
							break
						}
						isBase64 := next >= 'A' && next <= 'Z' ||
							next >= 'a' && next <= 'z' ||
							next >= '0' && next <= '9' ||
							next == '+' || next == '/' || next == '=' || next == '-' || next == '_'
						if !isBase64 {
							_ = in.UnreadByte()
							break
						}
						size++
					}
					if _, err := fmt.Fprintf(out, "[data:%s base64 %d characters]", mediaType, size); err != nil {
						return err
					}
					continue
				}
			}
		}
		if err := out.WriteByte(ch); err != nil {
			return err
		}
	}
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
	err error
}

func (r *cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		r.err = err
		return 0, err
	}
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

type multipartField struct {
	Name        string  `json:"name"`
	Value       *string `json:"value,omitempty"`
	FileName    string  `json:"filename,omitempty"`
	ContentType string  `json:"content_type,omitempty"`
	Size        int64   `json:"size"`
	Truncated   bool    `json:"truncated,omitempty"`
}

func (c *Capture) summarizeMultipart(reader *multipart.Reader, input *cancelReader) error {
	const fieldLimit = 64 << 10
	m := &c.job.meta
	limit := c.store.cfg.MaxBodyBytes
	var stored int64
	for {
		part, err := reader.NextRawPart()
		if err != nil {
			if err != io.EOF {
				m.RequestTruncated = true
			}
			return input.err
		}
		field := multipartField{Name: part.FormName(), FileName: part.FileName(), ContentType: part.Header.Get("Content-Type")}
		if field.FileName == "" && !binaryType(field.ContentType) {
			var value []byte
			value, err = io.ReadAll(io.LimitReader(part, fieldLimit))
			text := string(value)
			field.Value = &text
			field.Size = int64(len(value))
		}
		if err == nil {
			var remaining int64
			remaining, err = io.Copy(io.Discard, part)
			field.Size += remaining
			field.Truncated = field.Value != nil && remaining > 0
		}
		if input.err != nil {
			return input.err
		}
		field.Truncated = field.Truncated || err != nil
		m.RequestTruncated = m.RequestTruncated || field.Truncated
		line, marshalErr := common.Marshal(field)
		if marshalErr != nil {
			return marshalErr
		}
		line = append(line, '\n')
		if c.policy.StripBase64Media {
			var redacted bytes.Buffer
			if err := redactMedia(bufio.NewReader(bytes.NewReader(line)), &redacted); err != nil {
				return err
			}
			line = redacted.Bytes()
		}
		stored += int64(len(line))
		if limit > 0 && stored > limit {
			m.RequestTruncated = true
			return nil
		}
		if writeErr := c.job.request.append(line); writeErr != nil {
			return writeErr
		}
		if err != nil {
			return nil
		}
	}
}
