package payload_archive

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
)

type archivedSSEEvent struct {
	Event string            `json:"event,omitempty"`
	Data  common.RawMessage `json:"data"`
}

func (c *Capture) normalizeSSEResponse() {
	if c.job.meta.ResponseContentEncoding != "" {
		return
	}
	response := &c.job.response
	reader, _, err := response.OpenReader()
	if err != nil {
		return
	}
	sseReader, err := gzip.NewReader(reader)
	if err != nil {
		_ = reader.Close()
		return
	}
	normalized := SpillBuffer{store: c.store}
	meta := &c.job.meta
	truncated, normalizeErr := c.writeSSEArchive(reader, sseReader, &normalized)
	normalizeErr = errors.Join(normalizeErr, sseReader.Close(), reader.Close())
	if normalizeErr == nil {
		normalizeErr = normalized.CloseWrite()
	}
	if normalizeErr != nil {
		normalized.cleanup()
		return
	}

	response.cleanup()
	c.job.response = normalized
	meta.ResponseContentType = "application/json"
	meta.ResponseTruncated = meta.ResponseTruncated || truncated
}

var errUnmergeableSSE = errors.New("cannot merge SSE into a response object")

func (c *Capture) writeSSEArchive(compressed readSeekCloser, source *gzip.Reader, destination *SpillBuffer) (bool, error) {
	meta, store := &c.job.meta, c.store
	limit := store.cfg.MaxBodyBytes
	input := &cancelReader{ctx: store.ctx, r: source}
	var chat chatArchive
	var finalResponse common.RawMessage
	var merge func(string, string) error
	switch types.RelayFormat(meta.Format) {
	case types.RelayFormatOpenAI:
		merge = chat.addChunk
	case types.RelayFormatOpenAIResponses:
		merge = func(_ string, payload string) error {
			var event struct {
				Type     string            `json:"type"`
				Response common.RawMessage `json:"response"`
			}
			if err := common.UnmarshalJsonStr(payload, &event); err != nil {
				return errUnmergeableSSE
			}
			switch event.Type {
			case "response.completed", "response.done", "response.incomplete", "response.failed":
				var response struct {
					Output common.RawMessage `json:"output"`
				}
				if common.Unmarshal(event.Response, &response) == nil && common.GetJsonType(response.Output) == "array" {
					finalResponse = event.Response
				}
			}
			return nil
		}
	}
	if merge != nil {
		var reserved int64
		defer func() { store.memory.Add(-reserved) }()
		err := scanSSE(input, meta.ResponseTruncated, limit, func(event, payload string) error {
			// Account for decoded chunks, accumulated fields and JSON output.
			size := 4 * int64(len(payload))
			if !reserve(&store.memory, store.cfg.MaxMemoryBytes, size) {
				return errUnmergeableSSE
			}
			reserved += size
			return merge(event, payload)
		})
		if err == nil && len(chat.choices) != 0 {
			finalResponse, err = chat.response()
		}
		if err == nil && len(finalResponse) != 0 && (limit == 0 || int64(len(finalResponse)) <= limit) {
			return false, destination.append(finalResponse)
		}
		if err != nil && !errors.Is(err, errUnmergeableSSE) {
			return false, err
		}
		chat, finalResponse = chatArchive{}, nil
		store.memory.Add(-reserved)
		reserved = 0
		if _, err := compressed.Seek(0, io.SeekStart); err != nil {
			return false, err
		}
		if err := source.Reset(compressed); err != nil {
			return false, err
		}
	}
	return writeSSEEvents(input, destination, meta.ResponseTruncated, limit)
}

func writeSSEEvents(source io.Reader, destination *SpillBuffer, sourceTruncated bool, maxBodyBytes int64) (bool, error) {
	if err := destination.append([]byte{'['}); err != nil {
		return false, err
	}
	written := int64(1)
	emitted := false
	outputTruncated := false
	err := scanSSE(source, sourceTruncated, maxBodyBytes, func(event, payload string) error {
		var data common.RawMessage
		if err := common.Unmarshal([]byte(payload), &data); err != nil {
			var marshalErr error
			data, marshalErr = common.Marshal(payload)
			if marshalErr != nil {
				return marshalErr
			}
		}
		encoded, err := common.Marshal(archivedSSEEvent{Event: event, Data: data})
		if err != nil {
			return err
		}
		extra := int64(len(encoded) + 1)
		if emitted {
			extra++
		}
		if maxBodyBytes > 0 && written+extra > max(2, maxBodyBytes) {
			outputTruncated = true
			return io.EOF
		}
		if emitted {
			if err := destination.append([]byte{','}); err != nil {
				return err
			}
			written++
		}
		if err := destination.append(encoded); err != nil {
			return err
		}
		written += int64(len(encoded))
		emitted = true
		return nil
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if err := destination.append([]byte{']'}); err != nil {
		return false, err
	}
	return outputTruncated, nil
}

func scanSSE(source io.Reader, sourceTruncated bool, maxBodyBytes int64, emit func(event, payload string) error) error {
	var eventName string
	var dataLines []string
	flushEvent := func() error {
		event, lines := eventName, dataLines
		eventName, dataLines = "", nil
		if len(lines) == 0 {
			return nil
		}
		payload := strings.Join(lines, "\n")
		if payload == "[DONE]" {
			return nil
		}
		return emit(event, payload)
	}

	maxTokenSize := int(^uint(0) >> 1)
	if maxBodyBytes > 0 && maxBodyBytes < int64(maxTokenSize) {
		maxTokenSize = max(32<<10, int(maxBodyBytes))
	}
	bufferSize := min(32<<10, maxTokenSize)
	scanner := bufio.NewScanner(source)
	scanner.Buffer(make([]byte, bufferSize), maxTokenSize)
	scanner.Split(splitSSELines)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			if err := flushEvent(); err != nil {
				return err
			}
			continue
		}
		field, value, hasSeparator := bytes.Cut(line, []byte{':'})
		if !hasSeparator {
			value = nil
		}
		value = bytes.TrimPrefix(value, []byte{' '})
		switch string(field) {
		case "event":
			eventName = string(value)
		case "data":
			dataLines = append(dataLines, string(value))
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !sourceTruncated {
		return flushEvent()
	}
	return nil
}

func splitSSELines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for index, value := range data {
		switch value {
		case '\n':
			return index + 1, data[:index], nil
		case '\r':
			if index+1 < len(data) {
				if data[index+1] == '\n' {
					return index + 2, data[:index], nil
				}
				return index + 1, data[:index], nil
			}
			if atEOF {
				return index + 1, data[:index], nil
			}
			return 0, nil, nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
