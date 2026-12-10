package payload_archive

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

type archivedSSEEvent struct {
	Event string            `json:"event,omitempty"`
	Data  common.RawMessage `json:"data"`
}

func (c *Capture) normalizeSSEResponse() {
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
	truncated, normalizeErr := writeSSEArchive(sseReader, &normalized, c.job.meta.ResponseTruncated, c.store.cfg.MaxBodyBytes)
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
	c.job.meta.ResponseContentType = "application/json"
	c.job.meta.ResponseContentEncoding = ""
	c.job.meta.ResponseTruncated = c.job.meta.ResponseTruncated || truncated
}

func writeSSEArchive(source io.Reader, destination *SpillBuffer, sourceTruncated bool, maxBodyBytes int64) (bool, error) {
	if err := destination.append([]byte{'['}); err != nil {
		return false, err
	}
	written := int64(1)
	emitted := false
	outputTruncated := false
	stopped := false
	var eventName string
	var dataLines []string
	hasData := false

	flushEvent := func() error {
		if !hasData {
			eventName, dataLines = "", nil
			return nil
		}
		payload := ""
		if len(dataLines) == 1 {
			payload = dataLines[0]
		} else {
			payload = strings.Join(dataLines, "\n")
		}
		event := eventName
		eventName, dataLines, hasData = "", nil, false
		if payload == "[DONE]" {
			return nil
		}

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
			outputTruncated, stopped = true, true
			return nil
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
				return false, err
			}
			if stopped {
				break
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
			hasData = true
			dataLines = append(dataLines, string(value))
		}
	}
	if err := scanner.Err(); err != nil {
		return false, err
	}
	if !stopped && !sourceTruncated {
		if err := flushEvent(); err != nil {
			return false, err
		}
	}
	if err := destination.append([]byte{']'}); err != nil {
		return false, err
	}
	return outputTruncated, nil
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
