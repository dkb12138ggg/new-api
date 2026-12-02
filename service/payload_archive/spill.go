package payload_archive

import (
	"bytes"
	"compress/gzip"
	"errors"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"io"
	"os"
	"sync/atomic"
)

var errCapacity = errors.New("archive capacity exhausted")

// Reserve before allocating or writing. All callers release the reservation
// when the bytes are discarded or the spool file is removed.
func reserve(counter *atomic.Int64, maxBytes, size int64) bool {
	for {
		used := counter.Load()
		if size > maxBytes-used {
			return false
		}
		if counter.CompareAndSwap(used, used+size) {
			return true
		}
	}
}

// SpillBuffer keeps gzip output in memory until the configured threshold and
// then appends to a private file. Its single writer owns the compressor.
type SpillBuffer struct {
	store  *Store
	gzip   *gzip.Writer
	memory []byte
	file   *os.File
	size   int64
}

func (s *SpillBuffer) append(data []byte) error {
	if s.gzip == nil {
		if !reserve(&s.store.memory, s.store.cfg.MaxMemoryBytes, system_setting.PayloadArchiveGzipMemory) {
			return errCapacity
		}
		s.gzip = gzip.NewWriter(s)
	}
	_, err := s.gzip.Write(data)
	return err
}

// Write accepts compressed bytes from gzip.Writer.
func (s *SpillBuffer) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	incoming := int64(len(data))
	if s.file == nil && s.size+incoming <= s.store.cfg.MemoryThreshold {
		if missing := int(s.size+incoming) - cap(s.memory); missing > 0 {
			capacity := int(min(s.store.cfg.MemoryThreshold, max(4096, int64(cap(s.memory))*2, s.size+incoming)))
			if reserve(&s.store.memory, s.store.cfg.MaxMemoryBytes, int64(capacity)) {
				memory := make([]byte, len(s.memory), capacity)
				copy(memory, s.memory)
				s.store.memory.Add(-int64(cap(s.memory)))
				s.memory = memory
			}
		}
		if cap(s.memory)-len(s.memory) >= len(data) {
			s.memory = append(s.memory, data...)
			s.size += incoming
			return len(data), nil
		}
	}
	if s.file == nil {
		if !reserve(&s.store.disk, s.store.cfg.MaxSpillDiskBytes, s.size+incoming) {
			return 0, errCapacity
		}
		file, err := os.CreateTemp(s.store.tempDir, "body-*")
		if err != nil {
			s.store.disk.Add(-(s.size + incoming))
			return 0, err
		}
		s.file = file
		if _, err := file.Write(s.memory); err != nil {
			s.store.disk.Add(-incoming)
			return 0, err
		}
		s.store.memory.Add(-int64(cap(s.memory)))
		s.memory = nil
	} else if !reserve(&s.store.disk, s.store.cfg.MaxSpillDiskBytes, incoming) {
		return 0, errCapacity
	}
	n, err := s.file.Write(data)
	s.size += int64(n)
	s.store.disk.Add(int64(n) - incoming)
	return n, err
}

func (s *SpillBuffer) CloseWrite() error {
	if s.gzip == nil {
		return nil
	}
	err := s.gzip.Close()
	s.gzip = nil
	s.store.memory.Add(-system_setting.PayloadArchiveGzipMemory)
	if s.file != nil {
		err = errors.Join(err, s.file.Close())
	}
	return err
}

type readSeekCloser interface {
	io.ReadCloser
	io.Seeker
}

type memoryReader struct{ *bytes.Reader }

func (memoryReader) Close() error { return nil }

func (s *SpillBuffer) OpenReader() (readSeekCloser, int64, error) {
	if s.file == nil {
		return memoryReader{bytes.NewReader(s.memory)}, s.size, nil
	}
	file, err := os.Open(s.file.Name())
	return file, s.size, err
}

func (s *SpillBuffer) cleanup() {
	if s.gzip != nil {
		s.gzip = nil
		s.store.memory.Add(-system_setting.PayloadArchiveGzipMemory)
	}
	if s.file != nil {
		_ = s.file.Close()
		if err := os.Remove(s.file.Name()); err == nil || errors.Is(err, os.ErrNotExist) {
			s.store.disk.Add(-s.size)
		}
	}
	s.store.memory.Add(-int64(cap(s.memory)))
	s.memory = nil
}
