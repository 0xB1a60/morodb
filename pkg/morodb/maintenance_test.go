package morodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const (
	validCompactionMinSize   = 64 * 1024 * 1024
	validCompactionBlockSize = 128 * 1024 * 1024
)

func requireClosedUserError(t *testing.T, err error) {
	t.Helper()

	require.Error(t, err)
	require.ErrorIs(t, err, ErrClosed)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok)
	require.True(t, dbErr.IsUser())
}

func TestRunCompaction_RejectsSmallMinSize(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize - 1,
		BlockSize: validCompactionBlockSize,
	})

	require.Error(t, err)
	require.ErrorContains(t, err, "min size should be at least 64MB")
	require.Nil(t, res)
}

func TestRunCompaction_RejectsSmallBlockSize(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize,
		BlockSize: validCompactionBlockSize - 1,
	})

	require.Error(t, err)
	require.ErrorContains(t, err, "block size should be at least 128MB")
	require.Nil(t, res)
}

func TestRunCompaction_RejectsZeroConfig(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{})

	require.Error(t, err)
	require.Nil(t, res)
}

func TestRunCompaction_SkipsWhenContentIsSmall(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k1", Value: toJson(t, map[string]any{"a": "b"})},
	})
	require.NoError(t, err)

	res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize,
		BlockSize: validCompactionBlockSize,
	})

	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, res.Skipped)
	require.EqualValues(t, 0, res.LogCount)
	require.EqualValues(t, 0, res.BlockCount)
}

func TestRunCompaction_SkipsOnEmptyDatabase(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize,
		BlockSize: validCompactionBlockSize,
	})

	require.NoError(t, err)
	require.True(t, res.Skipped)
}

func TestRunCompaction_AfterClose(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]
	require.NoError(t, firstDb.Close(t.Context()))

	res, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize,
		BlockSize: validCompactionBlockSize,
	})

	requireClosedUserError(t, err)
	require.Nil(t, res)
}

func TestRunCompaction_AfterCloseReportsClosedBeforeValidatingConfig(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]
	require.NoError(t, firstDb.Close(t.Context()))

	_, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{})

	requireClosedUserError(t, err)
}

func TestRunGarbageCollection_SkipsWhenNothingToCollect(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.RunGarbageCollection(t.Context())

	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, res.Skipped)
	require.EqualValues(t, 0, res.LogCount)
	require.EqualValues(t, 0, res.BlockCount)
}

func TestRunGarbageCollection_SkipsWithOnlyLiveData(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k1", Value: toJson(t, map[string]any{"a": "b"})},
	})
	require.NoError(t, err)

	res, err := firstDb.RunGarbageCollection(t.Context())

	require.NoError(t, err)
	require.True(t, res.Skipped)
}

func TestRunGarbageCollection_AfterClose(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]
	require.NoError(t, firstDb.Close(t.Context()))

	res, err := firstDb.RunGarbageCollection(t.Context())

	requireClosedUserError(t, err)
	require.Nil(t, res)
}

func TestRunLockerSanitization_AfterClose(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSkipClose())
	firstDb := dbs[0]
	require.NoError(t, firstDb.Close(t.Context()))

	res, err := firstDb.RunLockerSanitization(t.Context())

	requireClosedUserError(t, err)
	require.Nil(t, res)
}

func TestRunCompaction_InvalidConfigIsUserError(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize - 1,
		BlockSize: validCompactionBlockSize,
	})
	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())

	_, err = firstDb.RunCompaction(t.Context(), types.CompactionConfig{
		MinSize:   validCompactionMinSize,
		BlockSize: validCompactionBlockSize - 1,
	})
	dbErr, ok = errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())
}

// StartMaintenance reports an already running maintenance with a plain error instead of
// locker.ErrMaintenanceAlreadyRunning, so a second maintenance gets an internal (non-user) error,
// while NewSnapshotFreeze reports the same situation as a user error.
func TestRunGarbageCollection_WhileMaintenanceRunningIsUserError(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	for _, key := range []string{"a", "b", "c"} {
		_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	// there is something to collect, so the first collection holds the maintenance lock while it waits
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = firstDb.RunGarbageCollection(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	time.Sleep(500 * time.Millisecond)

	gc, err := firstDb.RunGarbageCollection(t.Context())
	if err == nil {
		require.True(t, gc.Skipped)
		return
	}

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())
}
