package payload_archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func archiveFixture(t *testing.T, endpoint string, size int) *Store {
	t.Helper()
	cfg := system_setting.PayloadArchiveConfig{
		S3: system_setting.TaskArtifactStoreConfig{S3Endpoint: endpoint, S3Region: "us-east-1", S3Bucket: "payload-tests",
			S3AccessKey: "payloadtest", S3SecretKey: "payloadtest-local-only", S3Prefix: "payloads"},
		UsePathStyle: true, TempDir: t.TempDir(), QueueSize: size, Workers: 1,
		MemoryThreshold: 8 << 10, MaxMemoryBytes: 32 << 20, MaxSpillDiskBytes: 32 << 20, MaxBodyBytes: 50 << 20,
	}
	store, err := newStore(cfg)
	require.NoError(t, err)
	policy := system_setting.GetPayloadArchivePolicy()
	previous := current.Swap(store)
	system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{Enabled: true, IncludeError: true, SamplePercent: 100})
	t.Cleanup(func() {
		current.Store(previous)
		system_setting.SetPayloadArchivePolicy(policy)
		store.mu.Lock()
		closing := store.closing
		store.mu.Unlock()
		if !closing {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = store.shutdown(ctx)
		}
	})
	return store
}

func archiveContext(t *testing.T, writer http.ResponseWriter, body string) *gin.Context {
	t.Helper()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(common.RequestIdKey, common.NewRequestId())
	c.Set("id", 42)
	if body != "" {
		_, err := common.GetBodyStorage(c)
		require.NoError(t, err)
	}
	return c
}

func TestArchiveDoesNotWaitForUploadAndDropsWhenFull(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer storage.Close()
	defer close(release)
	store := archiveFixture(t, storage.URL, 1)

	// A stalled PUT and a full upload queue still allow new captures.
	archive := func() *gin.Context {
		c := archiveContext(t, httptest.NewRecorder(), "")
		capture := Begin(c, "openai", false)
		require.NotNil(t, capture)
		_, err := c.Writer.Write([]byte("first SSE event"))
		require.NoError(t, err)
		capture.Finish(c, 0, "")
		return c
	}
	archive()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("upload never reached storage")
	}
	store.captures.Wait()
	archive()
	store.captures.Wait()
	open := archiveContext(t, httptest.NewRecorder(), "")
	system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{Enabled: true, SamplePercent: 100})
	openCapture := Begin(open, "openai", false)
	require.NotNil(t, openCapture)
	defer openCapture.Finish(open, http.StatusBadRequest, "")
	writer := httptest.NewRecorder()
	c := archiveContext(t, writer, "")
	capture := Begin(c, "openai", false)
	require.NotNil(t, capture)
	_, err := c.Writer.WriteString("data: hello\n\n")
	require.NoError(t, err)
	c.Writer.Flush()
	assert.Equal(t, "data: hello\n\n", writer.Body.String())
	assert.True(t, writer.Flushed)
	capture.Finish(c, 0, "")
	openCapture.Finish(open, http.StatusBadRequest, "")
	store.captures.Wait()
	assert.EqualValues(t, 1, store.dropped.Load())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, store.shutdown(ctx), context.DeadlineExceeded)
	assert.Zero(t, store.memory.Load())
	assert.Zero(t, store.disk.Load())
	_, err = os.Stat(store.tempDir)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestArchiveLimitsAndRedactsWithoutChangingClientResponse(t *testing.T) {
	store := archiveFixture(t, "http://127.0.0.1:1", 1)
	store.cfg.MaxSpillDiskBytes = 40
	store.cfg.MemoryThreshold = 1
	spill := &SpillBuffer{store: store}
	require.NoError(t, spill.append([]byte("hello archive")))
	require.NoError(t, spill.CloseWrite())
	assert.Positive(t, store.disk.Load())
	spill.cleanup()
	assert.Zero(t, store.disk.Load())
	tooLarge := &SpillBuffer{store: store}
	require.NoError(t, tooLarge.append(bytes.Repeat([]byte("hello payload archive"), 256)))
	require.ErrorIs(t, tooLarge.CloseWrite(), errCapacity)
	assert.LessOrEqual(t, store.disk.Load(), store.cfg.MaxSpillDiskBytes)
	tooLarge.cleanup()
	assert.Zero(t, store.disk.Load())

	store.cfg.MaxSpillDiskBytes = 1 << 20
	system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{Enabled: true, SamplePercent: 100, StripBase64Media: true})
	original := `{"media":"data:image/png;base64,` + strings.Repeat("a", 16384) + `","message":"hello"}`
	want := `{"media":"[data:image/png base64 16384 characters]","message":"hello"}`
	redacted := &SpillBuffer{store: store}
	require.NoError(t, writePayload(strings.NewReader(original), redacted, true))
	require.NoError(t, redacted.CloseWrite())
	reader, _, err := redacted.OpenReader()
	require.NoError(t, err)
	assert.Equal(t, want, readGzip(t, reader))
	require.NoError(t, reader.Close())
	redacted.cleanup()
	assert.Zero(t, store.memory.Load())
}

func TestArchiveSSEStoresNonStreamingResponse(t *testing.T) {
	const chatStart = "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1733800000,\"model\":\"gpt-4o\",\"choices\":[\n" +
		"data: {\"index\":1,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\"}}]}}," +
		"{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"API 是\"},\"logprobs\":{\"content\":[{\"token\":\"API\"}]},\"finish_reason\":null}]}\r\n\r\n"
	const chatEnd = `data: {"object":"chat.completion.chunk","choices":[{"index":1,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"key\":1}"}}]},"finish_reason":"tool_calls"},{"index":0,"delta":{"content":"接口。"},"logprobs":{"content":[{"token":"接口"}]},"finish_reason":"stop"}]}` + "\r\r"
	const chatUsage = `data: {"object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":28,"completion_tokens":19,"total_tokens":47,"completion_tokens_details":{"reasoning_tokens":5}}}` + "\n\n"
	const response = `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"接口。"}]}]}`
	type uploadedObject struct {
		path string
		body []byte
	}
	uploads := make(chan uploadedObject, 2)
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		uploads <- uploadedObject{path: r.URL.Path, body: body}
		w.WriteHeader(http.StatusOK)
	}))
	defer storage.Close()
	store := archiveFixture(t, storage.URL, 1)
	for _, tc := range []struct {
		name, format, stream, want string
		limit                      int64
	}{
		{
			name: "chat choices and final usage", format: "openai", stream: chatStart + chatEnd + chatUsage + "data: [DONE]\n\n",
			want: `{"id":"chatcmpl-1","object":"chat.completion","created":1733800000,"model":"gpt-4o","choices":[
				{"index":0,"message":{"role":"assistant","content":"API 是接口。"},"logprobs":{"content":[{"token":"API"},{"token":"接口"}]},"finish_reason":"stop"},
				{"index":1,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"key\":1}"}}]},"logprobs":null,"finish_reason":"tool_calls"}],
				"usage":{"prompt_tokens":28,"completion_tokens":19,"total_tokens":47,"completion_tokens_details":{"reasoning_tokens":5}}}`,
		},
		{
			name: "cut off chat event", format: "openai", stream: chatStart + chatEnd, limit: int64(len(chatStart) + 128),
			want: `{"id":"chatcmpl-1","object":"chat.completion","created":1733800000,"model":"gpt-4o","choices":[
				{"index":0,"message":{"role":"assistant","content":"API 是"},"logprobs":{"content":[{"token":"API"}]},"finish_reason":null},
				{"index":1,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{"}}]},"logprobs":null,"finish_reason":null}]}`,
		},
		{
			name: "responses final object", format: "openai_responses", want: response,
			stream: "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"接口。\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n",
		},
		{
			name: "unrecognized event is preserved", format: "openai", stream: "event: custom\ndata: {\"type\":\"custom\"}\n\n",
			want: `[{"event":"custom","data":{"type":"custom"}}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store.cfg.MaxBodyBytes = tc.limit
			writer := httptest.NewRecorder()
			c := archiveContext(t, writer, "")
			capture := Begin(c, tc.format, false)
			require.NotNil(t, capture)
			c.Writer.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, err := c.Writer.WriteString(tc.stream)
			require.NoError(t, err)
			c.Writer.Flush()
			capture.Finish(c, 0, "")
			assert.True(t, writer.Flushed)
			assert.Equal(t, tc.stream, writer.Body.String())
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for range 2 {
				select {
				case object := <-uploads:
					if strings.HasSuffix(object.path, "/response.gz") {
						assert.JSONEq(t, tc.want, readGzip(t, bytes.NewReader(object.body)))
					} else {
						require.True(t, strings.HasSuffix(object.path, "/meta.json"))
						var m metadata
						require.NoError(t, common.Unmarshal(object.body, &m))
						assert.True(t, m.IsStream)
						assert.Equal(t, "application/json", m.ResponseContentType)
						assert.EqualValues(t, len(tc.stream), m.ResponseBytes)
						assert.Equal(t, tc.limit > 0, m.ResponseTruncated)
					}
				case <-ctx.Done():
					t.Fatal("response archive upload did not arrive")
				}
			}
			store.captures.Wait()
		})
	}
}

func TestArchiveMultipartRoundTrip(t *testing.T) {
	endpoint := os.Getenv("TEST_PAYLOAD_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("TEST_PAYLOAD_S3_ENDPOINT is not configured")
	}
	store := archiveFixture(t, endpoint, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := store.storage.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &store.storage.bucket})
	var listErr error
	if err != nil {
		_, listErr = store.storage.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &store.storage.bucket})
	}
	require.NoError(t, listErr)

	previousDisk := common.GetDiskCacheConfig()
	common.SetDiskCacheConfig(common.DiskCacheConfig{Enabled: true, ThresholdMB: 1, MaxSizeMB: 32, Path: t.TempDir()})
	t.Cleanup(func() { common.SetDiskCacheConfig(previousDisk) })
	request := `{"messages":[{"role":"user","content":"` + strings.Repeat("hello archive ", 150000) + `"}]}`
	c := archiveContext(t, httptest.NewRecorder(), request)
	requestStorage, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	require.True(t, requestStorage.IsDisk())
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	capture := Begin(c, "openai", false)
	require.NotNil(t, capture)
	common.CleanupBodyStorage(c)
	var expected bytes.Buffer
	expected.WriteByte('[')
	var responseBytes int64
	// Deterministic incompressible SSE data leaves more than one S3 part.
	rng := rand.NewChaCha8([32]byte{1})
	data := make([]byte, 24<<10)
	for index := range 400 {
		_, _ = rng.Read(data)
		line := fmt.Appendf(nil, "data: \"%x\"\n\n", data)
		responseBytes += int64(len(line))
		_, err := c.Writer.Write(line)
		require.NoError(t, err)
		c.Writer.Flush()
		if index > 0 {
			expected.WriteByte(',')
		}
		_, err = fmt.Fprintf(&expected, `{"data":"%x"}`, data)
		require.NoError(t, err)
	}
	expected.WriteByte(']')
	capture.Observe(c, true)
	capture.Finish(c, 0, "")
	require.NoError(t, store.shutdown(ctx))
	prefix, err := store.storage.key(c.GetString(common.RequestIdKey), c.GetInt("id"))
	require.NoError(t, err)
	for part, want := range map[string]string{"request": request, "response": expected.String()} {
		object, err := store.storage.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &store.storage.bucket, Key: aws.String(prefix + "/" + part + ".gz")})
		require.NoError(t, err)
		assert.Equal(t, "gzip", aws.ToString(object.ContentEncoding))
		if part == "response" {
			assert.Greater(t, aws.ToInt64(object.ContentLength), int64(partSize))
		}
		assert.True(t, want == readGzip(t, object.Body), "%s bytes changed", part)
		require.NoError(t, object.Body.Close())
	}
	object, err := store.storage.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &store.storage.bucket, Key: aws.String(prefix + "/meta.json")})
	require.NoError(t, err)
	defer object.Body.Close()
	var m metadata
	require.NoError(t, common.DecodeJson(object.Body, &m))
	assert.True(t, m.IsStream)
	assert.EqualValues(t, responseBytes, m.ResponseBytes)
	assert.Equal(t, "application/json", m.ResponseContentType)
	assert.False(t, m.ResponseTruncated)
	assert.Zero(t, store.disk.Load())
	assert.Zero(t, store.memory.Load())
	_, err = os.Stat(store.tempDir)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func readGzip(t *testing.T, r io.Reader) string {
	t.Helper()
	gzipReader, err := gzip.NewReader(r)
	require.NoError(t, err)
	defer gzipReader.Close()
	body, err := io.ReadAll(gzipReader)
	require.NoError(t, err)
	return string(body)
}

func TestArchiveMultipartSummaryPreservesResponseAndLaterFields(t *testing.T) {
	type object struct {
		path string
		body []byte
	}
	uploads := make(chan object, 3)
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		uploads <- object{path: r.URL.Path, body: body}
		w.WriteHeader(http.StatusOK)
	}))
	defer storage.Close()
	store := archiveFixture(t, storage.URL, 4)
	store.cfg.MaxBodyBytes = 1024
	system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{
		Enabled: true, IncludeError: true, SamplePercent: 100, SkipBinary: true, MultipartSummary: true,
	})
	const fileContents = 200 * 1024
	var raw bytes.Buffer
	form := multipart.NewWriter(&raw)
	file, err := form.CreateFormFile("file", "image.png")
	require.NoError(t, err)
	_, err = io.WriteString(file, strings.Repeat("x", fileContents))
	require.NoError(t, err)
	require.NoError(t, form.WriteField("model", "test-model"))
	require.NoError(t, form.WriteField("prompt", "描述"))
	require.NoError(t, form.Close())
	for _, tc := range []struct {
		name, contentType, body string
		wantFields              []multipartField
		truncated               bool
	}{
		{"full body", form.FormDataContentType(), raw.String(), []multipartField{
			{Name: "file", FileName: "image.png", ContentType: "application/octet-stream", Size: fileContents},
			{Name: "model", Value: aws.String("test-model"), Size: 10},
			{Name: "prompt", Value: aws.String("描述"), Size: 6},
		}, false},
		{"file ends early", form.FormDataContentType(), raw.String()[:1024], nil, true},
		{"field ends early", form.FormDataContentType(), raw.String()[:strings.LastIndex(raw.String(), "描述")+len("描述")], []multipartField{
			{Name: "file", FileName: "image.png", ContentType: "application/octet-stream", Size: fileContents},
			{Name: "model", Value: aws.String("test-model"), Size: 10},
			{Name: "prompt", Value: aws.String("描述"), Size: 6, Truncated: true},
		}, true},
		{"missing boundary", "multipart/form-data", raw.String(), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := archiveContext(t, httptest.NewRecorder(), tc.body)
			c.Request.Header.Set("Content-Type", tc.contentType)
			capture := Begin(c, "openai", false)
			require.NotNil(t, capture)
			c.Writer.WriteHeader(http.StatusBadRequest)
			_, err := c.Writer.WriteString("invalid request")
			require.NoError(t, err)
			capture.Finish(c, http.StatusBadRequest, "invalid_request")
			common.CleanupBodyStorage(c)
			store.captures.Wait()
			prefix, err := store.storage.key(c.GetString(common.RequestIdKey), c.GetInt("id"))
			require.NoError(t, err)
			prefix = "/" + store.storage.bucket + "/" + prefix
			objects := make(map[string][]byte)
			for objects[prefix+"/meta.json"] == nil {
				select {
				case out := <-uploads:
					objects[out.path] = out.body
				case <-time.After(time.Second):
					t.Fatal("archive metadata was not uploaded")
				}
			}
			var meta metadata
			require.NoError(t, common.Unmarshal(objects[prefix+"/meta.json"], &meta))
			assert.Equal(t, "invalid request", readGzip(t, bytes.NewReader(objects[prefix+"/response.gz"])))
			assert.Equal(t, tc.truncated, meta.RequestTruncated)
			assert.EqualValues(t, len(tc.body), meta.RequestBytes)
			if tc.name == "missing boundary" {
				assert.True(t, meta.RequestSkipped)
				assert.Empty(t, objects[prefix+"/request.gz"])
				return
			}
			summary := readGzip(t, bytes.NewReader(objects[prefix+"/request.gz"]))
			assert.LessOrEqual(t, len(summary), int(store.cfg.MaxBodyBytes))
			var fields []multipartField
			for line := range strings.SplitSeq(strings.TrimSpace(summary), "\n") {
				var field multipartField
				require.NoError(t, common.UnmarshalJsonStr(line, &field))
				fields = append(fields, field)
			}
			if tc.wantFields == nil {
				require.Len(t, fields, 1)
				assert.True(t, fields[0].Truncated)
				assert.Positive(t, fields[0].Size)
			} else {
				assert.Equal(t, tc.wantFields, fields)
			}
		})
	}
}

func TestArchiveWebSocketShutdownKeepsRoutedSessionAndUTF8(t *testing.T) {
	var objectsMu sync.Mutex
	objects := make(map[string][]byte)
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		objectsMu.Lock()
		objects[r.URL.Path] = body
		objectsMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer storage.Close()
	store := archiveFixture(t, storage.URL, 1)
	// This frame fits the capture memory budget, but len(frame)*8 does not.
	message := strings.Repeat("line\\\n界", 1<<20)
	store.cfg.MaxBodyBytes = int64(len(message) - 1)
	system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{
		Enabled: true, SamplePercent: 100, IncludeError: true, SkipBinary: true,
		Scope: system_setting.PayloadArchiveScope{Models: []string{"in-scope"}, ExcludeModels: []string{"excluded"}, Groups: []string{"default"}, ChannelIDs: []int{12}},
	})
	for _, name := range []string{"out-of-scope", "excluded"} {
		c := archiveContext(t, httptest.NewRecorder(), "")
		common.SetContextKey(c, constant.ContextKeyOriginalModel, name)
		assert.Nil(t, Begin(c, "openai", false))
	}
	assert.Zero(t, store.memory.Load())
	engine := gin.New()
	ready := make(chan string, 1)
	engine.GET("/v1/responses", func(c *gin.Context) {
		requestID := common.NewRequestId()
		c.Set("id", 42)
		c.Set(common.RequestIdKey, requestID)
		capture := Begin(c, "responses", true)
		if capture == nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		defer capture.Finish(c, 0, "")
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		defer capture.AttachSocket(c.Request.Context(), ws)()
		common.SetContextKey(c, constant.ContextKeyOriginalModel, "in-scope")
		common.SetContextKey(c, constant.ContextKeyChannelId, 12)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
		c.Set(common.UpstreamRequestIdKey, "upstream-id")
		capture.Observe(c, true)
		child, _ := gin.CreateTestContext(httptest.NewRecorder())
		common.SetContextKey(child, constant.ContextKeyOriginalModel, "excluded")
		capture.Observe(child, true)
		capture.MarkSocketError(http.StatusBadRequest, "invalid_request")
		capture.Frame("response", websocket.TextMessage, []byte(message))
		ready <- requestID
		_, _, _ = ws.ReadMessage()
	})
	socket := httptest.NewServer(engine)
	defer socket.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(socket.URL, "http")+"/v1/responses", nil)
	require.NoError(t, err)
	defer conn.Close()
	var requestID string
	select {
	case requestID = <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("WebSocket capture did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, store.shutdown(ctx))
	prefix, err := store.storage.key(requestID, 42)
	require.NoError(t, err)
	prefix = "/" + store.storage.bucket + "/" + prefix
	objectsMu.Lock()
	defer objectsMu.Unlock()
	var meta metadata
	require.NoError(t, common.Unmarshal(objects[prefix+"/meta.json"], &meta))
	assert.Equal(t, "upstream-id", meta.UpstreamRequestID)
	assert.Equal(t, "in-scope", meta.Model)
	assert.Equal(t, "default", meta.Group)
	assert.Equal(t, 12, meta.ChannelID)
	assert.Equal(t, http.StatusBadRequest, meta.StatusCode)
	assert.True(t, meta.ResponseTruncated)
	assert.EqualValues(t, len(message), meta.ResponseBytes)
	var frame struct {
		Direction string `json:"direction"`
		Message   string `json:"message"`
	}
	body := readGzip(t, bytes.NewReader(objects[prefix+"/response.gz"]))
	require.NoError(t, common.UnmarshalJsonStr(body, &frame))
	assert.Equal(t, "response", frame.Direction)
	assert.True(t, frame.Message == strings.TrimSuffix(message, "界"), "frame content changed")
	assert.Zero(t, store.memory.Load())
}
