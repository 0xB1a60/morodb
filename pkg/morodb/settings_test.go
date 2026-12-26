package morodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func TestChangeSettings(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 4)

	sm := requireSync(t, dbs[0])

	require.True(t, sm.Settings.Compression)
	require.True(t, sm.Settings.BlockIndex)

	require.Nil(t, sm.NextSettingsCompression)
	require.Nil(t, sm.NextSettingsBlockIndex)

	set, err := dbs[1].SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)
	require.NotNil(t, set)
	require.Equal(t, uint64(2), set.Version)

	sm = requireSync(t, dbs[0])

	require.True(t, sm.Settings.Compression)
	require.True(t, sm.Settings.BlockIndex)

	require.False(t, *sm.NextSettingsCompression)
	require.False(t, *sm.NextSettingsBlockIndex)

	res, err := dbs[2].maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.EqualValues(t, 2, res.LogCount)
	require.EqualValues(t, 0, res.BlockCount)
	require.False(t, res.Skipped)

	sm = requireSync(t, dbs[3])

	require.False(t, sm.Settings.Compression)
	require.False(t, sm.Settings.BlockIndex)

	require.Nil(t, sm.NextSettingsCompression)
	require.Nil(t, sm.NextSettingsBlockIndex)
}

func TestGetSettings_Defaults(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.GetSettings(t.Context())

	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, res.Compression)
	require.True(t, res.BlockIndex)
	require.Nil(t, res.NextCompression)
	require.Nil(t, res.NextBlockIndex)
}

func TestGetSettings_ReflectsPendingChange(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	_, err := dbs[0].SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)

	// the change is pending until the next compaction, the active settings stay as is
	for _, db := range dbs {
		res, err := db.GetSettings(t.Context())
		require.NoError(t, err)

		require.True(t, res.Compression)
		require.True(t, res.BlockIndex)
		require.NotNil(t, res.NextCompression)
		require.False(t, *res.NextCompression)
		require.NotNil(t, res.NextBlockIndex)
		require.False(t, *res.NextBlockIndex)
	}
}

func TestGetSettings_AfterCompactionAppliesChange(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	_, err := dbs[0].SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	_, err = dbs[1].maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)

	res, err := dbs[0].GetSettings(t.Context())
	require.NoError(t, err)

	require.False(t, res.Compression)
	require.True(t, res.BlockIndex)
	require.Nil(t, res.NextCompression)
	require.Nil(t, res.NextBlockIndex)
}

func TestSetSettings_RequiresAtLeastOneOption(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.SetSettings(t.Context())

	require.Error(t, err)
	require.Nil(t, res)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok)
	require.True(t, dbErr.IsUser())
}

func TestSetSettings_RejectsAlreadyActiveValue(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// defaults are compression=true and block index=true
	for _, opt := range []SettingsChangeOption{WithSettingCompression(true), WithSettingBlockIndex(true)} {
		res, err := firstDb.SetSettings(t.Context(), opt)

		require.Error(t, err)
		require.ErrorContains(t, err, "already at desired value")
		require.Nil(t, res)

		dbErr, ok := errors.AsType[*Error](err)
		require.True(t, ok)
		require.True(t, dbErr.IsUser())
	}
}

// NOTE: SetSettings compares the *pointers* sm.NextSettingsCompression == change.Compression
// instead of the pointed-to values, so the "already pending" guard never fires.
func TestSetSettings_RejectsAlreadyPendingCompression(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	res, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))

	require.Error(t, err)
	require.ErrorContains(t, err, "next compression is already at desired value")
	require.Nil(t, res)
}

// NOTE: same pointer comparison problem as above, for the block index setting.
func TestSetSettings_RejectsAlreadyPendingBlockIndex(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetSettings(t.Context(), WithSettingBlockIndex(false))
	require.NoError(t, err)

	res, err := firstDb.SetSettings(t.Context(), WithSettingBlockIndex(false))

	require.Error(t, err)
	require.ErrorContains(t, err, "next block index is already at desired value")
	require.Nil(t, res)
}

func TestSetSettings_SingleSetting(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	res, err := firstDb.SetSettings(t.Context(), WithSettingBlockIndex(false))
	require.NoError(t, err)
	require.NotNil(t, res)
	require.EqualValues(t, 2, res.Version)

	got, err := firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.Nil(t, got.NextCompression)
	require.NotNil(t, got.NextBlockIndex)
	require.False(t, *got.NextBlockIndex)
}

func TestSetSettings_CurrentValueCancelsPendingChange(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	_, err := dbs[0].SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)

	// cancel from the other database
	_, err = dbs[1].SetSettings(t.Context(),
		WithSettingCompression(true),
		WithSettingBlockIndex(true))
	require.NoError(t, err)

	for _, db := range dbs {
		res, getErr := db.GetSettings(t.Context())
		require.NoError(t, getErr)
		require.Equal(t, &GetSettingsResult{Compression: true, BlockIndex: true}, res)
	}

	// nothing is pending anymore, so there is nothing to cancel
	_, err = dbs[0].SetSettings(t.Context(), WithSettingCompression(true))
	require.ErrorContains(t, err, "compression is already at desired value")

	_, err = dbs[0].SetSettings(t.Context(), WithSettingBlockIndex(true))
	require.ErrorContains(t, err, "block index is already at desired value")

	// the change can be requested again
	_, err = dbs[0].SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)

	res, err := dbs[1].GetSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, &GetSettingsResult{
		Compression:     true,
		BlockIndex:      true,
		NextCompression: new(false),
		NextBlockIndex:  new(false),
	}, res)
}

func TestSetSettings_CancelWhenCurrentIsFalse(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)

	_, err = firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)

	_, err = firstDb.SetSettings(t.Context(),
		WithSettingCompression(true),
		WithSettingBlockIndex(true))
	require.NoError(t, err)

	res, err := firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, &GetSettingsResult{
		NextCompression: new(true),
		NextBlockIndex:  new(true),
	}, res)

	_, err = firstDb.SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)

	res, err = firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, &GetSettingsResult{}, res)
}

func TestSetSettings_CancelKeepsOtherPendingChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		cancel   SettingsChangeOption
		expected GetSettingsResult
	}{
		{
			cancel:   WithSettingCompression(true),
			expected: GetSettingsResult{Compression: true, BlockIndex: true, NextBlockIndex: new(false)},
		},
		{
			cancel:   WithSettingBlockIndex(true),
			expected: GetSettingsResult{Compression: true, BlockIndex: true, NextCompression: new(false)},
		},
	} {
		dbs := NewDatabases(t, 1)
		firstDb := dbs[0]

		_, err := firstDb.SetSettings(t.Context(),
			WithSettingCompression(false),
			WithSettingBlockIndex(false))
		require.NoError(t, err)

		_, err = firstDb.SetSettings(t.Context(), tc.cancel)
		require.NoError(t, err)

		res, err := firstDb.GetSettings(t.Context())
		require.NoError(t, err)
		require.Equal(t, &tc.expected, res)
	}
}

func TestSetSettings_CompactionIgnoresCancelledChange(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	_, err := dbs[0].SetSettings(t.Context(),
		WithSettingCompression(false),
		WithSettingBlockIndex(false))
	require.NoError(t, err)

	_, err = dbs[0].SetSettings(t.Context(), WithSettingCompression(true))
	require.NoError(t, err)

	// block index is still pending, so the compaction is not skipped
	requireCompact(t, dbs[1], defaultCompactionConfig)

	res, err := dbs[0].GetSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, &GetSettingsResult{Compression: true, BlockIndex: false}, res)
}

func TestSettingOptions(t *testing.T) {
	t.Parallel()

	var c settingsChange
	WithSettingCompression(false)(&c)
	WithSettingBlockIndex(true)(&c)

	require.NotNil(t, c.Compression)
	require.False(t, *c.Compression)
	require.NotNil(t, c.BlockIndex)
	require.True(t, *c.BlockIndex)
}

// GetSettings is not counted as in-flight, so Close does not wait for it and closes the changelog underneath:
// the call fails with "sql: database is closed" or "context canceled" instead of ErrClosed.
func TestGetSettings_DuringCloseReturnsErrClosed(t *testing.T) {
	t.Parallel()

	for range 10 {
		dbs := NewDatabases(t, 1, WithDisableVerbose(), WithSkipClose())
		firstDb := dbs[0]

		errs := make(chan error, 4)
		for range 4 {
			go func() {
				for {
					if _, err := firstDb.GetSettings(context.Background()); err != nil {
						errs <- err
						return
					}
				}
			}()
		}

		time.Sleep(5 * time.Millisecond)
		require.NoError(t, firstDb.Close(t.Context()))

		for range 4 {
			err := <-errs
			require.ErrorIs(t, err, ErrClosed)
		}
	}
}

func TestSettings_ChangeDuringCompactionIsRejected(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1, WithSteadyStorage())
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

	settings, err := firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.True(t, settings.Compression)

	_, err = firstDb.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	compactionErrCh := make(chan error, 1)
	go func() {
		_, compactErr := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
		compactionErrCh <- compactErr
	}()

	// wait for the compaction to hold the lock, under load it can take longer than any fixed sleep
	require.Eventually(t, func() bool {
		running, lockErr := firstDb.lockerClient.IsCompactionRunning(t.Context())
		return lockErr == nil && running
	}, 10*time.Second, 10*time.Millisecond, "the compaction did not take the lock")

	// cancelling the pending change is rejected while the compaction runs
	_, err = firstDb.SetSettings(t.Context(), WithSettingCompression(true))
	require.Error(t, err)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())

	select {
	case compactionErr := <-compactionErrCh:
		require.Fail(t, "the compaction finished before the cancel, the test did not hit the race", "compaction err: %v", compactionErr)
	default:
	}
	require.NoError(t, <-compactionErrCh)

	settings, err = firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.Nil(t, settings.NextCompression)
	require.False(t, settings.Compression, "the compaction did not apply the change pending at its start")
}

func TestSetSettings_RejectedWhileCompactionHoldsLock(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, _, finish, err := firstDb.lockerClient.StartMaintenance(t.Context(), locker.CompactionMaintenance)
	require.NoError(t, err)
	defer finish()

	res, err := firstDb.SetSettings(t.Context(), WithSettingCompression(false))
	require.Error(t, err)
	require.Nil(t, res)

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())

	settings, err := firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.Nil(t, settings.NextCompression, "a rejected change must not be pending")
}

// garbage collection does not apply settings, so it holds the maintenance lock without blocking a settings change
func TestSetSettings_AllowedWhileGarbageCollectionHoldsLock(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, _, finish, err := firstDb.lockerClient.StartMaintenance(t.Context(), locker.GarbageCollectionMaintenance)
	require.NoError(t, err)
	defer finish()

	_, err = firstDb.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	settings, err := firstDb.GetSettings(t.Context())
	require.NoError(t, err)
	require.NotNil(t, settings.NextCompression)
	require.False(t, *settings.NextCompression)
}
