package block_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/maintenance/distributor"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/treeblock"
	"github.com/0xB1a60/morodb/internal/vfs"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// TestTreeBlock_MatchesSQLite compares a few seeds, FuzzTreeBlock_MatchesSQLite as many as there is time for
func TestTreeBlock_MatchesSQLite(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			matchSQLite(t, seed)
		})
	}
}

// FuzzTreeBlock_MatchesSQLite needs only a seed, the changes are made from it
func FuzzTreeBlock_MatchesSQLite(f *testing.F) {
	f.Add(uint64(6))
	f.Fuzz(matchSQLite)
}

// matchSQLite compacts the same random changes into SQLite and tree blocks, a few times in a row,
// both must hold the same keys split at the same places
func matchSQLite(t *testing.T, seed uint64) {
	random := rand.New(rand.NewPCG(seed, 1))
	blockSize := int64(64<<10 + random.IntN(192<<10))
	newKey := randomKeys(random)

	store := &memoryStorage{objects: map[string]memoryObject{}}
	now := time.Now().UTC().Truncate(time.Second)

	var sqliteBlocks []storage.BlockFile
	var treeBlocks []string
	useCompression := random.IntN(2) == 0

	const rounds = 4
	for round := range rounds {
		// a compaction starts with an empty directory, the blocks are in the store
		vfsClient := newVFS(t)

		// later rounds expire the keys written in the earlier ones
		expiredBefore := now.Add(time.Duration(round) * time.Hour)

		var newCompression *bool
		if round > 0 && random.IntN(2) == 0 {
			useCompression = !useCompression
			newCompression = &useCompression
		}

		ml := newMergeLog(t, vfsClient, randomSets(random, newKey, now, round), useCompression, expiredBefore)

		// first, as the SQLite compaction empties the merge log
		opts := compactOptions(t, ml, treeBlocks)
		opts.ExpiredBefore = expiredBefore
		opts.Compression = treeCompression(newCompression)
		opts.BlockSize = blockSize
		outputs, err := treeblock.Compact(t.Context(), opts)
		require.NoError(t, err)

		var writeBlocks []*writeblock.Block
		for _, blockFile := range sqliteBlocks {
			restoreWriteBlock(t, vfsClient, store, blockFile)
			wb := loadWriteBlock(t, vfsClient, blockFile.Name, &blockFile)
			require.NoError(t, wb.RemoveExpired(t.Context(), expiredBefore))
			writeBlocks = append(writeBlocks, wb)
		}
		if len(writeBlocks) == 0 {
			writeBlocks = append(writeBlocks, loadWriteBlock(t, vfsClient, "new", nil))
		}
		for _, wb := range writeBlocks {
			require.NoError(t, wb.Add(t.Context(), benchmarkKeyspace, ml))
		}
		require.NoError(t, writeBlocks[len(writeBlocks)-1].AddAll(t.Context(), benchmarkKeyspace, ml))
		if newCompression != nil {
			for _, wb := range writeBlocks {
				require.NoError(t, wb.SetCompression(t.Context(), *newCompression))
			}
		}

		sqliteBlocks, err = distributor.New(distributorConfig(vfsClient, store, blockSize), writeBlocks).Run(t.Context())
		require.NoError(t, err)
		slices.SortFunc(sqliteBlocks, func(a, b storage.BlockFile) int {
			return strings.Compare(a.Low, b.Low)
		})

		require.Len(t, outputs, len(sqliteBlocks))
		treeBlocks = nil
		for i, blockFile := range sqliteBlocks {
			require.Equal(t, blockFile.Low, outputs[i].Low)
			require.Equal(t, blockFile.High, outputs[i].High)
			require.Equal(t, blockFile.Count, outputs[i].Count)
			require.Equal(t, blockFile.ExpiringCount, outputs[i].ExpiringCount)
			require.Len(t, outputs[i].KeyHashes, int(blockFile.Count))
			treeBlocks = append(treeBlocks, outputs[i].Path)
		}

		requireSameReads(t, store, sqliteBlocks, treeBlocks, uint64(round+1))
	}

	// the last blocks hold what is left of all rounds. One by one, as a smaller block would be split at another place
	noChanges := newMergeLog(t, newVFS(t), nil, false, now)
	for _, setting := range []treeblock.Compression{treeblock.CompressionZstd, treeblock.CompressionZstdDictionary} {
		var compressed []string
		for _, filePath := range treeBlocks {
			opts := compactOptions(t, noChanges, []string{filePath})
			opts.Compression = setting
			outputs, err := treeblock.Compact(t.Context(), opts)
			require.NoError(t, err)
			require.Len(t, outputs, 1)
			compressed = append(compressed, outputs[0].Path)
		}
		requireSameReads(t, store, sqliteBlocks, compressed, rounds)
	}
}

// randomKeys returns a function for the keys of one database: short ones, ones which share a long prefix,
// ones of any bytes, or ones up to the longest allowed length. Each has only a few keys, so the rounds of changes update
// and delete each other's keys
func randomKeys(random *rand.Rand) func() string {
	const maxKeyLength = 10_240

	shape := random.IntN(4)
	prefix := strings.Repeat("tenant/", 1+random.IntN(200))
	return func() string {
		number := random.IntN(800)
		key := benchmarkKey(number)
		switch shape {
		case 1:
			key = prefix + key
		case 2:
			// the same bytes for the same number, a zero byte in a key is valid
			keyRandom := rand.New(rand.NewPCG(uint64(number), 2))
			raw := make([]byte, 1+keyRandom.IntN(24))
			for i := range raw {
				raw[i] = byte(keyRandom.IntN(128))
			}
			key = string(raw)
		case 3:
			if number%10 == 0 {
				key += strings.Repeat("x", maxKeyLength-len(key))
			}
		}

		// keys which are prefixes of others, and are not ASCII
		suffix := ""
		switch random.IntN(10) {
		case 0:
			suffix = "-ключ"
		case 1:
			suffix = "\x00"
		}
		return key[:min(len(key), maxKeyLength-len(suffix))] + suffix
	}
}

// randomSets changes random keys
func randomSets(random *rand.Rand, newKey func() string, now time.Time, round int) []types.KVSet {
	// around the sizes from which a value is compressed, and kept apart from its key
	sizes := []int{0, 1, 10, 100, 511, 512, 513, 900, 1023, 1024, 1100, 1900, 2100, 3000, 5000, 60_000, 1_200_000}
	if random.IntN(20) != 0 {
		sizes = sizes[:len(sizes)-1]
	}

	sets := make(map[string]types.KVSet)
	for range 400 {
		set := types.KVSet{Keyspace: benchmarkKeyspace, Key: newKey()}
		if round > 0 && random.IntN(4) == 0 {
			set.IsDeleted = true
		} else {
			size := sizes[random.IntN(len(sizes))]
			set.Value = benchmarkValue(size, random.Uint64())[:size]
			if random.IntN(3) == 0 {
				expiresAt := now.Add(time.Duration(round)*time.Hour + time.Duration(1+random.IntN(240))*time.Minute)
				set.ExpiresAt = &expiremarker.ExpireMarker{Time: &expiresAt}
			}
		}
		sets[set.Key] = set
	}
	return slices.Collect(maps.Values(sets))
}

func restoreWriteBlock(t *testing.T, vfsClient vfs.Client, store *memoryStorage, blockFile storage.BlockFile) {
	t.Helper()

	object, err := store.GetObject(t.Context(), block.BasePath(blockFile.KeyspacePath, blockFile.Name)+block.FileExtension)
	require.NoError(t, err)
	require.NoError(t, vfsClient.Write(workPath(blockFile.Name)+block.FileExtension, object.Body))
}

// requireSameReads compares every kind of read of the blocks at the same position
func requireSameReads(t *testing.T, store *memoryStorage, sqliteBlocks []storage.BlockFile, treeBlocks []string, version uint64) {
	t.Helper()

	sm := changelog.StorageMetadata{
		BlockVersion: version,
		Blocks:       sqliteBlocks,
		Settings:     changelog.DatabaseSettings{BlockIndex: true},
	}
	client, err := block.New(newVFS(t), store, metricnoop.NewMeterProvider(), 100, sm)
	require.NoError(t, err)
	defer client.Close()

	readBlocks, release, err := client.ReadBlocks(t.Context(), sm, benchmarkKeyspace)
	require.NoError(t, err)
	defer release()
	require.Len(t, readBlocks, len(treeBlocks))

	for i, filePath := range treeBlocks {
		reader, err := treeblock.Open(filePath, treeblock.CacheSize)
		require.NoError(t, err)

		scanned := scanTree(t, reader, nil)
		require.Len(t, scanned, int(sqliteBlocks[i].Count))

		// unsorted, twice, with keys that do not exist before, between and after the ones that do
		keys := []string{"zzz", "aaa", "\x7f\x7f", "\x01"}
		for _, kv := range slices.Backward(scanned) {
			keys = append(keys, kv.Key, kv.Key+"-absent", kv.Key)
		}

		wantKVs, err := readBlocks[i].Get(t.Context(), keys)
		require.NoError(t, err)
		require.Equal(t, wantKVs, scanned)

		gotKVs, err := reader.Get(t.Context(), keys)
		require.NoError(t, err)
		require.Equal(t, wantKVs, gotKVs)

		wantKeys, err := readBlocks[i].Exist(t.Context(), keys)
		require.NoError(t, err)
		gotKeys, err := reader.Exist(t.Context(), keys)
		require.NoError(t, err)
		require.Equal(t, wantKeys, gotKeys)

		// from a key of the block, which is exclusive, and from one that is not in it
		middle := len(scanned) / 2
		require.Equal(t, scanned[middle+1:], scanTree(t, reader, &scanned[middle].Key))
		between := scanned[middle].Key + "-absent"
		after := slices.DeleteFunc(slices.Clone(scanned), func(kv block.KV) bool { return kv.Key <= between })
		require.Equal(t, after, scanTree(t, reader, &between))
		require.Empty(t, scanTree(t, reader, &scanned[len(scanned)-1].Key))

		require.NoError(t, reader.Close())
	}
}

func scanTree(t testing.TB, reader *treeblock.Reader, startKey *string) []block.KV {
	t.Helper()

	it := reader.Scan(startKey)

	result := []block.KV{}
	for {
		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		if !ok {
			break
		}
		kv, err := it.KV()
		require.NoError(t, err)
		result = append(result, kv)
	}
	return result
}
