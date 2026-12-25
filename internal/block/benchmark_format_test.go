package block_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/FastFilter/xorfilter"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/maintenance/distributor"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/treeblock"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// The BenchmarkFormat benchmarks run the same operation on the same data in both formats, directly on an open block,
// without locating it and without the log. The other benchmarks measure only the SQLite blocks in use.

type formatBlock interface {
	Get(ctx context.Context, keys []string) ([]block.KV, error)
	Exist(ctx context.Context, keys []string) ([]block.KeyVersioned, error)
	scan(b *testing.B, withValues bool) int
}

type sqliteFormat struct {
	*block.ReadBlock
}

// scan reads the rows as the cursors of mergeiter and presenceiter do
func (s sqliteFormat) scan(b *testing.B, withValues bool) int {
	db, release, err := s.DB(b.Context())
	require.NoError(b, err)
	defer release()

	query := "SELECT key, expires_at FROM kvs ORDER BY key"
	if withValues {
		query = "SELECT key, compression, value, version, expires_at FROM kvs ORDER BY key"
	}
	rows, err := db.QueryContext(b.Context(), query)
	require.NoError(b, err)

	count := 0
	for rows.Next() {
		var key string
		var compressionType compression.Type
		var value sql.RawBytes
		var version uint64
		var expiresAt sql.NullString

		if !withValues {
			require.NoError(b, rows.Scan(&key, &expiresAt))
			count++
			continue
		}

		require.NoError(b, rows.Scan(&key, &compressionType, &value, &version, &expiresAt))
		if compressionType == compression.None {
			_ = append([]byte(nil), value...)
		} else {
			_, err = compression.Decompress(value, compressionType)
			require.NoError(b, err)
		}
		count++
	}
	require.NoError(b, rows.Err())
	require.NoError(b, rows.Close())
	return count
}

type treeFormat struct {
	*treeblock.Reader
}

func (t treeFormat) scan(b *testing.B, withValues bool) int {
	it := t.Scan(nil)

	count := 0
	for {
		ok, err := it.Next(b.Context())
		require.NoError(b, err)
		if !ok {
			break
		}
		if withValues {
			_, err = it.KV()
			require.NoError(b, err)
		} else {
			_ = it.Key()
		}
		count++
	}
	return count
}

func openTree(b *testing.B, filePath string) *treeblock.Reader {
	b.Helper()

	reader, err := treeblock.Open(filePath, treeblock.CacheSize)
	require.NoError(b, err)
	return reader
}

func BenchmarkFormat_Read(b *testing.B) {
	for _, tCase := range []benchmarkCase{
		{name: "256B", valueSize: 256},
		{name: "1KB", valueSize: 1 << 10, compression: true},
		{name: "3KB", valueSize: 3 << 10, compression: true},
		{name: "10KB", valueSize: 10 << 10, compression: true},
		{name: "100KB", valueSize: 100 << 10, compression: true},
		{name: "1MB", valueSize: 1 << 20, compression: true},
	} {
		b.Run(tCase.name, func(b *testing.B) {
			f := newFixture(b, fixtureOptions{benchmarkCase: tCase, tree: true})

			readBlocks, release, err := f.newClient(b).ReadBlocks(b.Context(), f.sm, benchmarkKeyspace)
			require.NoError(b, err)
			defer release()
			require.Len(b, readBlocks, 1)

			benchmarkFormatReads(b, f, "sqlite", sqliteFormat{readBlocks[0]})

			reader := openTree(b, f.treePath)
			benchmarkFormatReads(b, f, "tree", treeFormat{reader})
			require.NoError(b, reader.Close())
		})
	}
}

func benchmarkFormatReads(b *testing.B, f *fixture, format string, target formatBlock) {
	many := make([]string, min(100, len(f.keys)))
	for i := range many {
		many[i] = f.keys[i*(len(f.keys)/len(many))]
	}

	// between the keys of the block
	absent := make([]string, len(f.keys))
	for i, key := range f.keys {
		absent[i] = key + "-absent"
	}

	b.Run("get/"+format, func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			i := rand.IntN(len(f.keys))
			got, err := target.Get(b.Context(), f.keys[i:i+1])
			require.NoError(b, err)
			require.Len(b, got, 1)
		}
	})

	b.Run("get-parallel/"+format, func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				i := rand.IntN(len(f.keys))
				got, err := target.Get(b.Context(), f.keys[i:i+1])
				if err != nil || len(got) != 1 {
					b.Errorf("got %d keys, err: %v", len(got), err)
					return
				}
			}
		})
	})

	b.Run(fmt.Sprintf("get-many-%d/%s", len(many), format), func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			got, err := target.Get(b.Context(), many)
			require.NoError(b, err)
			require.Len(b, got, len(many))
		}
	})

	b.Run("exist/"+format, func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			i := rand.IntN(len(f.keys))
			got, err := target.Exist(b.Context(), f.keys[i:i+1])
			require.NoError(b, err)
			require.Len(b, got, 1)
		}
	})

	b.Run("absent/"+format, func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			i := rand.IntN(len(absent))
			got, err := target.Get(b.Context(), absent[i:i+1])
			require.NoError(b, err)
			require.Empty(b, got)
		}
	})

	b.Run("scan/"+format, func(b *testing.B) {
		b.SetBytes(benchmarkDataSize)
		b.ReportAllocs()
		for b.Loop() {
			require.Equal(b, len(f.keys), target.scan(b, true))
		}
	})

	b.Run("scan-keys/"+format, func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			require.Equal(b, len(f.keys), target.scan(b, false))
		}
	})
}

// BenchmarkFormat_Cold opens the block, reads one key and closes it
func BenchmarkFormat_Cold(b *testing.B) {
	f := newFixture(b, fixtureOptions{benchmarkCase: benchmarkWriteCases[0], tree: true})

	b.Run("sqlite", func(b *testing.B) {
		client := f.newClient(b)
		readBlocks, release, err := client.ReadBlocks(b.Context(), f.sm, benchmarkKeyspace)
		require.NoError(b, err)
		defer release()

		b.ReportAllocs()
		for b.Loop() {
			_, err = readBlocks[0].Get(b.Context(), f.keys[:1])
			require.NoError(b, err)
			client.Close()
		}
	})

	b.Run("tree", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			reader := openTree(b, f.treePath)
			_, err := reader.Get(b.Context(), f.keys[:1])
			require.NoError(b, err)
			require.NoError(b, reader.Close())
		}
	})

}

// BenchmarkFormat_Compact runs a whole compaction of one block with changes for 10% of its keys, half of them updates and
// the rest deletes and inserts: from the copy of the block to the uploaded new blocks with their checksums and indexes
func BenchmarkFormat_Compact(b *testing.B) {
	for _, tCase := range benchmarkWriteCases {
		b.Run(tCase.name, func(b *testing.B) {
			f := newFixture(b, fixtureOptions{benchmarkCase: tCase, tree: true, expireEvery: 100})

			var sets []types.KVSet
			for i := 0; i < len(f.keys); i += 10 {
				set := types.KVSet{Keyspace: benchmarkKeyspace, Key: f.keys[i]}
				switch i / 10 % 4 {
				case 0:
					set.IsDeleted = true
				case 1:
					set.Key += "-new"
					fallthrough
				default:
					set.Value = benchmarkValue(tCase.valueSize, uint64(len(f.keys)+i))
				}
				sets = append(sets, set)
			}

			for _, action := range []struct {
				name        string
				blockSize   int64
				compression *bool
			}{
				{name: "merge", blockSize: benchmarkSingleBlock},
				{name: "merge-split", blockSize: benchmarkDataSize / 8},
				{name: "merge-decompress", blockSize: benchmarkSingleBlock, compression: new(false)},
			} {
				b.Run(action.name+"/sqlite", func(b *testing.B) {
					benchmarkSQLiteCompact(b, f, sets, action.blockSize, action.compression)
				})
				b.Run(action.name+"/tree", func(b *testing.B) {
					benchmarkTreeCompact(b, f, sets, action.blockSize, action.compression)
				})

			}
		})
	}
}

func benchmarkSQLiteCompact(b *testing.B, f *fixture, sets []types.KVSet, blockSize int64, newCompression *bool) {
	expiredBefore := f.expiresAt.Add(time.Minute)

	vfsClient := newVFS(b)
	ml := newMergeLog(b, vfsClient, sets, true, time.Now())
	mergeLogPath := path.Join(benchmarkWorkDir, path.Base(ml.Path()))
	require.NoError(b, vfsClient.Copy(mergeLogPath, mergeLogPath+".full"))

	// the published block, which a compaction copies
	require.NoError(b, vfsClient.Mkdir(block.Dir))
	blockFile := f.restoreBlock(b, vfsClient)
	published := path.Join(block.Dir, "published"+block.FileExtension)
	copied := workPath(blockFile.Name) + block.FileExtension
	require.NoError(b, vfsClient.Move(copied, published))

	b.SetBytes(benchmarkDataSize)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		require.NoError(b, vfsClient.Remove(path.Dir(copied)))
		require.NoError(b, vfsClient.Mkdir(path.Dir(copied)))
		require.NoError(b, vfsClient.Remove(mergeLogPath))
		require.NoError(b, vfsClient.Copy(mergeLogPath+".full", mergeLogPath))
		b.StartTimer()

		require.NoError(b, vfsClient.Copy(published, copied))
		wb := loadWriteBlock(b, vfsClient, blockFile.Name, &blockFile)
		require.NoError(b, wb.RemoveExpired(b.Context(), expiredBefore))
		require.NoError(b, wb.Add(b.Context(), benchmarkKeyspace, ml))
		require.NoError(b, wb.AddAll(b.Context(), benchmarkKeyspace, ml))
		if newCompression != nil {
			require.NoError(b, wb.SetCompression(b.Context(), *newCompression))
		}
		_, err := distributor.New(distributorConfig(vfsClient, &memoryStorage{discard: true}, blockSize), []*writeblock.Block{wb}).Run(b.Context())
		require.NoError(b, err)
	}
}

func benchmarkTreeCompact(b *testing.B, f *fixture, sets []types.KVSet, blockSize int64, newCompression *bool) {
	ml := newMergeLog(b, newVFS(b), sets, true, time.Now())
	opts := compactOptions(b, ml, []string{f.treePath})
	opts.ExpiredBefore = f.expiresAt.Add(time.Minute)
	opts.BlockSize = blockSize
	opts.Compression = treeCompression(newCompression)

	b.SetBytes(benchmarkDataSize)
	b.ReportAllocs()
	for b.Loop() {
		outputs, err := treeblock.Compact(b.Context(), opts)
		require.NoError(b, err)
		for _, output := range outputs {
			indexPath := output.Path + "idx"
			writeIndex(b, indexPath, output.KeyHashes)
			readFile(b, indexPath)
			readFile(b, output.Path)
		}

		b.StopTimer()
		for _, output := range outputs {
			require.NoError(b, os.Remove(output.Path))
			require.NoError(b, os.Remove(output.Path+"idx"))
		}
		b.StartTimer()
	}
}

func writeIndex(b *testing.B, filePath string, hashes []uint64) {
	filter, err := xorfilter.NewBinaryFuse[uint16](hashes)
	require.NoError(b, err)
	file, err := os.Create(filepath.Clean(filePath))
	require.NoError(b, err)
	require.NoError(b, filter.Save(file))
	require.NoError(b, file.Close())
}

// readFile reads the file as an upload does, the same as the discarding storage of the SQLite side
func readFile(b *testing.B, filePath string) {
	file, err := os.Open(filepath.Clean(filePath))
	require.NoError(b, err)
	_, err = io.Copy(io.Discard, file)
	require.NoError(b, err)
	require.NoError(b, file.Close())
}
