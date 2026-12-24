package morodb

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// benchmarkReadDataSize is the least data the read benchmarks write, 4x the 2MB SQLite page cache of the log,
// so random reads of small values are not all served from it
const benchmarkReadDataSize = 8 << 20

var benchmarkBlockCompactionConfig = types.CompactionConfig{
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
}

func BenchmarkCompareAndSet(b *testing.B) {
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
				set, err := firstDb.CompareAndSetKVs(b.Context(), []types.KVGet{key}, func(_ []types.KV) ([]types.KVCompareAndSet, error) {
					return []types.KVCompareAndSet{
						{
							Keyspace: key.Keyspace,
							Key:      key.Key,
							Value:    tCase.Value,
						},
					}, nil
				})
				require.NoError(b, err)
				require.NotNil(b, set)
			}
		})
	}
}

func BenchmarkWatch_Subscribe(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		ctx, cancel := context.WithCancel(b.Context())
		watch, err := firstDb.WatchKVs(ctx, types.WatchAll())
		require.NoError(b, err)
		require.NotNil(b, watch)

		cancel()
		for range watch {
		}
	}
}

func BenchmarkWatch_SetDelivery(b *testing.B) {
	cases, err := generateJSONSizes()
	require.NoError(b, err)

	for _, tCase := range cases {
		b.Run(tCase.Name, func(b *testing.B) {
			dbs := NewDatabases(b, 1, WithDisableVerbose())
			firstDb := dbs[0]

			ctx, cancel := context.WithCancel(b.Context())
			watch, err := firstDb.WatchKVs(ctx, types.WatchKeyspace("default"))
			require.NoError(b, err)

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
					if res.HighVersion >= set.Version {
						break
					}
				}
			}

			b.StopTimer()
			cancel()
			for range watch {
			}
		})
	}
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

func BenchmarkNewSnapshotRead(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		got, _, err := firstDb.NewSnapshotRead(b.Context())
		require.NoError(b, err)
		require.NotNil(b, got)
	}
}

func BenchmarkGetSnapshotRead(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	_, id, err := firstDb.NewSnapshotRead(b.Context())
	require.NoError(b, err)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		got, err := firstDb.GetSnapshotRead(b.Context(), *id)
		require.NoError(b, err)
		require.NotNil(b, got)
	}
}

func BenchmarkNewSnapshotFreeze(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		sr, id, err := firstDb.NewSnapshotFreeze(b.Context())
		require.NoError(b, err)
		require.NotNil(b, sr)

		b.StopTimer()
		err = firstDb.RemoveSnapshotFreeze(b.Context(), *id)
		require.NoError(b, err)
		b.StartTimer()
	}
}

func BenchmarkGetSnapshotFreeze(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	_, id, err := firstDb.NewSnapshotFreeze(b.Context())
	require.NoError(b, err)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		got, getErr := firstDb.GetSnapshotFreeze(b.Context(), *id)
		require.NoError(b, getErr)
		require.NotNil(b, got)
	}

	b.StopTimer()
	err = firstDb.RemoveSnapshotFreeze(b.Context(), *id)
	require.NoError(b, err)
}

func BenchmarkRemoveSnapshotFreeze(b *testing.B) {
	dbs := NewDatabases(b, 1, WithDisableVerbose())
	firstDb := dbs[0]

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		b.StopTimer()
		_, id, err := firstDb.NewSnapshotFreeze(b.Context())
		require.NoError(b, err)
		b.StartTimer()

		err = firstDb.RemoveSnapshotFreeze(b.Context(), *id)
		require.NoError(b, err)
	}
}
