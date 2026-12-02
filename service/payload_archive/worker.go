package payload_archive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gofrs/flock"
)

const spoolPrefix = "new-api-payload-"

var current atomic.Pointer[Store]

func Start() error {
	if os.Getenv("PAYLOAD_S3_BUCKET") == "" && !system_setting.GetPayloadArchivePolicy().Enabled {
		return nil
	}
	cfg, err := system_setting.LoadPayloadArchiveConfig()
	if err != nil {
		return err
	}
	store, err := newStore(cfg)
	if err != nil {
		return err
	}
	current.Store(store)
	return nil
}

func Shutdown(ctx context.Context) error {
	if store := current.Swap(nil); store != nil {
		return store.shutdown(ctx)
	}
	return nil
}

func CloseSockets() {
	if store := current.Load(); store != nil {
		store.closeSockets()
	}
}

type Store struct {
	cfg          system_setting.PayloadArchiveConfig
	storage      *s3Storage
	tempDir      string
	lock         *flock.Flock
	ctx          context.Context
	cancel       context.CancelFunc
	socketCtx    context.Context
	closeSockets context.CancelFunc
	mu           sync.Mutex
	closing      bool
	captures     sync.WaitGroup
	workers      sync.WaitGroup
	queue        chan *captureJob
	memory       atomic.Int64
	disk         atomic.Int64
	dropped      atomic.Int64
	failed       atomic.Int64
	uploaded     atomic.Int64
	uploadNanos  atomic.Int64
	lastReport   atomic.Int64
	reported     atomic.Int64
}

func newStore(cfg system_setting.PayloadArchiveConfig) (*Store, error) {
	entries, err := os.ReadDir(cfg.TempDir)
	if err != nil {
		return nil, errors.New("cannot read payload archive temp directory")
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), spoolPrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		dir := filepath.Join(cfg.TempDir, entry.Name())
		lock := flock.New(filepath.Join(dir, "lock"))
		if ok, _ := lock.TryLock(); ok {
			// Keep the lock name in place until all archive data is gone.
			files, _ := os.ReadDir(dir)
			for _, file := range files {
				if strings.HasPrefix(file.Name(), "body-") && file.Type().IsRegular() {
					_ = os.Remove(filepath.Join(dir, file.Name()))
				}
			}
			_ = lock.Close()
			_ = os.Remove(filepath.Join(dir, "lock"))
			_ = os.Remove(dir)
		}
	}
	dir, err := os.MkdirTemp(cfg.TempDir, spoolPrefix)
	if err != nil {
		return nil, errors.New("cannot create payload archive spool")
	}
	lock := flock.New(filepath.Join(dir, "lock"))
	if ok, err := lock.TryLock(); !ok || err != nil {
		_ = os.RemoveAll(dir)
		return nil, errors.New("cannot lock payload archive spool")
	}
	ctx, cancel := context.WithCancel(context.Background())
	socketCtx, closeSockets := context.WithCancel(ctx)
	s := &Store{cfg: cfg, storage: newS3Storage(cfg), tempDir: dir, lock: lock, ctx: ctx, cancel: cancel,
		socketCtx: socketCtx, closeSockets: closeSockets, queue: make(chan *captureJob, cfg.QueueSize)}

	for range cfg.Workers {
		s.workers.Go(s.work)
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.reportStats()
			case <-s.ctx.Done():
				return
			}
		}
	}()
	return s, nil
}

func (s *Store) reportStats() {
	total := s.dropped.Load() + s.failed.Load() + s.uploaded.Load()
	if total == s.reported.Load() {
		return
	}
	now := time.Now().Unix()
	last := s.lastReport.Load()
	if now-last >= 60 && s.lastReport.CompareAndSwap(last, now) {
		s.reported.Store(total)
		s.logStats()
	}
}

func (s *Store) logStats() {
	common.SysLog(common.LogText("Payload archive: dropped=%d failed=%d uploaded=%d upload_ms_total=%d spool_bytes=%d memory_bytes=%d",
		s.dropped.Load(), s.failed.Load(), s.uploaded.Load(), s.uploadNanos.Load()/int64(time.Millisecond), s.disk.Load(), s.memory.Load()))
}

func (s *Store) work() {
	for job := range s.queue {
		if s.ctx.Err() != nil {
			s.dropped.Add(1)
		} else {
			started := time.Now()
			err := s.storage.upload(s.ctx, job)
			s.uploadNanos.Add(int64(time.Since(started)))
			if err != nil {
				s.failed.Add(1)
				s.reportStats()
			} else {
				s.uploaded.Add(1)
			}
		}
		job.cleanup()
	}
}

func (s *Store) shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.closeSockets()
	done := make(chan struct{})
	go func() {
		s.captures.Wait()
		close(s.queue)
		s.workers.Wait()
		close(done)
	}()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
		s.cancel()
		<-done
	}
	s.cancel()
	_ = s.lock.Close()
	cleanupErr := os.RemoveAll(s.tempDir)
	s.logStats()
	return errors.Join(err, cleanupErr)
}
