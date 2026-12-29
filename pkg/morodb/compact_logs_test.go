package morodb

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// compactAnySize does not skip a compaction because of the size of the logs
var compactAnySize = maintenance.CompactionConfig{BlockSize: defaultCompactionConfig.BlockSize}

// compactLogsTest is a database whose storage counts the requests, with the values its keys must have
type compactLogsTest struct {
	db      *DatabaseTestImpl
	storage *memoryObjectStorage
	want    map[string]string

	// watchingInstance is the locker of another instance, which has a watcher
	watchingInstance *locker.Client
}

func newCompactLogsTest(t *testing.T) *compactLogsTest {
	t.Helper()

	storage := NewMemoryObjectStorage(false)
	return &compactLogsTest{
		db:      &DatabaseTestImpl{DatabaseImpl: openWithMaintenance(t, storage, MaintenanceConfig{Enabled: false})},
		storage: storage,
		want:    make(map[string]string),
	}
}

// write writes count logs: every one adds a key and changes the same other key
func (c *compactLogsTest) write(t *testing.T, count int) {
	t.Helper()

	for range count {
		value := fmt.Sprintf(`{"v":%d}`, len(c.want))
		key := fmt.Sprintf("key-%d", len(c.want))
		_, err := c.db.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: key, Value: []byte(value)},
			{Keyspace: "default", Key: "changed", Value: []byte(value)},
		})
		require.NoError(t, err)

		c.want[key] = value
		c.want["changed"] = value
	}
}

// compact returns the result with the number of HEAD and LIST requests it took
func (c *compactLogsTest) compact(t *testing.T) (*maintenance.CompactionResult, uint64, uint64) {
	t.Helper()

	statsBefore, listsBefore := c.storage.statObjectCounter.Load(), c.storage.listObjectsCounter.Load()

	res, err := c.db.maintenanceClient.Compact(t.Context(), compactAnySize)
	require.NoError(t, err)

	return res, c.storage.statObjectCounter.Load() - statsBefore, c.storage.listObjectsCounter.Load() - listsBefore
}

func (c *compactLogsTest) requireCompacted(t *testing.T, logCount uint64, lowVersion uint64) {
	t.Helper()

	res, _, _ := c.compact(t)
	require.False(t, res.Skipped)
	require.Equal(t, logCount, res.LogCount)
	require.Equal(t, lowVersion, requireSync(t, c.db).LowVersion)
}

// requireSkipped checks that the compaction is skipped, with at most maxStats HEAD requests
func (c *compactLogsTest) requireSkipped(t *testing.T, maxStats uint64) {
	t.Helper()

	before := requireSync(t, c.db)

	res, stats, _ := c.compact(t)
	require.True(t, res.Skipped)
	require.LessOrEqual(t, stats, maxStats)

	after := requireSync(t, c.db)
	require.Equal(t, before.LowVersion, after.LowVersion)
	require.Equal(t, before.Version, after.Version)
}

// requireData checks the keys on the database and on a new instance, which only has the blocks and the logs after the
// low version
func (c *compactLogsTest) requireData(t *testing.T) {
	t.Helper()

	opened := openWithMaintenance(t, c.storage, MaintenanceConfig{Enabled: false})
	for _, db := range []*DatabaseImpl{c.db.DatabaseImpl, opened} {
		requireValues(t, db, c.want)
	}
}

func requireValues(t *testing.T, db *DatabaseImpl, want map[string]string) {
	t.Helper()

	got := make(map[string]string, len(want))
	for kv, err := range db.ListKVs(t.Context(), "default") {
		require.NoError(t, err)
		got[kv.Key] = string(kv.Value)
	}
	require.Equal(t, want, got)
}

// freeze holds the compaction back at version, it is written to the locker right away
func (c *compactLogsTest) freeze(t *testing.T, version uint64) {
	t.Helper()

	require.NoError(t, c.db.lockerClient.AcquireSnapshotFreeze(t.Context(), version, c.storage.ServerTime()))
}

func (c *compactLogsTest) unfreeze(t *testing.T) {
	t.Helper()

	c.db.lockerClient.RemoveSnapshotFreeze()
	requireNoSnapshotFreezes(t, c.db)
}

// watch holds the compaction back at version with a watcher of another instance
func (c *compactLogsTest) watch(t *testing.T, version uint64) {
	t.Helper()

	c.watchingInstance = locker.New(noop.NewMeterProvider(), c.storage, nil)
	c.watchingInstance.SetWatcher(version)
	requireLocker(t, c.db, func(t require.TestingT, l locker.Locker) {
		require.Len(t, l.Watchers, 1)
		require.Equal(t, version, slices.Collect(maps.Values(l.Watchers))[0].Version)
	})
}

func (c *compactLogsTest) unwatch(t *testing.T) {
	t.Helper()

	// removes the watcher before it returns
	require.NoError(t, c.watchingInstance.Close(t.Context()))
}

func TestCompact_RequestsDoNotGrowWithTheLogs(t *testing.T) {
	t.Parallel()

	for _, logCount := range []int{2, 20, 200} {
		t.Run(fmt.Sprint(logCount), func(t *testing.T) {
			t.Parallel()

			c := newCompactLogsTest(t)
			c.write(t, logCount)

			res, stats, lists := c.compact(t)
			// the written logs and the first one, created with the database
			require.EqualValues(t, logCount+1, res.LogCount)
			// only the syncs: both check for a next log, the first one finds it and lists the logs
			require.EqualValues(t, 2, stats)
			require.EqualValues(t, 1, lists)

			c.requireData(t)
		})
	}
}

func TestCompact_HeldBack(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		hold    func(c *compactLogsTest, t *testing.T, version uint64)
		release func(c *compactLogsTest, t *testing.T)
	}{
		"freeze":  {hold: (*compactLogsTest).freeze, release: (*compactLogsTest).unfreeze},
		"watcher": {hold: (*compactLogsTest).watch, release: (*compactLogsTest).unwatch},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newCompactLogsTest(t)

			c.write(t, 5) // up to version 6
			tt.hold(c, t, 6)
			c.write(t, 20) // up to version 26

			c.requireCompacted(t, 6, 6) // writes version 27

			// it can go no further
			c.requireSkipped(t, 2)
			c.requireData(t)

			tt.release(c, t)

			// the logs that were held back and the one of the first compaction
			c.requireCompacted(t, 21, 27)
			c.requireData(t)

			// a version older than the last compaction does not move the low version back
			tt.hold(c, t, 3)
			c.write(t, 5) // up to version 33
			c.requireSkipped(t, 2)

			_, err := c.db.SetSettings(t.Context(), WithSettingCompression(false))
			require.NoError(t, err)

			// only the settings change
			c.requireCompacted(t, 0, 27)
			require.False(t, requireSync(t, c.db).Settings.Compression)
			c.requireData(t)

			tt.release(c, t)

			// the 5 writes, the settings change and the 2 compactions
			c.requireCompacted(t, 8, 35)
			c.requireData(t)
		})
	}
}

func TestCompact_SingleLog(t *testing.T) {
	t.Parallel()

	c := newCompactLogsTest(t)

	c.write(t, 5) // up to version 6
	c.requireCompacted(t, 6, 6)

	// only the log of the compaction is left, checking it takes one request more than the syncs
	c.requireSkipped(t, 3)

	c.write(t, 1)
	c.requireCompacted(t, 2, 8) // writes version 9

	// only the log of the compaction again, now with newer ones after it
	c.freeze(t, 9)
	c.write(t, 5) // up to version 14
	c.requireSkipped(t, 3)

	_, err := c.db.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	// a settings change is compacted with it, writes version 16
	c.requireCompacted(t, 1, 9)
	require.False(t, requireSync(t, c.db).Settings.Compression)

	c.unfreeze(t)

	// a single log that is a write
	c.freeze(t, 10)
	c.requireCompacted(t, 1, 10)
	c.requireData(t)
}

func TestCompact_SettingsChange(t *testing.T) {
	t.Parallel()

	c := newCompactLogsTest(t)

	c.write(t, 5) // up to version 6
	c.requireCompacted(t, 6, 6)

	_, err := c.db.SetSettings(t.Context(), WithSettingCompression(false))
	require.NoError(t, err)

	// without writes: the logs of the compaction and of the settings change
	c.requireCompacted(t, 2, 8)
	require.False(t, requireSync(t, c.db).Settings.Compression)
	c.requireData(t)

	c.write(t, 5)
	_, err = c.db.SetSettings(t.Context(), WithSettingCompression(true))
	require.NoError(t, err)

	c.requireCompacted(t, 7, 15)
	require.True(t, requireSync(t, c.db).Settings.Compression)
	c.requireData(t)
}

func TestCompact_WritesBetweenAndDuringCompactions(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	want := make(map[string]string)
	written := make(chan error, 1)
	stop := make(chan struct{})

	write := func(i int) error {
		value := fmt.Sprintf(`{"v":%d}`, i)
		// some keys are changed again and again, some are deleted
		key, changedKey, deletedKey := fmt.Sprintf("key-%d", i), fmt.Sprintf("changed-%d", i%7), fmt.Sprintf("key-%d", i-5)

		sets := []types.KVSet{
			{Keyspace: "default", Key: key, Value: []byte(value)},
			{Keyspace: "default", Key: changedKey, Value: []byte(value)},
		}
		if i%3 == 0 && i >= 5 {
			sets = append(sets, types.KVSet{Keyspace: "default", Key: deletedKey, IsDeleted: true})
			delete(want, deletedKey)
		}
		want[key], want[changedKey] = value, value

		_, err := dbs[0].SetKVs(t.Context(), sets)
		return err
	}

	next := 0
	for ; next < 10; next++ {
		require.NoError(t, write(next))
	}

	go func() {
		for ; ; next++ {
			select {
			case <-stop:
				written <- nil
				return
			// without a pause the compactions lose the race for the next version again and again
			case <-time.After(50 * time.Millisecond):
			}
			if err := write(next); err != nil {
				written <- err
				return
			}
		}
	}()

	var compactErr error
	for i := range 6 {
		// both instances compact
		if _, compactErr = dbs[i%2].maintenanceClient.Compact(t.Context(), compactAnySize); compactErr != nil {
			break
		}
	}
	close(stop)
	require.NoError(t, <-written)
	require.NoError(t, compactErr)

	// the last compaction can have merged every write, then there would be nothing to compact
	require.NoError(t, write(next))
	requireCompact(t, dbs[1], compactAnySize)

	dbs[0].OpenNew()
	for _, db := range dbs {
		requireValues(t, db.DatabaseImpl, want)
	}
}
