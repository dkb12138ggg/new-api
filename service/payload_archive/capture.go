package payload_archive

import (
	"bufio"
	"context"
	"encoding/base64"
	"hash/fnv"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

type metadata struct {
	RequestID               string `json:"request_id"`
	UpstreamRequestID       string `json:"upstream_request_id,omitempty"`
	CreatedAt               int64  `json:"created_at"`
	DurationMS              int64  `json:"duration_ms"`
	UserID                  int    `json:"user_id"`
	Username                string `json:"username,omitempty"`
	TokenID                 int    `json:"token_id,omitempty"`
	TokenName               string `json:"token_name,omitempty"`
	Group                   string `json:"group,omitempty"`
	ChannelID               int    `json:"channel_id,omitempty"`
	Model                   string `json:"model,omitempty"`
	Path                    string `json:"path"`
	Format                  string `json:"format"`
	WebSocket               bool   `json:"websocket,omitempty"`
	IsStream                bool   `json:"is_stream"`
	StatusCode              int    `json:"status_code"`
	PromptTokens            int    `json:"prompt_tokens"`
	CompletionTokens        int    `json:"completion_tokens"`
	Quota                   int    `json:"quota"`
	RequestContentType      string `json:"request_content_type,omitempty"`
	RequestContentEncoding  string `json:"request_content_encoding,omitempty"`
	RequestBytes            int64  `json:"request_bytes"`
	RequestTruncated        bool   `json:"request_truncated"`
	RequestSkipped          bool   `json:"request_skipped,omitempty"`
	ResponseContentType     string `json:"response_content_type,omitempty"`
	ResponseContentEncoding string `json:"response_content_encoding,omitempty"`
	ResponseBytes           int64  `json:"response_bytes"`
	ResponseTruncated       bool   `json:"response_truncated"`
	ResponseSkipped         bool   `json:"response_skipped,omitempty"`
	Error                   string `json:"error,omitempty"`
}

type captureJob struct {
	meta              metadata
	request, response SpillBuffer
}

func (j *captureJob) cleanup() {
	j.request.cleanup()
	j.response.cleanup()
}

type chunk struct {
	bytes          []byte
	frameDirection string
	binary         bool
	next           *chunk
}

const chunkOverhead = 64

type Capture struct {
	store            *Store
	policy           system_setting.PayloadArchivePolicy
	job              *captureJob
	started          time.Time
	reader           io.ReadCloser
	retainedBytes    int64
	retainedOnDisk   bool
	stopSocket       func()
	mu               sync.Mutex
	head, tail       *chunk
	wake             chan struct{}
	finished         bool
	keep             bool
	aborted          atomic.Bool
	socket           bool
	responseType     string
	responseEncoding string
	seen             int64
	kept             int64
	responseSkipped  bool
}

type socketContextKey struct{}

func Begin(c *gin.Context, format string, socket bool) *Capture {
	return begin(c, format, socket, false)
}

// BeginRejectedMultipart captures an error returned before Relay starts.
// Reuse a body already read by validation so an early rejection need not
// wait for the client to finish uploading.
func BeginRejectedMultipart(c *gin.Context, format string) *Capture {
	return begin(c, format, false, true)
}

func begin(c *gin.Context, format string, socket, rejected bool) *Capture {
	s := current.Load()
	if s == nil {
		return nil
	}
	policy := system_setting.GetPayloadArchivePolicy()
	userID, requestID := c.GetInt("id"), c.GetString(common.RequestIdKey)
	if !policy.Enabled || rejected && !policy.IncludeError || userID <= 0 || requestID == "" || policy.SamplePercent == 0 ||
		(len(policy.Scope.UserIDs) > 0 && !slices.Contains(policy.Scope.UserIDs, userID)) {
		return nil
	}
	modelName := common.GetContextKeyString(c, constant.ContextKeyOriginalModel)
	if !socket && modelName != "" && !policy.Scope.MatchesModel(modelName) {
		return nil
	}
	if policy.SamplePercent < 100 {
		hash := fnv.New32a()
		_, _ = io.WriteString(hash, requestID)
		if hash.Sum32()%100 >= uint32(policy.SamplePercent) {
			return nil
		}
	}
	s.mu.Lock()
	if s.closing || socket && s.socketCtx.Err() != nil {
		s.mu.Unlock()
		return nil
	}
	if !reserve(&s.memory, s.cfg.MaxMemoryBytes, system_setting.PayloadArchiveScratchMemory) {
		s.mu.Unlock()
		s.dropped.Add(1)
		return nil
	}
	s.captures.Add(1)
	s.mu.Unlock()

	started := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
	if started.IsZero() {
		started = time.Now()
	}
	capture := &Capture{store: s, policy: policy, started: started, socket: socket, wake: make(chan struct{}, 1),
		job: &captureJob{request: SpillBuffer{store: s}, response: SpillBuffer{store: s},
			meta: metadata{RequestID: requestID, UserID: userID, CreatedAt: started.Unix(), Username: c.GetString("username"),
				Path: c.Request.URL.Path, Format: format, IsStream: socket, WebSocket: socket, Model: modelName}}}
	if socket {
		capture.responseType = "application/x-ndjson"
		capture.job.meta.RequestSkipped = true
		ctx, cancel := context.WithCancel(c.Request.Context())
		stop := context.AfterFunc(s.socketCtx, cancel)
		capture.stopSocket = func() { stop(); cancel() }
		c.Request = c.Request.WithContext(context.WithValue(ctx, socketContextKey{}, capture))
	} else {
		capture.job.meta.RequestContentType = c.GetHeader("Content-Type")
		capture.job.meta.RequestContentEncoding = contentEncoding(c.GetHeader("Content-Encoding"))
		// Path-routed requests (such as Gemini) may reach Relay without a
		// cached body. Load them through the same limit and replay mechanism
		// as request validation, before ingress plugins can replace the body.
		if c.Request.Body != nil && c.Request.Body != http.NoBody {
			var storage common.BodyStorage
			if rejected {
				storage, _ = common.GetContextKeyType[common.BodyStorage](c, common.KeyBodyStorage)
			} else {
				storage, _ = common.GetBodyStorage(c)
			}
			if storage != nil && storage.Size() > 0 {
				capture.job.meta.RequestBytes = storage.Size()
				counter, limit := &s.memory, s.cfg.MaxMemoryBytes
				capture.retainedOnDisk = storage.IsDisk()
				if capture.retainedOnDisk {
					counter, limit = &s.disk, s.cfg.MaxSpillDiskBytes
				}
				if reserve(counter, limit, storage.Size()) {
					capture.retainedBytes = storage.Size()
					capture.reader, _ = storage.NewReader()
				} else {
					capture.aborted.Store(true)
				}
				capture.job.meta.RequestSkipped = capture.reader == nil
			} else if storage == nil {
				capture.job.meta.RequestSkipped = true
			}
		}
		c.Writer = &CaptureResponseWriter{ResponseWriter: c.Writer, capture: capture}
	}
	go capture.run()
	return capture
}

// Close the hijacked connection when its capture context is canceled.
func (c *Capture) AttachSocket(ctx context.Context, ws *websocket.Conn) func() bool {
	if c == nil {
		return func() bool { return false }
	}
	return context.AfterFunc(ctx, func() { _ = ws.Close() })
}

// Observe copies the final routing and settlement result while the Gin
// context is still owned by the request. The archive worker never retains it.
func (c *Capture) Observe(ctx *gin.Context, isStream bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return
	}
	m := &c.job.meta
	channelID := common.GetContextKeyInt(ctx, constant.ContextKeyChannelId)
	group := common.GetContextKeyString(ctx, constant.ContextKeyUsingGroup)
	modelName := common.GetContextKeyString(ctx, constant.ContextKeyOriginalModel)
	m.IsStream = isStream || c.socket || eventStreamType(c.responseType)
	if params, ok := common.GetContextKeyType[*model.RecordConsumeLogParams](ctx, constant.ContextKeyConsumeLog); ok && params != nil {
		m.PromptTokens += params.PromptTokens
		m.CompletionTokens += params.CompletionTokens
		m.Quota += params.Quota
		channelID, group, modelName = params.ChannelId, params.Group, params.ModelName
	}
	if tokenID := common.GetContextKeyInt(ctx, constant.ContextKeyTokenId); tokenID > 0 {
		m.TokenID, m.TokenName = tokenID, ctx.GetString("token_name")
	}
	// A Responses connection can reject a later event before routing it.
	if c.socket && m.ChannelID > 0 && channelID == 0 {
		return
	}
	if upstreamID := ctx.GetString(common.UpstreamRequestIdKey); upstreamID != "" {
		m.UpstreamRequestID = upstreamID
	}
	if group != "" {
		m.Group = group
	}
	if modelName != "" {
		m.Model = modelName
	}
	m.ChannelID = channelID
}

func (c *Capture) MarkSocketError(status int, code string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.finished {
		c.job.meta.StatusCode, c.job.meta.Error = status, code
	}
}

func (c *Capture) Finish(ctx *gin.Context, status int, errorCode string) {
	if c == nil {
		return
	}
	if c.stopSocket != nil {
		defer c.stopSocket()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return
	}
	m := &c.job.meta
	if !c.socket {
		if c.responseType == "" {
			c.responseType = ctx.Writer.Header().Get("Content-Type")
			c.responseEncoding = contentEncoding(ctx.Writer.Header().Get("Content-Encoding"))
		}
		m.StatusCode = ctx.Writer.Status()
	} else if status > 0 {
		m.StatusCode = status
	} else if m.StatusCode == 0 {
		m.StatusCode = http.StatusSwitchingProtocols
	}
	m.DurationMS = time.Since(c.started).Milliseconds()
	if errorCode != "" {
		m.Error = errorCode
	}
	m.ResponseContentType = c.responseType
	m.ResponseContentEncoding = c.responseEncoding
	m.IsStream = m.IsStream || eventStreamType(c.responseType)
	m.ResponseBytes = c.seen
	m.ResponseSkipped = c.responseSkipped
	m.ResponseTruncated = !c.responseSkipped && c.seen > c.kept
	scope := c.policy.Scope
	c.keep = (c.policy.IncludeError || status < 400 && m.StatusCode < 400 && m.Error == "") &&
		(len(scope.Groups) == 0 || slices.Contains(scope.Groups, m.Group)) &&
		(len(scope.ChannelIDs) == 0 || slices.Contains(scope.ChannelIDs, m.ChannelID)) &&
		scope.MatchesModel(m.Model)
	c.finished = true
	c.notify()
}

func FromSocket(ctx context.Context) *Capture {
	capture, _ := ctx.Value(socketContextKey{}).(*Capture)
	return capture
}

func (c *Capture) Frame(direction string, kind int, data []byte) {
	if c != nil {
		c.record(data, "", direction, kind != websocket.TextMessage, "", "")
	}
}

func (c *Capture) record(data []byte, text, direction string, binary bool, contentType, encoding string) {
	if c.aborted.Load() {
		return
	}
	// Only producers and the handoff take this lock. The worker never
	// compresses, writes files or waits for storage while holding it.
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished || c.aborted.Load() {
		return
	}
	count := int64(len(data) + len(text))
	if count == 0 {
		return
	}
	if c.seen == 0 && !c.socket {
		if contentType == "" {
			if data != nil {
				contentType = http.DetectContentType(data)
			} else {
				contentType = http.DetectContentType([]byte(text[:min(len(text), 512)]))
			}
		}
		c.responseType = contentType
		c.responseEncoding = contentEncoding(encoding)
		c.responseSkipped = (c.policy.SkipBinary && binaryType(contentType)) ||
			(c.policy.StripBase64Media && c.responseEncoding != "")
	}
	previous := c.seen
	c.seen += count
	if c.responseSkipped {
		return
	}
	if limit := c.store.cfg.MaxBodyBytes; limit > 0 {
		count = min(count, limit-previous)
	}
	if count <= 0 {
		return
	}
	if direction != "" && !binary {
		count = int64(utf8PrefixLength(data, int(count)))
	}
	kept := count
	if binary && c.policy.SkipBinary {
		count = 0
	}
	if !reserve(&c.store.memory, c.store.cfg.MaxMemoryBytes, count+chunkOverhead) {
		c.aborted.Store(true)
		c.notify()
		return
	}
	entry := &chunk{frameDirection: direction, binary: binary}
	if data != nil {
		entry.bytes = slices.Clone(data[:count])
	} else {
		entry.bytes = []byte(text[:count])
	}
	if c.tail == nil {
		c.head = entry
	} else {
		c.tail.next = entry
	}
	c.tail = entry
	c.kept += kept
	c.notify()
}

func (c *Capture) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

type CaptureResponseWriter struct {
	gin.ResponseWriter
	capture *Capture
}

func (w *CaptureResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *CaptureResponseWriter) Flush()                      { w.ResponseWriter.Flush() }

func (w *CaptureResponseWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if n > 0 {
		w.capture.record(data[:n], "", "", false, w.Header().Get("Content-Type"), w.Header().Get("Content-Encoding"))
	}
	return n, err
}

func (w *CaptureResponseWriter) WriteString(text string) (int, error) {
	n, err := w.ResponseWriter.WriteString(text)
	if n > 0 {
		w.capture.record(nil, text[:n], "", false, w.Header().Get("Content-Type"), w.Header().Get("Content-Encoding"))
	}
	return n, err
}

func (c *Capture) run() {
	s := c.store
	defer s.captures.Done()
	defer s.memory.Add(-system_setting.PayloadArchiveScratchMemory)
	defer func() {
		if c.reader != nil {
			_ = c.reader.Close()
			c.reader = nil
		}
		if c.retainedOnDisk {
			s.disk.Add(-c.retainedBytes)
		} else {
			s.memory.Add(-c.retainedBytes)
		}
		c.mu.Lock()
		c.finished = true
		head := c.head
		c.head, c.tail = nil, nil
		c.mu.Unlock()
		for next := head; next != nil; next = next.next {
			s.memory.Add(-int64(len(next.bytes) + chunkOverhead))
		}
	}()
	job := c.job
	queued := false
	defer func() {
		if !queued {
			job.cleanup()
		}
	}()

	reader := &captureReader{capture: c}
	defer reader.release()
	err := writePayload(reader, &job.response, c.policy.StripBase64Media)
	if err != nil || c.aborted.Load() || s.ctx.Err() != nil {
		s.dropped.Add(1)
		s.reportStats()
		return
	}
	// The response reader observes EOF after Finish publishes the metadata.
	if !c.keep {
		return
	}
	if job.response.CloseWrite() != nil {
		s.dropped.Add(1)
		s.reportStats()
		return
	}
	if eventStreamType(job.meta.ResponseContentType) && !job.meta.ResponseSkipped {
		c.normalizeSSEResponse()
	}
	if c.writeRequest() != nil || job.request.CloseWrite() != nil {
		s.dropped.Add(1)
		s.reportStats()
		return
	}
	select {
	case s.queue <- job:
		queued = true
	default:
		s.dropped.Add(1)
		s.reportStats()
	}
}

type captureReader struct {
	capture  *Capture
	data     []byte
	frame    []byte
	binary   bool
	inFrame  bool
	reserved int64
}

func (r *captureReader) release() {
	r.capture.store.memory.Add(-r.reserved)
	r.reserved = 0
}

func (r *captureReader) Read(p []byte) (int, error) {
	c := r.capture
	for len(r.data) == 0 {
		r.data = nil
		if r.inFrame {
			if len(r.frame) == 0 {
				r.data = []byte("\"}\n")
				r.inFrame = false
				continue
			}
			// Encode one bounded fragment at a time. Use multiples of three
			// for base64 and keep complete UTF-8 runes in each text fragment.
			n := min(len(r.frame), 2046)
			if r.binary {
				r.data = base64.StdEncoding.AppendEncode(nil, r.frame[:n])
			} else {
				n = utf8PrefixLength(r.frame, n)
				quoted, err := common.Marshal(string(r.frame[:n]))
				if err != nil {
					return 0, err
				}
				r.data = quoted[1 : len(quoted)-1]
			}
			r.frame = r.frame[n:]
			continue
		}
		r.frame = nil
		r.release()
		if err := c.store.ctx.Err(); err != nil {
			return 0, err
		}
		if c.aborted.Load() {
			return 0, errCapacity
		}
		c.mu.Lock()
		next, finished := c.head, c.finished
		if next != nil {
			c.head = next.next
			if c.head == nil {
				c.tail = nil
			}
		}
		c.mu.Unlock()
		if next != nil {
			r.reserved = int64(len(next.bytes) + chunkOverhead)
			r.data = next.bytes
			if next.frameDirection != "" {
				direction, err := common.Marshal(next.frameDirection)
				if err != nil {
					return 0, err
				}
				r.data = append([]byte(`{"direction":`), direction...)
				r.binary = next.binary || !utf8.Valid(next.bytes)
				if len(next.bytes) == 0 || r.binary && c.policy.SkipBinary {
					r.data = append(r.data, "}\n"...)
				} else {
					field := `,"message":"`
					if r.binary {
						field = `,"base64":"`
					}
					r.data = append(r.data, field...)
					r.frame, r.inFrame = next.bytes, true
				}
			}
			continue
		}
		if finished {
			return 0, io.EOF
		}
		select {
		case <-c.wake:
		case <-c.store.ctx.Done():
			return 0, c.store.ctx.Err()
		}
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func binaryType(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	return strings.HasPrefix(mediaType, "audio/") || strings.HasPrefix(mediaType, "image/") || strings.HasPrefix(mediaType, "video/") || mediaType == "application/octet-stream"
}

func utf8PrefixLength(data []byte, limit int) int {
	if limit < len(data) {
		for limit > 0 && !utf8.RuneStart(data[limit]) {
			limit--
		}
	}
	return limit
}

func contentEncoding(value string) string {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "identity") {
		return ""
	}
	return value
}

func eventStreamType(value string) bool {
	mediaType, _, _ := mime.ParseMediaType(value)
	return mediaType == "text/event-stream"
}

func (c *Capture) writeRequest() error {
	if c.reader == nil {
		return nil
	}
	m := &c.job.meta
	mediaType, params, _ := mime.ParseMediaType(m.RequestContentType)
	baseType, _, _ := strings.Cut(m.RequestContentType, ";")
	multipartForm := strings.EqualFold(strings.TrimSpace(baseType), "multipart/form-data")
	if (c.policy.SkipBinary && (binaryType(mediaType) || multipartForm && !c.policy.MultipartSummary)) ||
		(m.RequestContentEncoding != "" && (c.policy.StripBase64Media || multipartForm && c.policy.MultipartSummary)) {
		m.RequestSkipped = true
		return nil
	}
	input := &cancelReader{ctx: c.store.ctx, r: c.reader}
	if c.policy.MultipartSummary && multipartForm {
		m.RequestContentType = "application/x-ndjson"
		boundary := params["boundary"]
		if boundary == "" {
			m.RequestTruncated, m.RequestSkipped = true, true
			return nil
		}
		// The standard multipart parser allows up to 10 MiB of headers per
		// part. Reserve that working space before it parses untrusted input.
		const multipartMemory = 12 << 20
		if !reserve(&c.store.memory, c.store.cfg.MaxMemoryBytes, multipartMemory) {
			return errCapacity
		}
		defer c.store.memory.Add(-multipartMemory)
		err := c.summarizeMultipart(multipart.NewReader(input, boundary), input)
		m.RequestSkipped = c.job.request.gzip == nil
		return err
	}
	var reader io.Reader = input
	if limit := c.store.cfg.MaxBodyBytes; limit > 0 && m.RequestBytes > limit {
		reader = io.LimitReader(reader, limit)
		m.RequestTruncated = true
	}
	return writePayload(reader, &c.job.request, c.policy.StripBase64Media)
}

func writePayload(r io.Reader, body *SpillBuffer, redact bool) error {
	if redact {
		return redactMedia(bufio.NewReader(r), payloadWriter{body})
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if writeErr := body.append(buf[:n]); writeErr != nil {
				return writeErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
