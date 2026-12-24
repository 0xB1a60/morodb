package morodb

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestOpenClose(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	var keyMu sync.Mutex
	keys := make([]string, 0, 2_048)

	for range 1024 {
		key := uuid.NewString()

		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		if err == nil {
			keyMu.Lock()
			keys = append(keys, key)
			keyMu.Unlock()
		}
	}

	ctx, cancelFunc := context.WithCancel(t.Context())

	for range 1024 {
		go func() {
			key := uuid.NewString()

			_, err := firstDb.SetKVs(ctx, []types.KVSet{
				{
					Keyspace: "default",
					Key:      key,
					Value:    fmt.Appendf(nil, `{"k1":%q}`, uuid.NewString()),
				},
			})
			if err == nil {
				keyMu.Lock()
				keys = append(keys, key)
				keyMu.Unlock()
			}
		}()
	}

	firstDb.Reopen()
	cancelFunc()

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	err = firstDb.Close(t.Context())
	require.NoError(t, err)
}

func TestOpenClose_HeavyWrite(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	var keyMu sync.Mutex
	keys := make([]string, 0, 2_048)

	for range 1024 {
		key := uuid.NewString()

		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		if err == nil {
			keyMu.Lock()
			keys = append(keys, key)
			keyMu.Unlock()
		}
	}

	ctx, cancelFunc := context.WithCancel(t.Context())

	for range 1024 {
		go func() {
			key := uuid.NewString()

			_, err := firstDb.SetKVs(ctx, []types.KVSet{
				{
					Keyspace: "default",
					Key:      key,
					Value:    fmt.Appendf(nil, `{"k1":%q}`, uuid.NewString()),
				},
			})
			if err == nil {
				keyMu.Lock()
				keys = append(keys, key)
				keyMu.Unlock()
			}
		}()
	}

	for range 100 {
		go func() {
			for {
				_, err := firstDb.SetKVs(ctx, []types.KVSet{
					{
						Keyspace: "default",
						Key:      uuid.NewString(),
						Value:    fmt.Appendf(nil, `{"k1":%q}`, uuid.NewString()),
					},
				})
				if err != nil {
					break
				}
			}
			time.Sleep(time.Millisecond)
		}()
	}

	firstDb.Reopen()
	cancelFunc()

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	err = firstDb.Close(t.Context())
	require.NoError(t, err)
}

func TestCompactBlock_CloseOpen(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 10)
	for range 10 {
		key := uuid.NewString()
		keys = append(keys, key)

		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	sm := requireSync(t, firstDb)
	require.EqualValues(t, 11, sm.Version)
	require.True(t, sm.Settings.Compression)
	require.True(t, sm.Settings.BlockIndex)

	changelogFiles, err := firstDb.changelogClient.FetchChangelogs(t.Context(), &sm.LowVersion)
	require.Len(t, changelogFiles, 11)
	require.NoError(t, err)

	require.Nil(t, changelogFiles[10].Metadata.CompactionType)

	res, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.EqualValues(t, 11, res.LogCount)
	require.EqualValues(t, 1, res.BlockCount)
	require.False(t, res.Skipped)

	sm = requireSync(t, firstDb)
	require.True(t, sm.Settings.Compression)
	require.True(t, sm.Settings.BlockIndex)

	changelogFiles, err = firstDb.changelogClient.FetchChangelogs(t.Context(), nil)
	require.Len(t, changelogFiles, 12)
	require.NoError(t, err)

	require.Equal(t, "block", *changelogFiles[11].Metadata.CompactionType)

	res, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.True(t, res.Skipped)

	cleaned := requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)
	require.NotEqualValues(t, 0, cleaned.LogCount)

	firstDb.OpenNew()

	get, err = firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	for range 2 {
		key := uuid.NewString()
		keys = append(keys, key)

		version, setErr := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, version)
	}

	res = requireCompact(t, firstDb, defaultCompactionConfig)
	require.EqualValues(t, 3, res.LogCount)
	require.EqualValues(t, 1, res.BlockCount)

	get, err = firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	cleaned = requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)
	require.NotEqualValues(t, 0, cleaned.LogCount)
	require.NotEqualValues(t, 0, cleaned.BlockCount)

	firstDb.OpenNew()

	get, err = firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))
}

func TestOpenClose_LargeDownload(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 1432)

	for range cap(keys) {
		key := uuid.NewString()
		keys = append(keys, key)

		v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, v)
	}

	firstDb.OpenNew()

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))
}

func TestOpenClose_Sync(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	check := func() *DatabaseTestImpl {
		cleaned := requireGarbageCollect(t, firstDb)
		require.NotNil(t, cleaned)

		sm := requireSync(t, firstDb)

		firstDb.Reopen()

		newSm := requireSync(t, firstDb)

		require.Equal(t, sm, newSm)

		sm = requireSync(t, firstDb)

		firstDb.OpenNew()

		newSm = requireSync(t, firstDb)

		require.Equal(t, sm, newSm)

		return firstDb
	}

	firstDb = check()

	for range 1_500 {
		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	firstDb = check()

	for range 1_000 {
		version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      uuid.NewString(),
				Value: toJson(t, map[string]any{
					"k1": uuid.NewString(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, version)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	firstDb = check()

	err := firstDb.Close(t.Context())
	require.NoError(t, err)
}

func TestIsClosed(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	require.False(t, firstDb.isClosed())
	require.False(t, firstDb.isClosed())

	require.NoError(t, firstDb.Close(t.Context()))

	require.True(t, firstDb.isClosed())
	require.True(t, firstDb.isClosed())
}

func TestClose_Twice(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	require.NoError(t, firstDb.Close(t.Context()))

	err := firstDb.Close(t.Context())
	requireClosedUserError(t, err)
}

func TestClose_RejectsFurtherOperations(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]
	require.NoError(t, firstDb.Close(t.Context()))

	keys := []types.KVGet{{Keyspace: "ks", Key: "k"}}
	filter, err := jqf.Parse(`a = 1`)
	require.NoError(t, err)

	t.Run("ListKeyspaces", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.ListKeyspaces(t.Context())
		requireClosedUserError(t, err)
	})
	t.Run("ExistKVs", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.ExistKVs(t.Context(), keys)
		requireClosedUserError(t, err)
	})
	t.Run("GetKVs", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.GetKVs(t.Context(), keys)
		requireClosedUserError(t, err)
	})
	t.Run("SetKVs", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{{Keyspace: "ks", Key: "k", Value: types.JSON(`{}`)}})
		requireClosedUserError(t, err)
	})
	t.Run("ExplainFilterKVs", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.ExplainFilterKVs(t.Context(), *filter, keys)
		requireClosedUserError(t, err)
	})
	t.Run("GetSettings", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.GetSettings(t.Context())
		requireClosedUserError(t, err)
	})
	t.Run("SetSettings", func(t *testing.T) {
		t.Parallel()

		_, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))
		requireClosedUserError(t, err)
	})
}

func TestOpen_ThenCloseWithCancelledContext(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Close must not hang or panic with an already cancelled context
	_ = firstDb.Close(ctx)
	require.True(t, firstDb.isClosed())
}

func TestClose_WaitsForListIteration(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "a", Value: toJson(t, map[string]any{"k": "v"})},
		{Keyspace: "default", Key: "b", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	closeErrCh := make(chan error, 1)

	count := 0
	for kv, err := range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)

		if count == 0 {
			go func() {
				closeErrCh <- firstDb.Close(context.Background())
			}()
			// enough for the close to complete when it does not wait for the iteration
			time.Sleep(500 * time.Millisecond)
		}
		count++

		// the iteration started before the close, so it must be able to finish
		_, err = kv.ValueFunc(t.Context())
		require.NoError(t, err)
	}
	require.Equal(t, 2, count)
	require.NoError(t, <-closeErrCh)
}

func TestClose_ReturnsWhenContextExpiresWhileWaiting(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "a", Value: toJson(t, map[string]any{"k": "v"})},
		{Keyspace: "default", Key: "b", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	closeErrCh := make(chan error, 1)
	closeReturned := false

	count := 0
	for _, err := range firstDb.ListKVs(t.Context(), "default") {
		require.NoError(t, err)

		if count == 0 {
			// the iteration keeps Close waiting, so its context expires first
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				defer cancel()
				closeErrCh <- firstDb.Close(ctx)
			}()

			select {
			case err := <-closeErrCh:
				closeReturned = true
				require.ErrorIs(t, err, context.DeadlineExceeded)
			case <-time.After(5 * time.Second):
				require.Fail(t, "Close did not return after its context expired")
			}
		}
		count++
	}
	require.Equal(t, 2, count)

	if !closeReturned {
		// returns only once the iteration is done
		require.ErrorIs(t, <-closeErrCh, context.DeadlineExceeded)
	}
}

func TestOpen_ConcurrentlyOnEmptyBucket(t *testing.T) {
	t.Parallel()

	const (
		attempts = 20
		count    = 8
	)

	// the race is narrow, so it is repeated on a fresh bucket, with every open released at the same moment
	for attempt := range attempts {
		storage := NewMemoryObjectStorage(false)

		start := make(chan struct{})

		var wg sync.WaitGroup
		dbs := make([]Database, count)
		errs := make([]error, count)
		for i := range count {
			dir := t.TempDir()
			wg.Go(func() {
				<-start
				dbs[i], errs[i] = Open(t.Context(), ObjectStorageConfig{},
					WithDataDirectory(dir),
					WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false}),
					withCustomObjectStorageClient(storage))
			})
		}
		close(start)
		wg.Wait()

		for i := range count {
			if dbs[i] != nil {
				require.NoError(t, dbs[i].Close(context.Background()))
			}
		}

		for i, err := range errs {
			require.NoError(t, err, "attempt %d: open %d failed", attempt, i)
		}
	}
}

func TestClose_WaitsForRunningCompaction(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	for range 10 {
		values := make([]types.KVSet, 0, 5_000)
		for range 5_000 {
			values = append(values, types.KVSet{
				Keyspace: "default",
				Key:      uuid.NewString(),
				Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
			})
		}
		_, err := firstDb.SetKVs(t.Context(), values)
		require.NoError(t, err)
	}

	// a pending settings change makes the compaction run, even though the content is below the min size
	_, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	type compactionResult struct {
		res *types.CompactionResult
		err error
	}
	compactionCh := make(chan compactionResult, 1)
	go func() {
		res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
			MinSize:   64 * 1024 * 1024,
			BlockSize: 128 * 1024 * 1024,
		})
		compactionCh <- compactionResult{res: res, err: err}
	}()

	// let the compaction start
	time.Sleep(100 * time.Millisecond)

	require.NoError(t, firstDb.Close(context.Background()))

	var result compactionResult
	finishedBeforeClose := true
	select {
	case result = <-compactionCh:
	default:
		finishedBeforeClose = false
		result = <-compactionCh
	}

	// the compaction started before the close, so it must be able to finish
	require.NoError(t, result.err)
	require.False(t, result.res.Skipped)
	require.True(t, finishedBeforeClose, "Close returned while the compaction was still running")
}

func TestClose_WhileSnapshotFreezeIsRefreshingLocker(t *testing.T) {
	t.Parallel()

	for attempt := range 50 {
		db, err := Open(t.Context(), ObjectStorageConfig{},
			WithDataDirectory(t.TempDir()),
			WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false}),
			withCustomObjectStorageClient(NewMemoryObjectStorage(false)))
		require.NoError(t, err)

		// every freeze moves the frozen version, which the scheduler writes to the locker in the background
		for range 20 {
			_, err = db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: uuid.NewString(), Value: toJson(t, map[string]any{"k": "v"})},
			})
			require.NoError(t, err)

			_, _, err = db.NewSnapshotFreeze(t.Context())
			require.NoError(t, err)
		}

		require.NoError(t, db.Close(context.Background()), "attempt %d", attempt)

		// the scheduler panics in the background, give it the time to
		time.Sleep(50 * time.Millisecond)
	}
}

func TestClose_WhileBackgroundSyncIsDownloading(t *testing.T) {
	t.Parallel()

	for attempt := range 40 {
		storage := NewMemoryObjectStorage(false)

		writer, err := Open(t.Context(), ObjectStorageConfig{},
			WithDataDirectory(t.TempDir()),
			WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false}),
			withCustomObjectStorageClient(storage))
		require.NoError(t, err)

		reader, err := Open(t.Context(), ObjectStorageConfig{},
			WithDataDirectory(t.TempDir()),
			// keeps pulling the changes of the writer
			WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: true, Interval: time.Millisecond}),
			withCustomObjectStorageClient(storage))
		require.NoError(t, err)

		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 50 {
					_, err := writer.SetKVs(context.Background(), []types.KVSet{
						{Keyspace: "default", Key: uuid.NewString(), Value: toJson(t, map[string]any{"k": "v"})},
					})
					if err != nil {
						t.Errorf("err writing: %v", err)
						return
					}
				}
			})
		}

		// in the middle of the writes, while the reader keeps downloading them
		time.Sleep(time.Duration(attempt%10) * 5 * time.Millisecond)

		require.NoError(t, reader.Close(context.Background()), "attempt %d", attempt)
		wg.Wait()
		require.NoError(t, writer.Close(context.Background()))

		// the download panics in the background, give it the time to
		time.Sleep(20 * time.Millisecond)
	}
}

func TestClose_WaitsForRunningGarbageCollection(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	for range 100 {
		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      uuid.NewString(),
				Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
			},
		})
		require.NoError(t, err)
	}

	// the compaction leaves the compacted logs unlinked, so the garbage collection has something to clean
	requireCompact(t, firstDb, defaultCompactionConfig)

	gcCtx, cancelGc := context.WithCancel(t.Context())
	defer cancelGc()

	gcErrCh := make(chan error, 1)
	go func() {
		_, err := firstDb.RunGarbageCollection(gcCtx)
		gcErrCh <- err
	}()

	// let the garbage collection reach its wait
	time.Sleep(500 * time.Millisecond)

	closeCtx, cancelClose := context.WithTimeout(context.Background(), time.Second)
	defer cancelClose()

	closeErr := firstDb.Close(closeCtx)

	cancelGc()
	// the garbage collection started before the close (it did not fail with ErrClosed)
	require.ErrorIs(t, <-gcErrCh, context.Canceled)

	require.ErrorIs(t, closeErr, context.DeadlineExceeded,
		"Close returned while the garbage collection was still running")
}

func TestClose_WaitsForRunningLockerSanitization(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key",
			Value:    toJson(t, map[string]any{"id": uuid.NewString()}),
		},
	})
	require.NoError(t, err)

	// the snapshot freeze is registered in the locker, so the sanitization has something to mark
	_, _, err = firstDb.NewSnapshotFreeze(t.Context())
	require.NoError(t, err)

	sanitizeCtx, cancelSanitize := context.WithCancel(t.Context())
	defer cancelSanitize()

	sanitizeErrCh := make(chan error, 1)
	go func() {
		_, err := firstDb.RunLockerSanitization(sanitizeCtx)
		sanitizeErrCh <- err
	}()

	// let the sanitization reach its wait
	time.Sleep(500 * time.Millisecond)

	closeCtx, cancelClose := context.WithTimeout(context.Background(), time.Second)
	defer cancelClose()

	closeErr := firstDb.Close(closeCtx)

	cancelSanitize()
	// the sanitization started before the close (it did not fail with ErrClosed)
	require.ErrorIs(t, <-sanitizeErrCh, context.Canceled)

	require.ErrorIs(t, closeErr, context.DeadlineExceeded,
		"Close returned while the locker sanitization was still running")
}
