package morodb

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

// benchmarkReadDataSize is the least data the read benchmarks write, 4x the 2MB SQLite page cache of the log,
// so random reads of small values are not all served from it
const benchmarkReadDataSize = 8 << 20

var benchmarkBlockCompactionConfig = maintenance.CompactionConfig{
	MinSize:   100, // small size for faster tests
	BlockSize: 1024 * 1024 * 1024,
}

type benchmarkVariant struct {
	compression bool
	blockIndex  bool
}

var benchmarkVariants = []benchmarkVariant{
	{
		compression: false,
		blockIndex:  false,
	},
	{
		compression: false,
		blockIndex:  true,
	},
	{
		compression: true,
		blockIndex:  false,
	},
	{
		compression: true,
		blockIndex:  true,
	},
}

// writeReadSampleData writes at least benchmarkReadDataSize of tCase.Value under keys tCase.Name+0..keyCount-1,
// always in 100 writes, so the log keeps the same number of changelogs for every size
func writeReadSampleData(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
	keyCount := max(100, benchmarkReadDataSize/len(tCase.Value))
	perWrite := (keyCount + 99) / 100
	for low := 0; low < keyCount; low += perWrite {
		sets := make([]types.KVSet, 0, perWrite)
		for i := low; i < min(low+perWrite, keyCount); i++ {
			sets = append(sets, types.KVSet{
				Keyspace: "default",
				Key:      tCase.Name + strconv.Itoa(i),
				Value:    tCase.Value,
			})
		}

		version, err := db.SetKVs(b.Context(), sets)
		require.NoError(b, err)
		require.NotNil(b, version)
	}
}

// readKVGets builds keyCount single-key gets for keys tCase.Name+offset..offset+keyCount-1
func readKVGets(tCase JsonCase, keyCount int, offset int) [][]types.KVGet {
	kvGets := make([][]types.KVGet, keyCount)
	for i := range kvGets {
		kvGets[i] = []types.KVGet{
			{
				Keyspace: "default",
				Key:      tCase.Name + strconv.Itoa(offset+i),
			},
		}
	}
	return kvGets
}

// writeVersionedSampleData writes 100 keys, the even ones with version "1.11",
// so a `version = "1.0"` filter matches half of them
func writeVersionedSampleData(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
	for i := range 100 {
		val := tCase.Value
		if i%2 == 0 {
			val = []byte(strings.ReplaceAll(string(tCase.Value), `"1.0"`, `"1.11"`))
		}
		version, err := db.SetKVs(b.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key" + strconv.Itoa(i),
				Value:    val,
			},
		})
		require.NoError(b, err)
		require.NotNil(b, version)
	}
}

// benchmarkStateKeyCount is how many keys of 1KB a benchmarkState writes
const benchmarkStateKeyCount = 8192

var benchmarkJSONCases = sync.OnceValues(generateJSONSizes)

// benchmarkState is where the keys 0..benchmarkStateKeyCount-1 of the default keyspace are, and what hides them.
// It uses a single value size, as it is the state that is compared and not the size
type benchmarkState struct {
	name  string
	setup func(t testing.TB, db *DatabaseTestImpl)
}

func benchmarkStateKey(i int) string {
	return fmt.Sprintf("key%06d", i)
}

// benchmarkStateSets builds a set of 1KB for the keys which include accepts, nil is all of them.
// Every 100th value has version "2.0", the rest have "1.0"
func benchmarkStateSets(t testing.TB, expiresAt *expiremarker.ExpireMarker, include func(i int) bool) []types.KVSet {
	t.Helper()

	cases, err := benchmarkJSONCases()
	require.NoError(t, err)
	value := cases[0].Value
	otherValue := bytes.ReplaceAll(value, []byte(`"1.0"`), []byte(`"2.0"`))

	sets := make([]types.KVSet, 0, benchmarkStateKeyCount)
	for i := range benchmarkStateKeyCount {
		if include != nil && !include(i) {
			continue
		}

		set := types.KVSet{Keyspace: "default", Key: benchmarkStateKey(i), Value: value, ExpiresAt: expiresAt}
		if i%100 == 0 {
			set.Value = otherValue
		}
		sets = append(sets, set)
	}
	return sets
}

// deletesOf builds the deletes of the keys of the sets
func deletesOf(sets []types.KVSet) []types.KVSet {
	deletes := make([]types.KVSet, 0, len(sets))
	for _, set := range sets {
		deletes = append(deletes, types.KVSet{Keyspace: set.Keyspace, Key: set.Key, IsDeleted: true})
	}
	return deletes
}

func requireSet(t testing.TB, db *DatabaseTestImpl, sets []types.KVSet) {
	t.Helper()

	res, err := db.SetKVs(t.Context(), sets)
	require.NoError(t, err)
	require.NotNil(t, res)
}

// waitExpired returns once the key is expired
func waitExpired(t testing.TB, db *DatabaseTestImpl, set types.KVSet) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)
	for {
		found, err := db.ExistKVs(t.Context(), []types.KVGet{{Keyspace: set.Keyspace, Key: set.Key}})
		require.NoError(t, err)
		if len(found) == 0 {
			return
		}
		require.True(t, time.Now().Before(deadline), "the key did not expire")
		time.Sleep(100 * time.Millisecond)
	}
}

func isSkippedKey(i int) bool {
	return i%10 != 0
}

var (
	benchmarkDay = &expiremarker.ExpireMarker{TTL: new(uint64(24 * 60 * 60))}

	benchmarkLogState = benchmarkState{
		name: "log",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, nil, nil))
		},
	}

	benchmarkBlockState = benchmarkState{
		name: "block",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, nil, nil))
			requireCompact(t, db, benchmarkBlockCompactionConfig)
		},
	}

	benchmarkManyBlocksState = benchmarkState{
		name: "many-blocks",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, nil, nil))
			res := requireCompact(t, db, maintenance.CompactionConfig{MinSize: 100, BlockSize: 64 * 1024})
			require.Greater(t, res.BlockCount, uint64(10))
		},
	}

	// half of the keys are in the blocks and the other half are in the log
	benchmarkMixedState = benchmarkState{
		name: "mixed",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, nil, func(i int) bool { return i%2 == 0 }))
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, benchmarkStateSets(t, nil, func(i int) bool { return i%2 != 0 }))
		},
	}

	// the expire time depends on the write time
	benchmarkExpiringTTLState = benchmarkState{
		name: "log-expiring-ttl",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, benchmarkDay, nil))
		},
	}

	benchmarkExpiringTimeState = benchmarkState{
		name: "log-expiring-time",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			expiresAt := &expiremarker.ExpireMarker{Time: new(time.Now().UTC().Add(24 * time.Hour))}
			requireSet(t, db, benchmarkStateSets(t, expiresAt, nil))
		},
	}

	benchmarkWriteTimestampState = benchmarkState{
		name: "log-write-timestamp",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			sets := benchmarkStateSets(t, nil, nil)
			marker := append([]byte(`{"written_at":`), toJson(t, writemarker.Timestamp())...)
			value := slices.Concat(marker, []byte(`,`), sets[1].Value[1:])
			for i := range sets {
				sets[i].Value = value
			}
			requireSet(t, db, sets)
		},
	}

	// the log deletes every key of the blocks
	benchmarkDeletedState = benchmarkState{
		name: "block-deleted-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			sets := benchmarkStateSets(t, nil, nil)
			requireSet(t, db, sets)
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, deletesOf(sets))
		},
	}

	benchmarkMostlyDeletedState = benchmarkState{
		name: "block-mostly-deleted-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, nil, nil))
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, deletesOf(benchmarkStateSets(t, nil, isSkippedKey)))
		},
	}

	benchmarkMostlyExpiredState = benchmarkState{
		name: "block-mostly-expired-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl) {
			requireSet(t, db, benchmarkStateSets(t, nil, nil))
			requireCompact(t, db, benchmarkBlockCompactionConfig)

			expired := benchmarkStateSets(t, &expiremarker.ExpireMarker{TTL: new(uint64(1))}, isSkippedKey)
			requireSet(t, db, expired)
			waitExpired(t, db, expired[0])
		},
	}
)

// benchmarkRead returns how many of the keys were found
type benchmarkRead func(ctx context.Context, db *DatabaseTestImpl, keys []types.KVGet, reVerify bool) (int, error)

func benchmarkGet(ctx context.Context, db *DatabaseTestImpl, keys []types.KVGet, reVerify bool) (int, error) {
	var opts []GetOption
	if reVerify {
		opts = append(opts, WithGetReVerifyLatest())
	}
	got, err := db.GetKVs(ctx, keys, opts...)
	return len(got), err
}

func benchmarkExist(ctx context.Context, db *DatabaseTestImpl, keys []types.KVGet, reVerify bool) (int, error) {
	var opts []ExistOption
	if reVerify {
		opts = append(opts, WithExistReVerifyLatest())
	}
	got, err := db.ExistKVs(ctx, keys, opts...)
	return len(got), err
}

// randomKeyGroups splits all the keys of a benchmarkState into gets of keysPerGet random keys
func randomKeyGroups(keysPerGet int) [][]types.KVGet {
	groups := make([][]types.KVGet, 0, benchmarkStateKeyCount/keysPerGet)
	for indexes := range slices.Chunk(rand.Perm(benchmarkStateKeyCount), keysPerGet) {
		if len(indexes) != keysPerGet {
			break
		}

		group := make([]types.KVGet, 0, keysPerGet)
		for _, i := range indexes {
			group = append(group, types.KVGet{Keyspace: "default", Key: benchmarkStateKey(i)})
		}
		groups = append(groups, group)
	}
	return groups
}

// benchmarkReadStates reads random keys of every state, isPresent is whether they are expected to be found
func benchmarkReadStates(b *testing.B, states []benchmarkState, isPresent bool, read benchmarkRead) {
	b.Helper()

	variants := []struct {
		name       string
		keysPerGet int
		reVerify   bool
		parallel   bool
	}{
		{name: "keys:1", keysPerGet: 1},
		{name: "keys:100", keysPerGet: 100},
		{name: "keys:1,reverify", keysPerGet: 1, reVerify: true},
		{name: "keys:1,parallel", keysPerGet: 1, parallel: true},
	}

	for _, state := range states {
		b.Run("state:"+state.name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			state.setup(b, db)

			for _, variant := range variants {
				b.Run(variant.name, func(b *testing.B) {
					groups := randomKeyGroups(variant.keysPerGet)
					want := 0
					if isPresent {
						want = variant.keysPerGet
					}

					// warm, opens the blocks once so opening them is not measured
					for _, group := range groups {
						found, err := read(b.Context(), db, group, false)
						require.NoError(b, err)
						require.Equal(b, want, found)
					}

					b.ReportAllocs()
					b.ResetTimer()

					if variant.parallel {
						b.RunParallel(func(pb *testing.PB) {
							for pb.Next() {
								found, err := read(b.Context(), db, groups[rand.IntN(len(groups))], variant.reVerify)
								if err != nil || found != want {
									b.Errorf("found %d keys, want %d, err: %v", found, want, err)
									return
								}
							}
						})
						return
					}

					for b.Loop() {
						found, err := read(b.Context(), db, groups[rand.IntN(len(groups))], variant.reVerify)
						require.NoError(b, err)
						require.Equal(b, want, found)
					}
				})
			}
		})
	}
}

func countList(ctx context.Context, db *DatabaseTestImpl, opts ...ListKVOption) (int, error) {
	count := 0
	for _, err := range db.ListKVs(ctx, "default", opts...) {
		if err != nil {
			return 0, err
		}
		count++
	}
	return count, nil
}

// benchmarkCountList lists with the options, want is how many keys are expected
func benchmarkCountList(b *testing.B, db *DatabaseTestImpl, want int, opts ...ListKVOption) {
	b.Helper()

	// warm, opens the blocks once so opening them is not measured
	got, err := countList(b.Context(), db, opts...)
	require.NoError(b, err)
	require.Equal(b, want, got)

	b.ReportAllocs()

	for b.Loop() {
		got, err = countList(b.Context(), db, opts...)
		require.NoError(b, err)
		require.Equal(b, want, got)
	}
}

func BenchmarkGet(b *testing.B) {
	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		keyCount := max(100, benchmarkReadDataSize/len(tCase.Value))
		kvGets := readKVGets(tCase, keyCount, 0)

		// warm, opens the blocks once so opening them is not measured
		for _, kvGet := range kvGets {
			got, err := db.GetKVs(b.Context(), kvGet)
			require.NoError(b, err)
			require.NotEmpty(b, got)
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			got, err := db.GetKVs(b.Context(), kvGets[rand.IntN(keyCount)])
			require.NoError(b, err)
			require.NotEmpty(b, got)
		}
	}

	benchmarkSuite(b, writeReadSampleData, runTest)

	benchmarkReadStates(b, []benchmarkState{
		benchmarkLogState,
		benchmarkBlockState,
		benchmarkManyBlocksState,
		benchmarkMixedState,
		benchmarkExpiringTTLState,
		benchmarkExpiringTimeState,
		benchmarkWriteTimestampState,
	}, true, benchmarkGet)

	// the first read of a new instance, it has to download the logs and the blocks.
	// Closing the previous instance is measured too
	for _, state := range []benchmarkState{benchmarkLogState, benchmarkBlockState} {
		b.Run("state:"+state.name+"/new-instance", func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			state.setup(b, db)

			key := []types.KVGet{{Keyspace: "default", Key: benchmarkStateKey(0)}}

			b.ReportAllocs()

			for b.Loop() {
				db.OpenNew()

				got, err := db.GetKVs(b.Context(), key)
				require.NoError(b, err)
				require.Len(b, got, 1)
			}
		})
	}
}

func BenchmarkGet_Absent(b *testing.B) {
	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		keyCount := max(100, benchmarkReadDataSize/len(tCase.Value))
		kvGets := readKVGets(tCase, keyCount, keyCount)

		// warm, opens the blocks once so opening them is not measured
		for _, kvGet := range kvGets {
			got, err := db.GetKVs(b.Context(), kvGet)
			require.NoError(b, err)
			require.Empty(b, got)
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			got, err := db.GetKVs(b.Context(), kvGets[rand.IntN(keyCount)])
			require.NoError(b, err)
			require.Empty(b, got)
		}
	}

	benchmarkSuite(b, writeReadSampleData, runTest)

	benchmarkReadStates(b, []benchmarkState{benchmarkDeletedState}, false, benchmarkGet)
}

func BenchmarkExist(b *testing.B) {
	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		keyCount := max(100, benchmarkReadDataSize/len(tCase.Value))
		kvGets := readKVGets(tCase, keyCount, 0)

		// warm, opens the blocks once so opening them is not measured
		for _, kvGet := range kvGets {
			got, err := db.ExistKVs(b.Context(), kvGet)
			require.NoError(b, err)
			require.NotEmpty(b, got)
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			got, err := db.ExistKVs(b.Context(), kvGets[rand.IntN(keyCount)])
			require.NoError(b, err)
			require.NotEmpty(b, got)
		}
	}

	benchmarkSuite(b, writeReadSampleData, runTest)

	benchmarkReadStates(b, []benchmarkState{
		benchmarkLogState,
		benchmarkBlockState,
		benchmarkManyBlocksState,
		benchmarkMixedState,
		benchmarkExpiringTTLState,
		benchmarkExpiringTimeState,
	}, true, benchmarkExist)
}

func BenchmarkExist_Absent(b *testing.B) {
	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		keyCount := max(100, benchmarkReadDataSize/len(tCase.Value))
		kvGets := readKVGets(tCase, keyCount, keyCount)

		// warm, opens the blocks once so opening them is not measured
		for _, kvGet := range kvGets {
			got, err := db.ExistKVs(b.Context(), kvGet)
			require.NoError(b, err)
			require.Empty(b, got)
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			got, err := db.ExistKVs(b.Context(), kvGets[rand.IntN(keyCount)])
			require.NoError(b, err)
			require.Empty(b, got)
		}
	}

	benchmarkSuite(b, writeReadSampleData, runTest)

	benchmarkReadStates(b, []benchmarkState{benchmarkDeletedState}, false, benchmarkExist)
}

func BenchmarkSet(b *testing.B) {
	cases, err := generateJSONSizes()
	require.NoError(b, err)

	for _, tCase := range cases {
		b.Run(tCase.Name, func(b *testing.B) {
			dbs := NewDatabases(b, 1, WithDisableVerbose())
			firstDb := dbs[0]

			b.ReportAllocs()
			b.ResetTimer()

			for i := range b.N {
				version, err := firstDb.SetKVs(b.Context(), []types.KVSet{
					{
						Keyspace: "default",
						Key:      "key" + strconv.Itoa(i),
						Value:    tCase.Value,
					},
				})
				require.NoError(b, err)
				require.NotNil(b, version)
			}
		})
	}

	value := cases[0].Value

	for _, keyCount := range []int{100, 1000} {
		b.Run(fmt.Sprintf("%s/keys:%d", cases[0].Name, keyCount), func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			sets := benchmarkStateSets(b, nil, func(i int) bool { return i < keyCount })

			b.ReportAllocs()

			for b.Loop() {
				requireSet(b, db, sets)
			}
		})
	}

	b.Run(cases[0].Name+"/expected-version", func(b *testing.B) {
		db := NewDatabases(b, 1, WithDisableVerbose())[0]

		b.ReportAllocs()

		var version uint64
		for b.Loop() {
			res, err := db.SetKVs(b.Context(), []types.KVSet{
				{Keyspace: "default", Key: "key", Value: value, ExpectedVersion: new(version)},
			})
			require.NoError(b, err)
			version = res.Version
		}
	})

	b.Run(cases[0].Name+"/expected-precondition", func(b *testing.B) {
		db := NewDatabases(b, 1, WithDisableVerbose())[0]
		requireSet(b, db, []types.KVSet{{Keyspace: "default", Key: "key", Value: value}})

		filter, err := jqf.Parse(`version = "1.0"`)
		require.NoError(b, err)

		b.ReportAllocs()

		for b.Loop() {
			requireSet(b, db, []types.KVSet{
				{Keyspace: "default", Key: "key", Value: value, ExpectedPrecondition: filter},
			})
		}
	})

	// a caller waits for its batch, so this is the throughput of many callers and not the latency of one
	b.Run(cases[0].Name+"/batch", func(b *testing.B) {
		db := NewDatabases(b, 1, WithDisableVerbose(), WithTestOpenOptions(WithSetBatchConfig(SetBatchConfig{
			Interval: time.Second,
			MaxSize:  16 * 1024 * 1024,
		})))[0]

		var counter atomic.Int64

		b.SetParallelism(1000)
		b.ReportAllocs()
		b.ResetTimer()

		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				_, err := db.SetKVs(b.Context(), []types.KVSet{
					{Keyspace: "default", Key: "key" + strconv.FormatInt(counter.Add(1), 10), Value: value},
				}, WithSetBatch())
				if err != nil {
					b.Errorf("setting in a batch: %v", err)
					return
				}
			}
		})
	})

	// an operation is one set of each instance, all of them write at the same time and retry on conflicts
	b.Run(cases[0].Name+"/instances:2", func(b *testing.B) {
		dbs := NewDatabases(b, 2, WithDisableVerbose())

		b.ReportAllocs()
		b.ResetTimer()

		g, ctx := errgroup.WithContext(b.Context())
		for instance, db := range dbs {
			g.Go(func() error {
				for i := range b.N {
					_, err := db.SetKVs(ctx, []types.KVSet{
						{Keyspace: "default", Key: fmt.Sprintf("key%d-%d", instance, i), Value: value},
					})
					if err != nil {
						return err
					}
				}
				return nil
			})
		}
		require.NoError(b, g.Wait())
	})

	// only the compaction of the set is measured
	for _, tc := range []struct {
		name string
		// newKeyspace is whether the compaction creates a block, instead of merging into the existing one
		newKeyspace bool
	}{
		{name: "new-block", newKeyspace: true},
		{name: "existing-block"},
	} {
		b.Run(cases[0].Name+"/compact:"+tc.name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			benchmarkBlockState.setup(b, db)

			sets := benchmarkStateSets(b, nil, nil)

			b.ReportAllocs()

			i := 0
			for b.Loop() {
				b.StopTimer()
				if tc.newKeyspace {
					for j := range sets {
						sets[j].Keyspace = "keyspace" + strconv.Itoa(i)
					}
					i++
				}
				requireSet(b, db, sets)
				b.StartTimer()

				requireCompact(b, db, benchmarkBlockCompactionConfig)
			}
		})
	}
}

func BenchmarkSetGet(b *testing.B) {
	cases, err := generateJSONSizes()
	require.NoError(b, err)

	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	for _, tCase := range cases {
		b.Run(tCase.Name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()

			for i := range b.N {
				version, err := firstDb.SetKVs(b.Context(), []types.KVSet{
					{
						Keyspace: "default",
						Key:      "key" + tCase.Name + strconv.Itoa(i),
						Value:    tCase.Value,
					},
				})
				require.NoError(b, err)
				require.NotNil(b, version)

				got, err := firstDb.GetKVs(b.Context(), []types.KVGet{
					{
						Keyspace: "default",
						Key:      "key" + tCase.Name + strconv.Itoa(i),
					},
				})
				require.NoError(b, err)
				require.NotEmpty(b, got)
			}
		})
	}
}

func BenchmarkList(b *testing.B) {
	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		for range 100 {
			list := db.ListKVs(b.Context(), "default")

			for kv, err := range list {
				require.NoError(b, err)
				require.NotEmpty(b, kv.Value)
			}
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			list := db.ListKVs(b.Context(), "default")

			for kv, err := range list {
				require.NoError(b, err)
				require.NotEmpty(b, kv.Value)
			}
		}
	}

	benchmarkSuite(b, writeVersionedSampleData, runTest)

	const liveCount = (benchmarkStateKeyCount + 9) / 10 // isSkippedKey keeps every 10th key

	for _, tc := range []struct {
		state benchmarkState
		want  int
		// wantFromMiddle is how many keys are after the middle one
		wantFromMiddle int
	}{
		{state: benchmarkManyBlocksState, want: benchmarkStateKeyCount, wantFromMiddle: benchmarkStateKeyCount/2 - 1},
		{state: benchmarkMixedState, want: benchmarkStateKeyCount, wantFromMiddle: benchmarkStateKeyCount/2 - 1},
		{state: benchmarkMostlyDeletedState, want: liveCount, wantFromMiddle: liveCount / 2},
		{state: benchmarkMostlyExpiredState, want: liveCount, wantFromMiddle: liveCount / 2},
	} {
		b.Run("state:"+tc.state.name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			tc.state.setup(b, db)

			b.Run("all", func(b *testing.B) {
				benchmarkCountList(b, db, tc.want)
			})

			b.Run("start-key", func(b *testing.B) {
				benchmarkCountList(b, db, tc.wantFromMiddle,
					WithListKVStartKey(benchmarkStateKey(benchmarkStateKeyCount/2)))
			})

			b.Run("snapshot", func(b *testing.B) {
				sr, err := db.NewSnapshot(b.Context())
				require.NoError(b, err)

				benchmarkCountList(b, db, tc.want, WithListKVSnapshot(*sr))
			})
		})
	}
}

func BenchmarkList_ValueFilter(b *testing.B) {
	f, err := jqf.Parse(`version = "1.0"`)
	require.NoError(b, err)

	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			list := db.ListKVs(b.Context(), "default", WithListKVValueFilter(*f))

			for kv, err := range list {
				require.NoError(b, err)
				require.NotEmpty(b, kv.Value)
			}
		}
	}

	benchmarkSuite(b, writeVersionedSampleData, runTest)

	for _, state := range []benchmarkState{benchmarkLogState, benchmarkBlockState, benchmarkMixedState} {
		b.Run("state:"+state.name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			state.setup(b, db)

			for _, tc := range []struct {
				name   string
				filter string
				want   int
			}{
				{name: "matches:1%", filter: `version = "2.0"`, want: (benchmarkStateKeyCount + 99) / 100},
				{name: "matches:none", filter: `version = "3.0"`, want: 0},
			} {
				b.Run(tc.name, func(b *testing.B) {
					filter, err := jqf.Parse(tc.filter)
					require.NoError(b, err)

					benchmarkCountList(b, db, tc.want, WithListKVValueFilter(*filter))
				})
			}
		})
	}
}

func benchmarkSuite(b *testing.B,
	writeSampleData func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl),
	runTest func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl)) {
	b.Helper()

	cases, err := generateJSONSizes()
	require.NoError(b, err)

	newDb := func(b *testing.B, tCase JsonCase) *DatabaseTestImpl {
		dbs := NewDatabases(b, 1, WithDisableVerbose())
		firstDb := dbs[0]

		writeSampleData(b, tCase, firstDb)

		return firstDb
	}

	for _, tCase := range cases {
		b.Run(tCase.Name, func(b *testing.B) {

			b.Run("log", func(b *testing.B) {
				b.Run("compression:true", func(b *testing.B) {
					db := newDb(b, tCase)
					runTest(b, tCase, db)
				})

				b.Run("compression:false", func(b *testing.B) {
					dbs := NewDatabases(b, 1, WithDisableVerbose())
					firstDb := dbs[0]

					version, err := firstDb.SetSettings(b.Context(), WithSettingCompression(false))
					require.NoError(b, err)
					require.NotNil(b, version)

					requireCompact(b, firstDb, benchmarkBlockCompactionConfig)

					// a write can skip the sync, then it would still use the previous setting
					requireSync(b, firstDb)

					writeSampleData(b, tCase, firstDb)

					runTest(b, tCase, firstDb)
				})
			})

			b.Run("block", func(b *testing.B) {
				for _, variant := range benchmarkVariants {
					b.Run(fmt.Sprintf("compress:%t,blockidx:%t", variant.compression, variant.blockIndex), func(b *testing.B) {
						db := newDb(b, tCase)

						sm := requireSync(b, db)
						require.NotNil(b, sm)

						changeOpts := make([]SettingsChangeOption, 0)
						if sm.Settings.BlockIndex != variant.blockIndex {
							changeOpts = append(changeOpts, WithSettingBlockIndex(variant.blockIndex))
						}

						if sm.Settings.Compression != variant.compression {
							changeOpts = append(changeOpts, WithSettingCompression(variant.compression))
						}

						if len(changeOpts) != 0 {
							version, err := db.SetSettings(b.Context(), changeOpts...)
							require.NoError(b, err)
							require.NotNil(b, version)
						}

						// always compact, even when the settings are already at the variant's values,
						// so the data is read from blocks instead of the log
						requireCompact(b, db, benchmarkBlockCompactionConfig)

						runTest(b, tCase, db)
					})
				}
			})
		})
	}
}

func BenchmarkExplainFilter(b *testing.B) {
	f, err := jqf.Parse(`version = "1.0"`)
	require.NoError(b, err)

	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		kvGets := []types.KVGet{
			{
				Keyspace: "default",
				Key:      "key" + strconv.Itoa(50),
			},
		}

		for range 100 {
			got, err := db.ExplainFilterKVs(b.Context(), *f, kvGets)
			require.NoError(b, err)
			require.NotEmpty(b, got)
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			got, err := db.ExplainFilterKVs(b.Context(), *f, kvGets)
			require.NoError(b, err)
			require.NotEmpty(b, got)
		}
	}

	benchmarkSuite(b, writeVersionedSampleData, runTest)
}

// benchmarkKeyspaceSets builds sets of small values for the keys low..high-1 of every keyspace,
// as listing the keyspaces does not read the values
func benchmarkKeyspaceSets(keyspaceCount int, low int, high int, expiresAt *expiremarker.ExpireMarker) []types.KVSet {
	sets := make([]types.KVSet, 0, keyspaceCount*(high-low))
	for keyspace := range keyspaceCount {
		for i := low; i < high; i++ {
			sets = append(sets, types.KVSet{
				Keyspace:  "keyspace" + strconv.Itoa(keyspace),
				Key:       benchmarkStateKey(i),
				Value:     []byte(`{"k":"v"}`),
				ExpiresAt: expiresAt,
			})
		}
	}
	return sets
}

// benchmarkKeyspaceKeyCount is how many keys every keyspace has in the blocks
const benchmarkKeyspaceKeyCount = 100

// benchmarkKeyspaceStates has a state for every path of ListKeyspaces that has to look at deleted or expiring keys
var benchmarkKeyspaceStates = []struct {
	name  string
	setup func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int)
	// isEmpty is whether no keyspace has a live key
	isEmpty bool
}{
	{
		name: "log-expiring",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			requireSet(t, db, benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, benchmarkDay))
		},
	},
	{
		// the number of keys in the blocks and the log cannot be compared
		name: "block-expiring-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			requireSet(t, db, benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, nil))
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, benchmarkKeyspaceSets(keyspaceCount, 0, 1, benchmarkDay))
		},
	},
	{
		// fewer keys are deleted than there are in the blocks, so the blocks are not read
		name: "block-few-deleted-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			requireSet(t, db, benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, nil))
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, deletesOf(benchmarkKeyspaceSets(keyspaceCount, 0, 1, nil)))
		},
	},
	{
		// the log has a live key, so the blocks are not read
		name: "block-deleted-live-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			sets := benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, nil)
			requireSet(t, db, sets)
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, deletesOf(sets))
			requireSet(t, db, benchmarkKeyspaceSets(keyspaceCount, benchmarkKeyspaceKeyCount, benchmarkKeyspaceKeyCount+1, nil))
		},
	},
	{
		// every key of the blocks is looked up in the log
		name: "block-deleted-in-log",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			sets := benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, nil)
			requireSet(t, db, sets)
			requireCompact(t, db, benchmarkBlockCompactionConfig)
			requireSet(t, db, deletesOf(sets))
		},
		isEmpty: true,
	},
	{
		// the first key of the blocks is live
		name: "block-expiring",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			requireSet(t, db, benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, benchmarkDay))
			requireCompact(t, db, benchmarkBlockCompactionConfig)
		},
	},
	{
		// every key of the blocks is read
		name: "block-expired",
		setup: func(t testing.TB, db *DatabaseTestImpl, keyspaceCount int) {
			sets := benchmarkKeyspaceSets(keyspaceCount, 0, benchmarkKeyspaceKeyCount, &expiremarker.ExpireMarker{TTL: new(uint64(5))})
			requireSet(t, db, sets)

			// the compaction drops the keys that expired before it, but not the ones a frozen snapshot still sees
			sr := newFrozenSnapshot(t, db)
			res := requireCompact(t, db, benchmarkBlockCompactionConfig)
			require.EqualValues(t, keyspaceCount, res.BlockCount)
			require.NoError(t, db.RemoveSnapshotFreeze(t.Context(), sr))

			waitExpired(t, db, sets[0])
		},
		isEmpty: true,
	},
}

func BenchmarkListKeyspaces(b *testing.B) {
	writeSampleData := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		for i := range 100 {
			version, err := db.SetKVs(b.Context(), []types.KVSet{
				{
					Keyspace: "keyspace" + strconv.Itoa(i%10),
					Key:      tCase.Name + strconv.Itoa(i),
					Value:    tCase.Value,
				},
			})
			require.NoError(b, err)
			require.NotNil(b, version)
		}
	}

	runTest := func(b *testing.B, tCase JsonCase, db *DatabaseTestImpl) {
		for range 100 {
			got, err := db.ListKeyspaces(b.Context())
			require.NoError(b, err)
			require.Len(b, got, 10)
		}

		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			got, err := db.ListKeyspaces(b.Context())
			require.NoError(b, err)
			require.Len(b, got, 10)
		}
	}

	benchmarkSuite(b, writeSampleData, runTest)

	for _, state := range benchmarkKeyspaceStates {
		for _, keyspaceCount := range []int{10, 1000} {
			b.Run(fmt.Sprintf("state:%s/keyspaces:%d", state.name, keyspaceCount), func(b *testing.B) {
				db := NewDatabases(b, 1, WithDisableVerbose())[0]
				state.setup(b, db, keyspaceCount)

				want := keyspaceCount
				if state.isEmpty {
					want = 0
				}

				// warm, opens the blocks once so opening them is not measured
				got, err := db.ListKeyspaces(b.Context())
				require.NoError(b, err)
				require.Len(b, got, want)

				b.ReportAllocs()

				for b.Loop() {
					got, err = db.ListKeyspaces(b.Context())
					require.NoError(b, err)
					require.Len(b, got, want)
				}
			})
		}
	}
}

func BenchmarkTransact(b *testing.B) {
	cases, err := generateJSONSizes()
	require.NoError(b, err)

	filter, err := jqf.Parse(`version = "1.0"`)
	require.NoError(b, err)

	for _, tCase := range cases {
		b.Run(tCase.Name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			requireSet(b, db, []types.KVSet{{Keyspace: "checked", Key: "key", Value: tCase.Value}})

			checks := []types.KVCheck{{Keyspace: "checked", Key: "key", MustExist: true}}
			writes := []types.KVWrite{{Keyspace: "default", Key: "key", Value: tCase.Value}}

			b.ReportAllocs()

			for b.Loop() {
				requireTransact(b, db, checks, writes...)
			}
		})
	}

	value := cases[0].Value

	// the checked keys are never written, so all of them hold every time
	for _, tc := range []struct {
		name  string
		check func(version uint64) types.KVCheck
	}{
		{"expected-version", func(version uint64) types.KVCheck { return types.KVCheck{ExpectedVersion: &version} }},
		{"expected-precondition", func(uint64) types.KVCheck { return types.KVCheck{ExpectedPrecondition: filter} }},
		{"must-exist", func(uint64) types.KVCheck { return types.KVCheck{MustExist: true} }},
	} {
		for _, checkCount := range []int{1, 100, 1000} {
			for _, isCompacted := range []bool{false, true} {
				state := "log"
				if isCompacted {
					state = "block"
				}

				b.Run(fmt.Sprintf("%s/%s/checks:%d/%s", cases[0].Name, tc.name, checkCount, state), func(b *testing.B) {
					db := NewDatabases(b, 1, WithDisableVerbose())[0]

					sets := make([]types.KVSet, 0, checkCount)
					for i := range checkCount {
						sets = append(sets, types.KVSet{Keyspace: "checked", Key: "key" + strconv.Itoa(i), Value: value})
					}
					res, err := db.SetKVs(b.Context(), sets)
					require.NoError(b, err)
					if isCompacted {
						requireCompact(b, db, benchmarkBlockCompactionConfig)
					}

					checks := make([]types.KVCheck, 0, checkCount)
					for _, set := range sets {
						check := tc.check(res.Version)
						check.Keyspace, check.Key = set.Keyspace, set.Key
						checks = append(checks, check)
					}
					write := types.KVWrite{Keyspace: "default", Key: "key", Value: value}

					b.ReportAllocs()

					for b.Loop() {
						requireTransact(b, db, checks, write)
					}
				})
			}
		}
	}

	// nothing is uploaded
	b.Run(cases[0].Name+"/failed", func(b *testing.B) {
		db := NewDatabases(b, 1, WithDisableVerbose())[0]
		requireSet(b, db, []types.KVSet{{Keyspace: "checked", Key: "key", Value: value}})

		checks := []types.KVCheck{{Keyspace: "checked", Key: "key", ExpectedVersion: new(uint64(0))}}
		writes := []types.KVWrite{{Keyspace: "default", Key: "key", Value: value}}

		b.ReportAllocs()

		for b.Loop() {
			_, err := db.TransactKVs(b.Context(), checks, writes, nil)
			requirePreconditionFailed(b, err)
		}
	})
}

// a key is written only if it still has the version that was read
func BenchmarkGetTransact(b *testing.B) {
	cases, err := generateJSONSizes()
	require.NoError(b, err)

	for _, tCase := range cases {
		b.Run(tCase.Name, func(b *testing.B) {
			dbs := NewDatabases(b, 1, WithDisableVerbose())
			firstDb := dbs[0]

			b.ReportAllocs()
			b.ResetTimer()

			for i := range b.N {
				key := types.KVGet{
					Keyspace: "default",
					Key:      "key" + strconv.Itoa(i%100),
				}
				kvs, err := firstDb.GetKVs(b.Context(), []types.KVGet{key})
				require.NoError(b, err)

				// 0 when the key does not exist
				var version uint64
				if len(kvs) != 0 {
					version = kvs[0].Version
				}

				set, err := firstDb.TransactKVs(b.Context(),
					[]types.KVCheck{{Keyspace: key.Keyspace, Key: key.Key, ExpectedVersion: &version}},
					[]types.KVWrite{{Keyspace: key.Keyspace, Key: key.Key, Value: tCase.Value}}, nil)
				require.NoError(b, err)
				require.NotNil(b, set)
			}
		})
	}
}

func BenchmarkWatch_Subscribe(b *testing.B) {
	const keyCount = 100

	keys := make([]types.KVGet, 0, keyCount)
	for i := range keyCount {
		keys = append(keys, types.KVGet{Keyspace: "default", Key: benchmarkStateKey(i)})
	}

	filter, err := jqf.Parse(`version = "1.0"`)
	require.NoError(b, err)

	for _, tc := range []struct {
		name    string
		filter  types.WatchFilter
		initial bool
	}{
		{name: "all", filter: types.WatchAll()},
		{name: "value-filter", filter: types.WatchValue(*filter)},
		{name: "keys:100", filter: types.WatchSpecificKeys(keys)},
		{name: "keys:100,initial", filter: types.WatchSpecificKeys(keys), initial: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]
			requireSet(b, db, benchmarkStateSets(b, nil, func(i int) bool { return i < keyCount }))

			var opts []WatchOption
			if tc.initial {
				opts = append(opts, WithWatchIncludeInitial())
			}

			b.ReportAllocs()

			for b.Loop() {
				ctx, cancel := context.WithCancel(b.Context())
				watch, err := db.WatchKVs(ctx, tc.filter, opts...)
				require.NoError(b, err)
				require.NotNil(b, watch)

				if tc.initial {
					res, ok := <-watch
					require.True(b, ok)
					require.NoError(b, res.Err)
					require.Len(b, res.Values, keyCount)
				}

				cancel()
				for range watch {
				}
			}
		})
	}
}

func BenchmarkWatch_SetDelivery(b *testing.B) {
	cases, err := generateJSONSizes()
	require.NoError(b, err)

	valueFilter, err := jqf.Parse(`version = "1.0"`)
	require.NoError(b, err)

	runTest := func(tCase JsonCase, filter types.WatchFilter) func(b *testing.B) {
		return func(b *testing.B) {
			dbs := NewDatabases(b, 1, WithDisableVerbose())
			firstDb := dbs[0]

			ctx, cancel := context.WithCancel(b.Context())
			watch, watchErr := firstDb.WatchKVs(ctx, filter)
			require.NoError(b, watchErr)

			b.ReportAllocs()
			b.ResetTimer()

			for i := range b.N {
				set, err := firstDb.SetKVs(b.Context(), []types.KVSet{
					{
						Keyspace: "default",
						Key:      "key" + strconv.Itoa(i),
						Value:    tCase.Value,
					},
				})
				require.NoError(b, err)

				for {
					res, ok := <-watch
					require.True(b, ok)
					require.NoError(b, res.Err)
					if slices.ContainsFunc(res.Values, func(kv types.WatchedKV) bool { return kv.Version >= set.Version }) {
						break
					}
				}
			}

			b.StopTimer()
			cancel()
			for range watch {
			}
		}
	}

	for _, tCase := range cases {
		b.Run(tCase.Name, runTest(tCase, types.WatchKeyspace("default")))
	}

	b.Run(cases[0].Name+"/value-filter", runTest(cases[0], types.WatchValue(*valueFilter)))
}

func BenchmarkGetSettings(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		got, err := firstDb.GetSettings(b.Context())
		require.NoError(b, err)
		require.NotNil(b, got)
	}
}

func BenchmarkSetSettings(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for i := range b.N {
		got, err := firstDb.SetSettings(b.Context(), WithSettingCompression(i%2 != 0))
		require.NoError(b, err)
		require.NotNil(b, got)
	}
}

// only the compaction which applies the change is measured, it rewrites every value it has to compress or decompress
func BenchmarkCompact_ChangeCompression(b *testing.B) {
	const dataSize = 8 << 20

	cases, err := benchmarkJSONCases()
	require.NoError(b, err)

	// too small to be compressed, so the compaction reads the values without changing them
	small := []byte(`{"padding":"` + strings.Repeat("a", 512) + `"}`)
	cases = append([]JsonCase{{Name: "512B", Value: small}}, cases...)

	changeCompression := func(b *testing.B, db *DatabaseTestImpl, enabled bool) {
		b.Helper()

		_, err := db.SetSettings(b.Context(), WithSettingCompression(enabled))
		require.NoError(b, err)
	}

	for _, tCase := range cases {
		for _, enabled := range []bool{true, false} {
			b.Run(fmt.Sprintf("%s/compression:%t", tCase.Name, enabled), func(b *testing.B) {
				db := NewDatabases(b, 1, WithDisableVerbose())[0]

				keyCount := dataSize/len(tCase.Value) + 1
				sets := make([]types.KVSet, 0, keyCount)
				for i := range keyCount {
					sets = append(sets, types.KVSet{Keyspace: "default", Key: benchmarkStateKey(i), Value: tCase.Value})
				}
				requireSet(b, db, sets)
				requireCompact(b, db, benchmarkBlockCompactionConfig)

				// compression is enabled by default
				if enabled {
					changeCompression(b, db, false)
					requireCompact(b, db, benchmarkBlockCompactionConfig)
				}

				b.ReportAllocs()

				for b.Loop() {
					b.StopTimer()
					changeCompression(b, db, enabled)
					b.StartTimer()

					requireCompact(b, db, benchmarkBlockCompactionConfig)

					b.StopTimer()
					changeCompression(b, db, !enabled)
					requireCompact(b, db, benchmarkBlockCompactionConfig)
					b.StartTimer()
				}
			})
		}
	}
}

func BenchmarkNewSnapshot(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		_, err := firstDb.NewSnapshot(b.Context())
		require.NoError(b, err)
	}
}

func BenchmarkFreezeSnapshot(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	sr, err := firstDb.NewSnapshot(b.Context())
	require.NoError(b, err)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		err = firstDb.FreezeSnapshot(b.Context(), *sr)
		require.NoError(b, err)

		b.StopTimer()
		err = firstDb.RemoveSnapshotFreeze(b.Context(), *sr)
		require.NoError(b, err)
		b.StartTimer()
	}
}

func BenchmarkFreezeSnapshot_Extend(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	sr := newFrozenSnapshot(b, firstDb)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		err := firstDb.FreezeSnapshot(b.Context(), sr)
		require.NoError(b, err)
	}

	b.StopTimer()
	require.NoError(b, firstDb.RemoveSnapshotFreeze(b.Context(), sr))
}

func BenchmarkRemoveSnapshotFreeze(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		b.StopTimer()
		sr := newFrozenSnapshot(b, firstDb)
		b.StartTimer()

		err := firstDb.RemoveSnapshotFreeze(b.Context(), sr)
		require.NoError(b, err)
	}
}

// benchmarkVectorDimensions are of a small text model and of a large one
var benchmarkVectorDimensions = []int{384, 1536}

// benchmarkVectors returns the same vectors on every run, so that their distances do not change
func benchmarkVectors(count, dimensions int) [][]float32 {
	random := rand.New(rand.NewPCG(1, uint64(dimensions)))
	return lo.Times(count, func(int) []float32 {
		return lo.Times(dimensions, func(int) float32 { return float32(random.NormFloat64()) })
	})
}

// benchmarkVectorSets has a document for each vector, with a number from 0 to 99 next to it
func benchmarkVectorSets(vectors [][]float32) []types.KVSet {
	return lo.Map(vectors, func(numbers []float32, i int) types.KVSet {
		value := `{"n":` + strconv.Itoa(i%100) + `,"v":` + vectorMarker(jqf.FormatVector(numbers)) + `}`
		return types.KVSet{Keyspace: "default", Key: benchmarkStateKey(i), Value: types.JSON(value)}
	})
}

// benchmarkVectorStates runs with all documents in the log, in a block, and half of them in each
func benchmarkVectorStates(b *testing.B, sets []types.KVSet, run func(b *testing.B, db *DatabaseTestImpl)) {
	b.Helper()

	for _, state := range []struct {
		name    string
		inBlock func(i int) bool
	}{
		{name: "log", inBlock: func(int) bool { return false }},
		{name: "block", inBlock: func(int) bool { return true }},
		{name: "mixed", inBlock: func(i int) bool { return i%2 == 0 }},
	} {
		b.Run("state:"+state.name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]

			var block, log []types.KVSet
			for i, set := range sets {
				if state.inBlock(i) {
					block = append(block, set)
				} else {
					log = append(log, set)
				}
			}

			if len(block) != 0 {
				for batch := range slices.Chunk(block, 512) {
					requireSet(b, db, batch)
				}
				requireCompact(b, db, benchmarkBlockCompactionConfig)
			}
			for batch := range slices.Chunk(log, 512) {
				requireSet(b, db, batch)
			}

			run(b, db)
		})
	}
}

// BenchmarkList_VectorFilter compares a vector with the ones of all documents, ns/vector is the time for each of them
func BenchmarkList_VectorFilter(b *testing.B) {
	for _, dimensions := range benchmarkVectorDimensions {
		b.Run(fmt.Sprintf("dimensions:%d", dimensions), func(b *testing.B) {
			vectors := benchmarkVectors(benchmarkStateKeyCount+1, dimensions)
			query, vectors := vectors[benchmarkStateKeyCount], vectors[:benchmarkStateKeyCount]
			text := jqf.FormatVector(query)

			// closest returns a condition that is true for that many documents, and which ones they are
			closest := func(metric string, count int) (string, []int) {
				distances := lo.Map(vectors, func(numbers []float32, _ int) float64 { return distanceOf(metric, numbers, query) })
				order := lo.Range(len(vectors))
				slices.SortFunc(order, func(i, j int) int { return cmp.Compare(distances[i], distances[j]) })

				// halfway between two distances, where the last digits do not matter
				limit := (distances[order[count-1]] + distances[order[count]]) / 2
				return "v " + metric + "(< " + strconv.FormatFloat(limit, 'g', -1, 64) + ") " + text, order[:count]
			}

			const onePercent = benchmarkStateKeyCount / 100
			cosine, cosineMatches := closest(jqf.MetricCosine, onePercent)
			cosineHalf, _ := closest(jqf.MetricCosine, benchmarkStateKeyCount/2)
			euclidean, _ := closest(jqf.MetricEuclidean, onePercent)

			hasNumber := func(i int) bool { return i%100 == 1 }
			withNumber := lo.CountBy(lo.Range(len(vectors)), hasNumber)
			both := lo.CountBy(cosineMatches, hasNumber)

			benchmarkVectorStates(b, benchmarkVectorSets(vectors), func(b *testing.B, db *DatabaseTestImpl) {
				for _, tc := range []struct {
					name   string
					filter string
					want   int
				}{
					{name: "cosine,matches:none", filter: "v cosine(< 0.001) " + text, want: 0},
					{name: "cosine,matches:1%", filter: cosine, want: onePercent},
					{name: "cosine,matches:50%", filter: cosineHalf, want: benchmarkStateKeyCount / 2},
					{name: "euclidean,matches:1%", filter: euclidean, want: onePercent},
					{name: "cosine-and-number", filter: "n = 1 AND " + cosine, want: both},
					// a document can match without its vector, so all of them are read
					{name: "cosine-or-number", filter: "n = 1 OR " + cosine, want: withNumber + onePercent - both},
				} {
					b.Run(tc.name, func(b *testing.B) {
						benchmarkCountList(b, db, tc.want, WithListKVValueFilter(requireFilter(b, tc.filter)))
						b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/benchmarkStateKeyCount, "ns/vector")
					})
				}
			})
		})
	}
}

// BenchmarkList_CatsAndDogs searches vectors that models made of real texts and pictures, and checks that it finds only
// the animal it searches for. There are few of them, so each is stored many times
func BenchmarkList_CatsAndDogs(b *testing.B) {
	queries := lo.KeyBy(readTestVectors[modelQuery](b, "queries"), func(query modelQuery) string { return query.ID })

	for _, tc := range []struct {
		name, documents, model string
		queries                []string
	}{
		{name: "text-to-text", documents: "texts", model: "bge-base-en-v1.5", queries: []string{"text-cat", "text-dog"}},
		{name: "text-to-picture", documents: "pictures", model: "TinyCLIP-ViT-8M-16-Text-3M-YFCC15M", queries: []string{"text-to-picture-cat", "text-to-picture-dog"}},
		{name: "picture-to-picture", documents: "pictures", model: "vit-tiny-patch16-224", queries: []string{"picture-cat", "picture-dog"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			rows := readTestVectors[modelVector](b, tc.documents)
			sets := lo.Times(benchmarkStateKeyCount, func(i int) types.KVSet {
				row := rows[i%len(rows)]
				value := `{"about":"` + row.Group + row.Species + `","v":` + vectorMarker(jqf.FormatVector(row.Vectors[tc.model])) + `}`
				return types.KVSet{Keyspace: "default", Key: benchmarkStateKey(i), Value: types.JSON(value)}
			})

			benchmarkVectorStates(b, sets, func(b *testing.B, db *DatabaseTestImpl) {
				for _, id := range tc.queries {
					query := queries[id]
					b.Run("finds:"+query.Finds, func(b *testing.B) {
						numbers := query.Models[tc.model].Vector
						distances := lo.Map(rows, func(row modelVector, _ int) float64 {
							return distanceOf(jqf.MetricCosine, row.Vectors[tc.model], numbers)
						})
						isRight := func(i int) bool { return rows[i].Group+rows[i].Species == query.Finds }

						// the limit is between the closest wrong document and the last right one before it
						order := lo.Range(len(rows))
						slices.SortFunc(order, func(i, j int) int { return cmp.Compare(distances[i], distances[j]) })
						right := slices.IndexFunc(order, func(i int) bool { return !isRight(i) })
						require.Positive(b, right, "the closest document has to be a right one")
						limit := (distances[order[right-1]] + distances[order[right]]) / 2
						want := lo.CountBy(lo.Range(len(sets)), func(i int) bool { return distances[i%len(rows)] < limit })

						filter := requireFilter(b, "v cosine(< "+strconv.FormatFloat(limit, 'g', -1, 64)+") "+jqf.FormatVector(numbers))
						for kv, err := range db.ListKVs(b.Context(), "default", WithListKVValueFilter(filter)) {
							require.NoError(b, err)
							require.Contains(b, string(kv.Value), `"about":"`+query.Finds+`"`)
						}

						benchmarkCountList(b, db, want, WithListKVValueFilter(filter))
						b.ReportMetric(float64(want), "found")
					})
				}
			})
		})
	}
}

// BenchmarkExplainFilter_Vector gets documents by their keys together with their vectors, as patches and preconditions do
func BenchmarkExplainFilter_Vector(b *testing.B) {
	for _, dimensions := range benchmarkVectorDimensions {
		b.Run(fmt.Sprintf("dimensions:%d", dimensions), func(b *testing.B) {
			vectors := benchmarkVectors(benchmarkStateKeyCount, dimensions)
			filter := requireFilter(b, "v cosine(< 0.5) "+jqf.FormatVector(vectors[0]))

			benchmarkVectorStates(b, benchmarkVectorSets(vectors), func(b *testing.B, db *DatabaseTestImpl) {
				for _, keyCount := range []int{1, 100} {
					b.Run(fmt.Sprintf("keys:%d", keyCount), func(b *testing.B) {
						groups := randomKeyGroups(keyCount)

						// warm, the first read after the writes syncs them and opens the blocks
						_, err := db.ExplainFilterKVs(b.Context(), filter, groups[0])
						require.NoError(b, err)

						b.ReportAllocs()
						for b.Loop() {
							got, err := db.ExplainFilterKVs(b.Context(), filter, groups[rand.IntN(len(groups))])
							require.NoError(b, err)
							require.Len(b, got, keyCount)
						}
					})
				}
			})
		})
	}
}

// benchmarkVectorFields runs with documents that have the numbers as a vector and as a plain array, the difference is
// what a vector costs
func benchmarkVectorFields(b *testing.B, count int, run func(b *testing.B, sets []types.KVSet)) {
	b.Helper()

	for _, dimensions := range benchmarkVectorDimensions {
		for _, field := range []struct {
			name   string
			format func(numbers string) string
		}{
			{name: "vector", format: vectorMarker},
			{name: "array", format: func(numbers string) string { return numbers }},
		} {
			b.Run(fmt.Sprintf("dimensions:%d/%s", dimensions, field.name), func(b *testing.B) {
				run(b, lo.Map(benchmarkVectors(count, dimensions), func(numbers []float32, i int) types.KVSet {
					value := `{"n":1,"v":` + field.format(jqf.FormatVector(numbers)) + `}`
					return types.KVSet{Keyspace: "default", Key: benchmarkStateKey(i), Value: types.JSON(value)}
				}))
			})
		}
	}
}

func BenchmarkSet_Vector(b *testing.B) {
	for _, keyCount := range []int{1, 100} {
		b.Run(fmt.Sprintf("keys:%d", keyCount), func(b *testing.B) {
			benchmarkVectorFields(b, keyCount, func(b *testing.B, sets []types.KVSet) {
				db := NewDatabases(b, 1, WithDisableVerbose())[0]

				b.ReportAllocs()
				for b.Loop() {
					requireSet(b, db, sets)
				}
			})
		})
	}
}

// BenchmarkPatch_Vector changes the number next to a vector, which has to be kept
func BenchmarkPatch_Vector(b *testing.B) {
	benchmarkVectorFields(b, 1, func(b *testing.B, sets []types.KVSet) {
		db := NewDatabases(b, 1, WithDisableVerbose())[0]
		requireSet(b, db, sets)
		key := types.KVGet{Keyspace: sets[0].Keyspace, Key: sets[0].Key}

		b.ReportAllocs()
		for b.Loop() {
			requirePatch(b, db, key, patchIncrement("n", `1`))
		}
	})
}
