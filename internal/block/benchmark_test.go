package block_test

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"path"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/maintenance/blockidx"
	"github.com/0xB1a60/morodb/internal/maintenance/distributor"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/mergeiter"
	"github.com/0xB1a60/morodb/internal/presenceiter"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// The benchmarks cover every operation done against a block, BLOCK_OPERATIONS.md describes each one.
// They only use what the callers of a block use, so they stay valid when the format of the block changes;
// BenchmarkBlockWrite_Move is the exception, it creates the table the distributor plans the moves in.

func BenchmarkBlockGet(b *testing.B) {
	for _, tCase := range benchmarkReadCases {
		b.Run(tCase.name, func(b *testing.B) {
			f := newFixture(b, fixtureOptions{benchmarkCase: tCase})
			client := f.newClient(b)
			gets := f.gets(len(f.keys))

			b.ReportAllocs()
			for b.Loop() {
				i := rand.IntN(len(gets))
				got, err := client.Get(b.Context(), f.sm, time.Now(), gets[i:i+1])
				require.NoError(b, err)
				require.Len(b, got, 1)
			}
		})
	}
}

func BenchmarkBlockGet_Parallel(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0]})
	client := f.newClient(b)
	gets := f.gets(len(f.keys))

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i := rand.IntN(len(gets))
			got, err := client.Get(b.Context(), f.sm, time.Now(), gets[i:i+1])
			if err != nil || len(got) != 1 {
				b.Errorf("got %d keys, err: %v", len(got), err)
				return
			}
		}
	})
}

// BenchmarkBlockGet_Many reads keys spread over the whole keyspace, from one block and from several blocks at once
func BenchmarkBlockGet_Many(b *testing.B) {
	for _, blocks := range []struct {
		name string
		size int64
	}{
		{name: "single-block"},
		{name: "multiple-blocks", size: benchmarkDataSize / 8},
	} {
		f := newFixture(b, fixtureOptions{
			valueSize: 1 << 10,
			blockSize: blocks.size,
		})
		client := f.newClient(b)

		for _, keyCount := range []int{10, 100} {
			b.Run(blocks.name+"/"+keysName(keyCount), func(b *testing.B) {
				gets := f.gets(keyCount)

				b.ReportAllocs()
				for b.Loop() {
					got, err := client.Get(b.Context(), f.sm, time.Now(), gets)
					require.NoError(b, err)
					require.Len(b, got, keyCount)
				}
				b.ReportMetric(float64(len(f.sm.Blocks)), "blocks")
			})
		}
	}
}

// BenchmarkBlockGet_Cold reads one key from a block that is not open: open, read and close
func BenchmarkBlockGet_Cold(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0]})
	client := f.newClient(b)
	gets := f.gets(1)

	b.ReportAllocs()
	for b.Loop() {
		got, err := client.Get(b.Context(), f.sm, time.Now(), gets)
		require.NoError(b, err)
		require.Len(b, got, 1)

		// closes the open blocks, the client stays usable
		client.Close()
	}
}

func BenchmarkBlockExist(b *testing.B) {
	for _, tCase := range benchmarkReadCases {
		b.Run(tCase.name, func(b *testing.B) {
			f := newFixture(b, fixtureOptions{benchmarkCase: tCase})
			client := f.newClient(b)
			gets := f.gets(len(f.keys))

			b.ReportAllocs()
			for b.Loop() {
				i := rand.IntN(len(gets))
				got, err := client.Exist(b.Context(), f.sm, time.Now(), gets[i:i+1])
				require.NoError(b, err)
				require.Len(b, got, 1)
			}
		})
	}
}

func BenchmarkBlockExist_Many(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0]})
	client := f.newClient(b)

	for _, keyCount := range []int{10, 100} {
		b.Run(keysName(keyCount), func(b *testing.B) {
			gets := f.gets(keyCount)

			b.ReportAllocs()
			for b.Loop() {
				got, err := client.Exist(b.Context(), f.sm, time.Now(), gets)
				require.NoError(b, err)
				require.Len(b, got, keyCount)
			}
		})
	}
}

// BenchmarkBlock_Absent looks up keys inside the key range of the block that it does not hold,
// with the index they rarely reach the block, without it they always do
func BenchmarkBlock_Absent(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0]})

	// every key but the last, a key after it is out of the range of the block
	gets := make([]types.KVGet, len(f.keys)-1)
	for i := range gets {
		gets[i] = types.KVGet{Keyspace: benchmarkKeyspace, Key: f.keys[i] + "-absent"}
	}

	for _, blockIndex := range []bool{true, false} {
		indexed := *f
		indexed.sm.Settings.BlockIndex = blockIndex
		client := indexed.newClient(b)

		b.Run(fmt.Sprintf("Get/index=%t", blockIndex), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				i := rand.IntN(len(gets))
				got, err := client.Get(b.Context(), indexed.sm, time.Now(), gets[i:i+1])
				require.NoError(b, err)
				require.Empty(b, got)
			}
		})

		b.Run(fmt.Sprintf("Exist/index=%t", blockIndex), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				i := rand.IntN(len(gets))
				got, err := client.Exist(b.Context(), indexed.sm, time.Now(), gets[i:i+1])
				require.NoError(b, err)
				require.Empty(b, got)
			}
		})
	}
}

// BenchmarkBlockScan lists the keyspace in key order with an empty log, so every row comes from the block
func BenchmarkBlockScan(b *testing.B) {
	for _, tCase := range benchmarkReadCases {
		b.Run(tCase.name, func(b *testing.B) {
			f := newFixture(b, fixtureOptions{benchmarkCase: tCase})
			client := f.newClient(b)
			log := newChangelogClient(b, newVFS(b))

			b.Run("full", func(b *testing.B) {
				b.SetBytes(benchmarkDataSize)
				b.ReportAllocs()
				for b.Loop() {
					scan(b, f, client, log, nil, len(f.keys))
				}
			})

			b.Run("page", func(b *testing.B) {
				// at most the half of the block after the start key
				limit := min(100, len(f.keys)/2-1)
				startKey := f.keys[len(f.keys)/2]

				b.ReportAllocs()
				for b.Loop() {
					scan(b, f, client, log, &startKey, limit)
				}
				b.ReportMetric(float64(limit), "keys")
			})
		})
	}
}

func scan(b *testing.B, f *fixture, client *block.Client, log *changelog.Client, startKey *string, limit int) {
	readBlocks, release, err := client.ReadBlocks(b.Context(), f.sm, benchmarkKeyspace)
	require.NoError(b, err)
	defer release()

	it, err := mergeiter.New(b.Context(), f.sm, log, readBlocks, mergeiter.Options{
		Keyspace:   benchmarkKeyspace,
		StartKey:   startKey,
		ServerTime: time.Now(),
	})
	require.NoError(b, err)

	for i := range limit {
		item, err := it.Next(b.Context())
		if err != nil || item == nil {
			b.Fatalf("got no item at %d, err: %v", i, err)
		}
	}
	require.NoError(b, it.Close())
}

// BenchmarkBlockPresence checks if the keyspace has a live key: the first key is live, or every key has expired
func BenchmarkBlockPresence(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0], expireEvery: 1})
	client := f.newClient(b)
	log := newChangelogClient(b, newVFS(b))

	for _, tCase := range []struct {
		name       string
		serverTime time.Time
		isEmpty    bool
	}{
		{name: "first-key-live", serverTime: f.expiresAt.Add(-time.Minute)},
		{name: "all-expired", serverTime: f.expiresAt.Add(time.Minute), isEmpty: true},
	} {
		b.Run(tCase.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				readBlocks, release, err := client.ReadBlocks(b.Context(), f.sm, benchmarkKeyspace)
				require.NoError(b, err)

				it, err := presenceiter.New(b.Context(), tCase.serverTime, f.sm, benchmarkKeyspace, log, readBlocks)
				require.NoError(b, err)
				isEmpty, err := it.IsEmpty(b.Context())
				require.NoError(b, err)
				require.Equal(b, tCase.isEmpty, isEmpty)

				require.NoError(b, it.Close())
				release()
			}
		})
	}
}

// BenchmarkBlockSync moves a client to a new block version, the object storage is in memory
func BenchmarkBlockSync(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0]})

	newSync := func(b *testing.B) func(blocks bool) {
		client, err := block.New(newVFS(b), f.store, metricnoop.NewMeterProvider(), 100, f.sm)
		require.NoError(b, err)
		b.Cleanup(client.Close)

		next := f.sm
		return func(blocks bool) {
			next.BlockVersion++
			next.Blocks = nil
			if blocks {
				next.Blocks = f.sm.Blocks
			}
			require.NoError(b, client.Sync(b.Context(), next))
		}
	}

	b.Run("unchanged-version", func(b *testing.B) {
		client := f.newClient(b)
		b.ReportAllocs()
		for b.Loop() {
			require.NoError(b, client.Sync(b.Context(), f.sm))
		}
	})

	// the file is already local: verify its checksum and load the index
	b.Run("local", func(b *testing.B) {
		sync := newSync(b)
		sync(true)

		b.ReportAllocs()
		for b.Loop() {
			sync(true)
		}
	})

	b.Run("download", func(b *testing.B) {
		sync := newSync(b)

		b.ReportAllocs()
		for b.Loop() {
			sync(true)

			b.StopTimer()
			sync(false)
			b.StartTimer()
		}
	})

	// the last version using the files is gone: close the block and remove its files
	b.Run("remove", func(b *testing.B) {
		sync := newSync(b)

		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			sync(true)
			b.StartTimer()

			sync(false)
		}
	})
}

// benchmarkWrite runs an operation of a compaction, on every iteration against an untouched copy of the block
func benchmarkWrite(b *testing.B, f *fixture, vfsClient vfs.Client, prepare func(), run func(wb *writeblock.Block) error) {
	b.SetBytes(benchmarkDataSize)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		blockFile := f.restoreBlock(b, vfsClient)
		wb := loadWriteBlock(b, vfsClient, blockFile.Name, &blockFile)
		if prepare != nil {
			prepare()
		}
		b.StartTimer()

		err := run(wb)

		b.StopTimer()
		require.NoError(b, err)
		wb.CloseDB(b.Context())
		b.StartTimer()
	}
}

func forWriteCases(b *testing.B, expireEvery int, run func(b *testing.B, tCase benchmarkCase, f *fixture)) {
	for _, tCase := range benchmarkWriteCases {
		b.Run(tCase.name, func(b *testing.B) {
			run(b, tCase, newFixture(b, fixtureOptions{benchmarkCase: tCase, expireEvery: expireEvery}))
		})
	}
}

// BenchmarkBlockWrite_Copy copies the block into the compaction directory
func BenchmarkBlockWrite_Copy(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)
		src := workPath(f.restoreBlock(b, vfsClient).Name) + block.FileExtension
		dst := workPath("copy") + block.FileExtension

		b.SetBytes(benchmarkDataSize)
		b.ReportAllocs()
		for b.Loop() {
			require.NoError(b, vfsClient.Copy(src, dst))

			b.StopTimer()
			require.NoError(b, vfsClient.Remove(dst))
			b.StartTimer()
		}
	})
}

// BenchmarkBlockWrite_Load opens and closes a block for writing
func BenchmarkBlockWrite_Load(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0]})
	vfsClient := newVFS(b)
	blockFile := f.restoreBlock(b, vfsClient)

	b.Run("existing", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			loadWriteBlock(b, vfsClient, blockFile.Name, &blockFile).CloseDB(b.Context())
		}
	})

	b.Run("new", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			loadWriteBlock(b, vfsClient, "new", nil).CloseDB(b.Context())

			b.StopTimer()
			require.NoError(b, vfsClient.Remove(workPath("new")+block.FileExtension))
			b.StartTimer()
		}
	})
}

// BenchmarkBlockWrite_RemoveExpired removes 10% of the keys, or finds that none of them has expired yet
func BenchmarkBlockWrite_RemoveExpired(b *testing.B) {
	forWriteCases(b, 10, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)

		b.Run("expired", func(b *testing.B) {
			benchmarkWrite(b, f, vfsClient, nil, func(wb *writeblock.Block) error {
				return wb.RemoveExpired(b.Context(), f.expiresAt.Add(time.Minute))
			})
		})

		b.Run("not-expired", func(b *testing.B) {
			benchmarkWrite(b, f, vfsClient, nil, func(wb *writeblock.Block) error {
				return wb.RemoveExpired(b.Context(), f.expiresAt.Add(-time.Minute))
			})
		})
	})
}

// BenchmarkBlockWrite_Merge merges changes for 10% of the keys of the block, Add followed by AddAll as in a compaction
func BenchmarkBlockWrite_Merge(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, tCase benchmarkCase, f *fixture) {
		for _, change := range []string{"update", "delete", "insert"} {
			b.Run(change, func(b *testing.B) {
				var sets []types.KVSet
				for i := 0; i < len(f.keys); i += 10 {
					set := types.KVSet{Keyspace: benchmarkKeyspace, Key: f.keys[i]}
					switch change {
					case "delete":
						set.IsDeleted = true
					case "insert":
						set.Key += "-new"
						fallthrough
					default:
						set.Value = benchmarkValue(tCase.valueSize, uint64(len(f.keys)+i))
					}
					sets = append(sets, set)
				}

				vfsClient := newVFS(b)
				ml := newMergeLog(b, vfsClient, sets, tCase.compression, time.Now())

				// merging empties the merge log, so it is restored for every iteration
				mergeLogPath := path.Join(benchmarkWorkDir, path.Base(ml.Path()))
				require.NoError(b, vfsClient.Copy(mergeLogPath, mergeLogPath+".full"))

				benchmarkWrite(b, f, vfsClient, func() {
					require.NoError(b, vfsClient.Remove(mergeLogPath))
					require.NoError(b, vfsClient.Copy(mergeLogPath+".full", mergeLogPath))
				}, func(wb *writeblock.Block) error {
					if err := wb.Add(b.Context(), benchmarkKeyspace, ml); err != nil {
						return err
					}
					return wb.AddAll(b.Context(), benchmarkKeyspace, ml)
				})
				require.NoError(b, ml.VerifyEmpty(b.Context()))
			})
		}
	})
}

// BenchmarkBlockWrite_SetCompression rewrites every value, after the compression setting was changed
func BenchmarkBlockWrite_SetCompression(b *testing.B) {
	for _, valueSize := range []int{1 << 10, 100 << 10} {
		for _, enabled := range []bool{true, false} {
			b.Run(fmt.Sprintf("%dKB/enabled=%t", valueSize>>10, enabled), func(b *testing.B) {
				f := newFixture(b, fixtureOptions{
					valueSize:   valueSize,
					compression: !enabled,
				})
				benchmarkWrite(b, f, newVFS(b), nil, func(wb *writeblock.Block) error {
					return wb.SetCompression(b.Context(), enabled)
				})
			})
		}
	}
}

// BenchmarkBlockWrite_Move moves half of the keys into a new block
func BenchmarkBlockWrite_Move(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)
		planPath := vfsClient.Resolve(benchmarkWorkDir, "plan.db")
		createMovePlan(b, planPath, f.keys)

		var target *writeblock.Block
		benchmarkWrite(b, f, vfsClient, func() {
			if target != nil {
				target.CloseDB(b.Context())
			}
			require.NoError(b, vfsClient.Remove(workPath("target")+block.FileExtension))
			target = loadWriteBlock(b, vfsClient, "target", nil)
		}, func(wb *writeblock.Block) error {
			return target.MoveFrom(b.Context(), planPath, wb, 1, 2)
		})

		count, _, err := target.CountKeys(b.Context())
		require.NoError(b, err)
		require.EqualValues(b, len(f.keys)/2, count)
		target.CloseDB(b.Context())
	})
}

// createMovePlan creates the part of the distributor database a move reads, the second half of the keys goes to location 2
func createMovePlan(b *testing.B, filePath string, keys []string) {
	b.Helper()

	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).Build())
	require.NoError(b, err)

	tx, err := db.BeginTx(b.Context(), nil)
	require.NoError(b, err)
	_, err = tx.ExecContext(b.Context(), `CREATE TABLE future_distribution
(
    key          TEXT NOT NULL PRIMARY KEY,
    old_location INT  NOT NULL,
    new_location INT  NOT NULL
)`)
	require.NoError(b, err)
	for i, key := range keys {
		newLocation := 1
		if i >= len(keys)-len(keys)/2 {
			newLocation = 2
		}
		_, err = tx.ExecContext(b.Context(), "INSERT INTO future_distribution VALUES (?, 1, ?)", key, newLocation)
		require.NoError(b, err)
	}
	require.NoError(b, tx.Commit())
	require.NoError(b, db.Close())
}

// BenchmarkBlockWrite_Inspect reads what the metadata of a block needs, and checks if the block has changed
func BenchmarkBlockWrite_Inspect(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)
		blockFile := f.restoreBlock(b, vfsClient)
		wb := loadWriteBlock(b, vfsClient, blockFile.Name, &blockFile)
		defer wb.CloseDB(b.Context())

		b.Run("count-keys", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				count, _, err := wb.CountKeys(b.Context())
				require.NoError(b, err)
				require.EqualValues(b, len(f.keys), count)
			}
		})

		b.Run("low-high-keys", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				low, high, err := wb.LowHighKeys(b.Context())
				require.NoError(b, err)
				require.Equal(b, blockFile.Low, *low)
				require.Equal(b, blockFile.High, *high)
			}
		})

		b.Run("unchanged", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				unchanged, err := wb.Unchanged(blockFile.Low, blockFile.High, blockFile.Count, false)
				require.NoError(b, err)
				require.True(b, unchanged)
			}
		})
	})
}

// BenchmarkBlockWrite_Close checks the integrity of the block and closes it, a changed block is vacuumed before that
func BenchmarkBlockWrite_Close(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)
		for _, vacuum := range []bool{true, false} {
			b.Run(fmt.Sprintf("vacuum=%t", vacuum), func(b *testing.B) {
				benchmarkWrite(b, f, vfsClient, nil, func(wb *writeblock.Block) error {
					return wb.Close(b.Context(), vacuum)
				})
			})
		}
	})
}

// BenchmarkBlockWrite_Checksum hashes the file of the block, done after a write and on every Sync
func BenchmarkBlockWrite_Checksum(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)
		blockFile := f.restoreBlock(b, vfsClient)
		filePath := vfsClient.Resolve(workPath(blockFile.Name) + block.FileExtension)

		b.SetBytes(benchmarkDataSize)
		b.ReportAllocs()
		for b.Loop() {
			require.NoError(b, checksum.Verify(filePath, blockFile.Checksum))
		}
	})
}

// BenchmarkBlockWrite_BuildIndex reads every key of the block and builds, saves and uploads the filter
func BenchmarkBlockWrite_BuildIndex(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		vfsClient := newVFS(b)
		blockFile := f.restoreBlock(b, vfsClient)
		builder := blockidx.New(benchmarkTracer(), vfsClient, &memoryStorage{discard: true}, benchmarkKeyspace, path.Dir(workPath(blockFile.Name)))

		b.ReportAllocs()
		for b.Loop() {
			_, err := builder.BuildUpload(b.Context(), blockFile.Name)
			require.NoError(b, err)
		}
	})
}

// BenchmarkBlockWrite_Distribute runs everything a compaction does after the merge, for one block:
// unchanged keeps it, rewrite uploads it as one new block and split uploads it as several
func BenchmarkBlockWrite_Distribute(b *testing.B) {
	forWriteCases(b, 0, func(b *testing.B, _ benchmarkCase, f *fixture) {
		for _, tCase := range []struct {
			name      string
			blockSize int64
			isNew     bool
		}{
			{name: "unchanged", blockSize: benchmarkSingleBlock},
			{name: "rewrite", blockSize: benchmarkSingleBlock, isNew: true},
			{name: "split", blockSize: benchmarkDataSize / 8},
		} {
			b.Run(tCase.name, func(b *testing.B) {
				vfsClient := newVFS(b)
				cfg := distributorConfig(vfsClient, &memoryStorage{discard: true}, tCase.blockSize)
				workDir := path.Dir(workPath("any"))

				blockCount := 0
				b.SetBytes(benchmarkDataSize)
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					require.NoError(b, vfsClient.Remove(workDir))
					require.NoError(b, vfsClient.Mkdir(workDir))
					blockFile := f.restoreBlock(b, vfsClient)
					previous := &blockFile
					if tCase.isNew {
						previous = nil
					}
					wb := loadWriteBlock(b, vfsClient, blockFile.Name, previous)
					b.StartTimer()

					blocks, err := distributor.New(cfg, []*writeblock.Block{wb}).Run(b.Context())
					require.NoError(b, err)
					blockCount = len(blocks)
				}
				b.ReportMetric(float64(blockCount), "blocks")
			})
		}
	})
}
