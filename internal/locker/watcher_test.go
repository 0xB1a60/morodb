package locker

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avast/retry-go/v5"
	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/0xB1a60/morodb/internal/objectstorage"
)

// lockerStorage only holds the locker object
type lockerStorage struct {
	objectstorage.Client

	mu   sync.Mutex
	raw  []byte
	puts int
}

func (s *lockerStorage) GetObject(context.Context, string) (*objectstorage.ObjectWithBody, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.raw == nil {
		return nil, objectstorage.ErrNoSuchKey
	}
	return &objectstorage.ObjectWithBody{
		Body: io.NopCloser(bytes.NewReader(s.raw)),
		Info: objectstorage.DetailedObjectInfo{ETag: strconv.Itoa(s.puts)},
	}, nil
}

func (s *lockerStorage) PutObject(_ context.Context, _ string, reader io.ReadSeeker, _ uint64, opts objectstorage.PutObjectOptions) error {
	raw, err := io.ReadAll(reader)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if opts.IfMatch != nil && *opts.IfMatch != strconv.Itoa(s.puts) {
		return objectstorage.ErrPreconditionFailed
	}
	s.raw = raw
	s.puts++
	return nil
}

func (s *lockerStorage) requireState(t *testing.T, puts int, watcherVersions ...uint64) {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	require.Equal(t, puts, s.puts, "writes of the locker")

	var l Locker
	require.NoError(t, sonic.Unmarshal(s.raw, &l))

	var versions []uint64
	for _, watcher := range l.Watchers {
		versions = append(versions, watcher.Version)
	}
	require.Equal(t, watcherVersions, versions)
}

func TestSetWatcher_OnlyNewWatcherIsWrittenRightAway(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		storage := &lockerStorage{}
		c := New(noop.NewMeterProvider(), storage, []retry.Option{retry.Attempts(1)})

		c.SetWatcher(1)
		synctest.Wait()
		storage.requireState(t, 1, 1)

		for version := uint64(2); version <= 10; version++ {
			c.SetWatcher(version)
			synctest.Wait()
		}
		storage.requireState(t, 1, 1)

		// the heartbeat writes the latest version
		time.Sleep(time.Minute)
		synctest.Wait()
		storage.requireState(t, 2, 10)

		c.RemoveWatcher()
		synctest.Wait()
		storage.requireState(t, 3)

		// new again after it was removed
		c.SetWatcher(11)
		synctest.Wait()
		storage.requireState(t, 4, 11)

		require.NoError(t, c.Close(t.Context()))
		storage.requireState(t, 5)
	})
}
