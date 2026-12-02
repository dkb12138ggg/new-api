package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service/payload_archive"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogPayloadPreviewAndDownload(t *testing.T) {
	require.NoError(t, i18n.Init())
	const id = "20261202000000" // Object lookup uses the date prefix.
	const previewLimit = 256 << 10
	text := strings.Repeat("x", previewLimit-1) + "归档"
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, err := io.WriteString(writer, text)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	body := zipped.Bytes()
	badChecksum := bytes.Clone(body)
	badChecksum[len(badChecksum)-8] ^= 1
	uploadedMeta := make(chan []byte, 1)
	objectStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/meta.json") {
				uploadedMeta <- data
			}
			return
		}
		data := body
		switch {
		case strings.Contains(r.URL.Path, id+"early"):
			data = body[:10]
		case strings.Contains(r.URL.Path, id+"late"):
			data = badChecksum
		case strings.Contains(r.URL.Path, id+"encoded"):
			w.Header().Set("X-Amz-Meta-Original-Content-Encoding", "deflate")
		}
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(data)
	}))
	defer objectStore.Close()
	for key, value := range map[string]string{
		"PAYLOAD_S3_ENDPOINT":       objectStore.URL,
		"PAYLOAD_S3_BUCKET":         "payload-tests",
		"PAYLOAD_S3_REGION":         "us-east-1",
		"PAYLOAD_S3_ACCESS_KEY":     "archive-test",
		"PAYLOAD_S3_SECRET_KEY":     "archive-test-local-only",
		"PAYLOAD_S3_USE_PATH_STYLE": "true",
		"PAYLOAD_TEMP_DIR":          t.TempDir(),
	} {
		t.Setenv(key, value)
	}
	policy := system_setting.GetPayloadArchivePolicy()
	t.Cleanup(func() { system_setting.SetPayloadArchivePolicy(policy) })
	system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{
		Enabled: true, IncludeError: true, MultipartSummary: true, SamplePercent: 100,
	})
	require.NoError(t, payload_archive.Start())
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.NoError(t, payload_archive.Shutdown(ctx))
	}()

	var panicLog bytes.Buffer
	common.LogWriterMu.Lock()
	previousLog := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &panicLog
	common.LogWriterMu.Unlock()
	defer func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = previousLog
		common.LogWriterMu.Unlock()
	}()
	engine := gin.New()
	engine.Use(middleware.PanicRecover())
	engine.GET("/log/:request_id/payload", GetLogPayload)
	engine.POST("/v1/images/edits", middleware.BodyStorageCleanup(), func(c *gin.Context) {
		c.Set("id", 42)
		c.Set(common.RequestIdKey, id+"invalid")
	}, middleware.ArchiveMultipartErrors(types.RelayFormatOpenAIImage), middleware.Distribute(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	server := httptest.NewServer(engine)
	defer server.Close()

	for _, tc := range []struct {
		name, suffix                  string
		download                      bool
		status                        int
		wantBody, contentDisposition  string
		previewTruncated, interrupted bool
	}{
		{name: "UTF-8 boundary", status: 200, wantBody: text[:previewLimit-1], previewTruncated: true},
		{name: "complete download", download: true, status: 200, wantBody: text, contentDisposition: ".txt"},
		{name: "before write", suffix: "early", download: true, status: 502},
		{name: "after write", suffix: "late", download: true, status: 200, interrupted: true, contentDisposition: ".txt"},
		{name: "encoded preview", suffix: "encoded", status: 415},
		{name: "encoded download", suffix: "encoded", download: true, status: 200, wantBody: text, contentDisposition: ".bin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := server.URL + "/log/" + id + tc.suffix + "/payload?user_id=2&part=response"
			if tc.download {
				url += "&download=1"
			}
			req, err := http.NewRequest(http.MethodGet, url, nil)
			require.NoError(t, err)
			req.Header.Set("Cookie", "test_session=preview-test")
			response, err := server.Client().Do(req)
			require.NoError(t, err)
			defer response.Body.Close()
			assert.Equal(t, tc.status, response.StatusCode)
			assert.Equal(t, tc.previewTruncated, response.Header.Get("X-Payload-Preview-Truncated") == "true")
			disposition := response.Header.Get("Content-Disposition")
			if tc.contentDisposition != "" {
				assert.Contains(t, disposition, tc.contentDisposition+`"`)
			} else {
				assert.Empty(t, disposition)
			}
			content, err := io.ReadAll(response.Body)
			if tc.interrupted {
				assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
				assert.NotEmpty(t, content)
			} else {
				require.NoError(t, err)
				assert.True(t, tc.wantBody == string(content), "response body differs")
			}
		})
	}
	common.LogWriterMu.Lock()
	logs := panicLog.String()
	common.LogWriterMu.Unlock()
	assert.Empty(t, logs)

	t.Run("multipart rejected before relay", func(t *testing.T) {
		response, err := server.Client().Post(server.URL+"/v1/images/edits", "multipart/form-data", strings.NewReader("invalid form"))
		require.NoError(t, err)
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusBadRequest, response.StatusCode, "%s", data)
		select {
		case data := <-uploadedMeta:
			var archived struct {
				StatusCode       int   `json:"status_code"`
				RequestSkipped   bool  `json:"request_skipped"`
				RequestTruncated bool  `json:"request_truncated"`
				ResponseBytes    int64 `json:"response_bytes"`
			}
			require.NoError(t, common.Unmarshal(data, &archived))
			assert.Equal(t, http.StatusBadRequest, archived.StatusCode)
			assert.True(t, archived.RequestSkipped)
			assert.True(t, archived.RequestTruncated)
			assert.Positive(t, archived.ResponseBytes)
		case <-time.After(3 * time.Second):
			t.Fatal("archive metadata was not uploaded")
		}
	})
}
