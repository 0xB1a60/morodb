package treeblock

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/extendedsqlite/table"
)

const testKeyspace = "keyspace"

// change is a row of a merge log
type change struct {
	key     string
	deleted bool
	rec     record
	// keyspace is testKeyspace when empty
	keyspace string
	// expiresAt replaces the expiration of the record
	expiresAt *string
	// version replaces the one of the record
	version any
}

func writeMergeLog(t testing.TB, changes ...change) string {
	t.Helper()

	filePath := filepath.Join(t.TempDir(), "merge.log")
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).Write().Build())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, db.Close())
	}()
	_, err = db.ExecContext(t.Context(), table.KVs)
	require.NoError(t, err)

	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	for _, c := range changes {
		if c.keyspace == "" {
			c.keyspace = testKeyspace
		}
		expiresAt := c.expiresAt
		if c.rec.hasExpiration {
			expiresAt = new(strconv.FormatInt(c.rec.expiresAt, 10))
		}
		if c.version == nil {
			c.version = c.rec.version
		}
		_, err = tx.ExecContext(t.Context(),
			"INSERT INTO kvs (keyspace, key, value, is_deleted, version, compression, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			c.keyspace, c.key, c.rec.value, c.deleted, c.version, c.rec.compression, expiresAt)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	return filePath
}

func compactOptions(t testing.TB, mergeLogPath string, blocks ...string) CompactOptions {
	t.Helper()

	dir := t.TempDir()
	count := 0
	return CompactOptions{
		Keyspace:     testKeyspace,
		Blocks:       blocks,
		MergeLogPath: mergeLogPath,
		BlockSize:    1 << 30,
		NewPath: func() string {
			count++
			return filepath.Join(dir, fmt.Sprintf("%d.block", count))
		},
	}
}

// readEntries returns everything in the blocks as it is stored
func readEntries(t testing.TB, outputs []Output) []entry {
	t.Helper()

	var entries []entry
	for _, output := range outputs {
		err := eachRecord(t.Context(), output.Path, func(key string, rec record, d *dictionary) error {
			rec.value = slices.Clone(rec.value)
			entries = append(entries, entry{key: key, rec: rec, dictionary: d})
			return nil
		})
		require.NoError(t, err)
	}
	return entries
}

func small(version uint64) record {
	return record{version: version, value: fmt.Appendf(nil, "value of version %d", version)}
}

func TestCompact_Merge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		blocks  [][]string
		changes []change
		want    map[string]uint64
	}{
		{name: "nothing", want: map[string]uint64{}},
		{name: "only changes", changes: []change{{key: "a", rec: small(2)}, {key: "b", rec: small(2)}}, want: map[string]uint64{"a": 2, "b": 2}},
		{name: "only a block", blocks: [][]string{{"a", "b"}}, want: map[string]uint64{"a": 1, "b": 1}},
		{name: "before", blocks: [][]string{{"m"}}, changes: []change{{key: "a", rec: small(2)}, {key: "b", rec: small(2)}}, want: map[string]uint64{"a": 2, "b": 2, "m": 1}},
		{name: "after", blocks: [][]string{{"m"}}, changes: []change{{key: "x", rec: small(2)}, {key: "y", rec: small(2)}}, want: map[string]uint64{"m": 1, "x": 2, "y": 2}},
		{name: "between", blocks: [][]string{{"a", "z"}}, changes: []change{{key: "m", rec: small(2)}}, want: map[string]uint64{"a": 1, "m": 2, "z": 1}},
		{name: "between two blocks", blocks: [][]string{{"a", "b"}, {"y", "z"}}, changes: []change{{key: "m", rec: small(2)}}, want: map[string]uint64{"a": 1, "b": 1, "m": 2, "y": 1, "z": 1}},
		{name: "replaces the first and the last", blocks: [][]string{{"a", "b", "c"}}, changes: []change{{key: "a", rec: small(2)}, {key: "c", rec: small(2)}}, want: map[string]uint64{"a": 2, "b": 1, "c": 2}},
		{name: "deletes one", blocks: [][]string{{"a", "b", "c"}}, changes: []change{{key: "b", deleted: true}}, want: map[string]uint64{"a": 1, "c": 1}},
		{name: "deletes all", blocks: [][]string{{"a", "b"}, {"c"}}, changes: []change{{key: "a", deleted: true}, {key: "b", deleted: true}, {key: "c", deleted: true}}, want: map[string]uint64{}},
		{name: "deletes what is not there", blocks: [][]string{{"b"}}, changes: []change{{key: "a", deleted: true}, {key: "c", deleted: true}}, want: map[string]uint64{"b": 1}},
		{name: "only deletes", changes: []change{{key: "a", deleted: true}}, want: map[string]uint64{}},
		{name: "other keyspace", blocks: [][]string{{"a"}}, changes: []change{{key: "a", keyspace: "other", deleted: true}, {key: "b", keyspace: "keyspac", rec: small(2)}}, want: map[string]uint64{"a": 1}},
		// sorted by bytes in both
		{name: "order of bytes", blocks: [][]string{{"A", "a", "é"}}, changes: []change{{key: "B", rec: small(2)}, {key: "z", rec: small(2)}, {key: "а", rec: small(2)}}, want: map[string]uint64{"A": 1, "B": 2, "a": 1, "z": 2, "é": 1, "а": 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var blocks []string
			for _, keys := range tt.blocks {
				var entries []entry
				for _, key := range keys {
					entries = append(entries, entry{key: key, rec: small(1)})
				}
				blocks = append(blocks, writeEntries(t, entries...).Path)
			}
			outputs, err := Compact(t.Context(), compactOptions(t, writeMergeLog(t, tt.changes...), blocks...))
			require.NoError(t, err)

			entries := readEntries(t, outputs)
			keys := make([]string, 0, len(entries))
			for _, e := range entries {
				keys = append(keys, e.key)
				require.Equal(t, small(tt.want[e.key]), e.rec, "key %q", e.key)
			}
			require.ElementsMatch(t, slices.Collect(maps.Keys(tt.want)), keys)
			require.True(t, slices.IsSorted(keys))
			if len(tt.want) == 0 {
				require.Empty(t, outputs)
				return
			}
			require.Len(t, outputs, 1)
			require.Equal(t, uint64(len(tt.want)), outputs[0].Count)
			require.Equal(t, keys[0], outputs[0].Low)
			require.Equal(t, keys[len(keys)-1], outputs[0].High)
		})
	}
}

func TestCompact_Expiration(t *testing.T) {
	t.Parallel()

	expires := func(version uint64, at int64) record {
		rec := small(version)
		rec.hasExpiration = true
		rec.expiresAt = at
		return rec
	}
	blockPath := writeEntries(t,
		entry{key: "a-expired", rec: expires(1, 99)},
		entry{key: "b-now", rec: expires(1, 100)},
		entry{key: "c-later", rec: expires(1, 101)},
		entry{key: "d-never", rec: small(1)},
		entry{key: "e-extended", rec: expires(1, 50)},
		entry{key: "f-shortened", rec: expires(1, 500)},
	).Path
	opts := compactOptions(t, writeMergeLog(t,
		change{key: "e-extended", rec: expires(2, 200)},
		change{key: "f-shortened", rec: expires(2, 60)},
		change{key: "g-new expired", rec: expires(2, 60)},
		change{key: "h-new", rec: expires(2, 600)},
	), blockPath)
	opts.ExpiredBefore = time.Unix(100, 0)

	outputs, err := Compact(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, []entry{
		{key: "b-now", rec: expires(1, 100)},
		{key: "c-later", rec: expires(1, 101)},
		{key: "d-never", rec: small(1)},
		{key: "e-extended", rec: expires(2, 200)},
		{key: "h-new", rec: expires(2, 600)},
	}, readEntries(t, outputs))
	require.Equal(t, uint64(5), outputs[0].Count)
	require.Equal(t, uint64(4), outputs[0].ExpiringCount)
	require.Equal(t, "b-now", outputs[0].Low)
}

func TestCompact_Compression(t *testing.T) {
	t.Parallel()

	// around the size from which a value is compressed
	plain := map[string][]byte{
		"a": {},
		"b": bytes.Repeat([]byte("b"), 1_023),
		"c": bytes.Repeat([]byte("c"), 1_024),
		"d": bytes.Repeat([]byte("d"), 100_000),
	}
	var plainEntries []entry
	for _, key := range slices.Sorted(maps.Keys(plain)) {
		plainEntries = append(plainEntries, entry{key: key, rec: record{version: 1, value: plain[key]}})
	}
	mergeLog := writeMergeLog(t, change{key: "e", rec: record{version: 1, value: plain["d"]}})
	plain["e"] = plain["d"]

	path := writeEntries(t, plainEntries...).Path
	var previous Output
	// keep, compress, keep, compress again, decompress, decompress again
	for i, setting := range []Compression{CompressionKeep, CompressionMinLZ, CompressionKeep, CompressionMinLZ, CompressionNone, CompressionNone} {
		opts := compactOptions(t, mergeLog, path)
		opts.Compression = setting
		outputs, err := Compact(t.Context(), opts)
		require.NoError(t, err)
		require.Len(t, outputs, 1)

		compressed := i >= 1 && i <= 3
		for _, e := range readEntries(t, outputs) {
			want := compression.None
			if compressed {
				want = compression.CalculateType(plain[e.key])
			}
			// step 2 keeps the change as it is in the merge log
			if i == 2 && e.key == "e" {
				want = compression.None
			}
			require.Equal(t, want, e.rec.compression, "step %d, key %s", i, e.key)
			kv, err := e.rec.kv(e.key, nil)
			require.NoError(t, err)
			require.True(t, bytes.Equal(plain[e.key], kv.Value), "step %d, key %s", i, e.key)
		}
		// the output of step 2 is not used, as its change is not compressed
		if i == 2 {
			continue
		}
		if i == 3 || i == 5 {
			require.Equal(t, previous.Checksum, outputs[0].Checksum)
		}
		previous = outputs[0]
		path = previous.Path
	}
}

func TestCompact_Split(t *testing.T) {
	t.Parallel()

	// 24 bytes with the 16 which are added for a record
	entries := make([]entry, 100)
	for i := range entries {
		entries[i] = entry{key: fmt.Sprintf("%04d", i), rec: record{version: 1, value: []byte("1234")}}
	}
	blockPath := writeEntries(t, entries...).Path

	for blockSize, want := range map[int64][]uint64{
		24 * 100:     {100},
		24*100 - 1:   {100},
		24 * 99:      {99, 1},
		24 * 50:      {50, 50},
		24*50 - 1:    {50, 50},
		24*49 + 1:    {50, 49, 1},
		24 * 30:      {30, 30, 30, 10},
		1 << 40:      {100},
		24:           slices.Repeat([]uint64{1}, 100),
		1:            slices.Repeat([]uint64{1}, 100),
		24*100 + 500: {100},
	} {
		opts := compactOptions(t, writeMergeLog(t), blockPath)
		opts.BlockSize = blockSize
		outputs, err := Compact(t.Context(), opts)
		require.NoError(t, err)

		var counts []uint64
		for i, output := range outputs {
			counts = append(counts, output.Count)
			require.Len(t, output.KeyHashes, int(output.Count))
			if i > 0 {
				require.Less(t, outputs[i-1].High, output.Low)
			}
		}
		require.Equal(t, want, counts, "block size %d", blockSize)
		require.Equal(t, entries, readEntries(t, outputs))
	}
}

func TestCompact_InvalidBlockSize(t *testing.T) {
	t.Parallel()

	for _, blockSize := range []int64{0, -1} {
		opts := compactOptions(t, writeMergeLog(t, change{key: "a", rec: small(1)}))
		opts.BlockSize = blockSize
		_, err := Compact(t.Context(), opts)
		require.ErrorContains(t, err, "invalid block size")
	}
}

// TestCompact_BlocksOutOfOrder has block sizes with which the wrong order is in one block, and between two of them
func TestCompact_BlocksOutOfOrder(t *testing.T) {
	t.Parallel()

	block := func(keys ...string) string {
		var entries []entry
		for _, key := range keys {
			entries = append(entries, entry{key: key, rec: small(1)})
		}
		return writeEntries(t, entries...).Path
	}
	for name, blocks := range map[string][]string{
		"swapped":     {block("c", "d"), block("a", "b")},
		"same twice":  {block("a", "b"), block("a", "b")},
		"overlapping": {block("a", "b"), block("b", "c")},
	} {
		for _, blockSize := range []int64{1, 40, 80, 1 << 30} {
			t.Run(fmt.Sprintf("%s/%d", name, blockSize), func(t *testing.T) {
				opts := compactOptions(t, writeMergeLog(t), blocks...)
				opts.BlockSize = blockSize
				_, err := Compact(t.Context(), opts)
				require.ErrorContains(t, err, "is not after")
			})
		}
	}
}

func TestCompact_DuplicateChange(t *testing.T) {
	t.Parallel()

	for _, blockSize := range []int64{1, 1 << 30} {
		opts := compactOptions(t, writeMergeLog(t, change{key: "a", rec: small(1)}, change{key: "a", rec: small(2)}))
		opts.BlockSize = blockSize
		_, err := Compact(t.Context(), opts)
		require.ErrorContains(t, err, "is not after")
	}
}

func TestCompact_Errors(t *testing.T) {
	t.Parallel()

	blockPath := writeEntries(t, numberedEntries(5_000)...).Path
	valid := writeMergeLog(t, change{key: "z", rec: small(2)})
	content, err := os.ReadFile(blockPath)
	require.NoError(t, err)
	content[100] ^= 1
	broken := writeContent(t, content)
	notCompressed := record{version: 1, compression: compression.MinLZ, value: []byte("not compressed")}

	tests := []struct {
		name   string
		opts   CompactOptions
		change func(opts *CompactOptions)
		want   string
	}{
		{name: "no merge log", opts: compactOptions(t, filepath.Join(t.TempDir(), "missing"), blockPath), want: "merge log"},
		{name: "merge log is not SQLite", opts: compactOptions(t, blockPath, blockPath), want: "merge log"},
		{name: "invalid expiration", opts: compactOptions(t, writeMergeLog(t, change{key: "a", expiresAt: new("soon")})), want: "parsing expiration of key a"},
		{name: "invalid expiration later", opts: compactOptions(t, writeMergeLog(t, change{key: "a"}, change{key: "b", expiresAt: new("soon")}), blockPath), want: "parsing expiration of key b"},
		{name: "invalid version", opts: compactOptions(t, writeMergeLog(t, change{key: "a", version: "text"})), want: "scanning merge log"},
		{name: "invalid version after the blocks", opts: compactOptions(t, writeMergeLog(t, change{key: "y"}, change{key: "z", version: "text"}), blockPath), want: "adding the remaining changes"},
		{name: "missing block", opts: compactOptions(t, valid, filepath.Join(t.TempDir(), "missing")), want: "no such file"},
		{name: "broken block", opts: compactOptions(t, valid, broken), want: "checksum mismatch"},
		{name: "broken second block", opts: compactOptions(t, valid, writeEntries(t, entry{key: "a"}).Path, broken), want: "checksum mismatch"},
		{name: "directory is missing", opts: compactOptions(t, valid, blockPath), change: func(opts *CompactOptions) {
			dir := t.TempDir()
			opts.NewPath = func() string { return filepath.Join(dir, "missing", "block") }
		}, want: "creating"},
		{name: "value can not be decompressed", opts: compactOptions(t, writeMergeLog(t, change{key: "a", rec: notCompressed})), change: func(opts *CompactOptions) {
			opts.Compression = CompressionNone
		}, want: "converting value of key a: decompressing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.change != nil {
				tt.change(&tt.opts)
			}
			outputs, compactErr := Compact(t.Context(), tt.opts)
			require.ErrorContains(t, compactErr, tt.want)
			require.Nil(t, outputs)
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = Compact(ctx, compactOptions(t, valid, blockPath))
	require.ErrorIs(t, err, context.Canceled)
}

// TestCompact_DiskIsFull writes into a device which has no space
func TestCompact_DiskIsFull(t *testing.T) {
	t.Parallel()

	const device = "/dev/full"
	if _, err := os.Stat(device); err != nil {
		t.Skip("no device without space")
	}
	blockPath := writeEntries(t, numberedEntries(20_000)...).Path
	for _, blockSize := range []int64{100, 100_000, 1 << 30} {
		opts := compactOptions(t, writeMergeLog(t), blockPath)
		opts.BlockSize = blockSize
		opts.NewPath = func() string { return device }
		outputs, err := Compact(t.Context(), opts)
		require.ErrorIs(t, err, syscall.ENOSPC)
		require.Nil(t, outputs)
	}
}

// TestCompact_CanceledInTheMiddle must not return the blocks written so far as if they were all
func TestCompact_CanceledInTheMiddle(t *testing.T) {
	t.Parallel()

	changes := make([]change, 20_000)
	for i := range changes {
		changes[i] = change{key: fmt.Sprintf("%06d", i), rec: small(1)}
	}
	mergeLog := writeMergeLog(t, changes...)
	blockPath := writeEntries(t, numberedEntries(20_000)...).Path

	for _, blocks := range [][]string{nil, {blockPath}} {
		ctx, cancel := context.WithCancel(t.Context())
		opts := compactOptions(t, mergeLog, blocks...)
		newPath := opts.NewPath
		opts.NewPath = func() string {
			cancel()
			return newPath()
		}
		outputs, err := Compact(ctx, opts)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, outputs)
	}
}

// TestCompact_LeavesInputsAlone compares the files before and after
func TestCompact_LeavesInputsAlone(t *testing.T) {
	t.Parallel()

	blockPath := writeEntries(t, numberedEntries(100)...).Path
	mergeLog := writeMergeLog(t, change{key: "a", rec: small(2)}, change{key: "key00000005", deleted: true})
	read := func() [2][]byte {
		blockContent, err := os.ReadFile(blockPath)
		require.NoError(t, err)
		logContent, err := os.ReadFile(mergeLog)
		require.NoError(t, err)
		return [2][]byte{blockContent, logContent}
	}
	before := read()
	var checksums []string
	for range 2 {
		outputs, err := Compact(t.Context(), compactOptions(t, mergeLog, blockPath))
		require.NoError(t, err)
		checksums = append(checksums, outputs[0].Checksum)
	}
	require.Equal(t, before, read())
	require.Equal(t, checksums[0], checksums[1])
}

// TestCompact_Random applies many rounds of changes, and compares with a map after each of them
func TestCompact_Random(t *testing.T) {
	t.Parallel()

	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()

			random := rand.New(rand.NewPCG(seed, 8))
			model := make(map[string]record)
			plain := make(map[string][]byte)
			var blocks []string
			compressed := random.IntN(2) == 0

			for round := range 12 {
				expiredBefore := int64(round * 100)
				var changes []change
				for _, e := range randomEntries(random, 200) {
					c := change{key: e.key, deleted: round > 0 && random.IntN(3) == 0}
					if !c.deleted {
						c.rec = e.rec
						c.rec.version = uint64(round + 1)
						if c.rec.hasExpiration {
							c.rec.expiresAt = expiredBefore + random.Int64N(400) - 100
						}
						plain[e.key] = c.rec.value
						if compressionType := compression.CalculateType(c.rec.value); compressed && compressionType != compression.None {
							value, err := compression.Compress(c.rec.value, compressionType)
							require.NoError(t, err)
							c.rec.compression = compressionType
							c.rec.value = value.B
						}
					}
					changes = append(changes, c)
				}
				for _, c := range changes {
					delete(model, c.key)
					if !c.deleted {
						model[c.key] = c.rec
					}
				}
				maps.DeleteFunc(model, func(_ string, rec record) bool { return rec.hasExpiration && rec.expiresAt < expiredBefore })

				opts := compactOptions(t, writeMergeLog(t, changes...), blocks...)
				opts.ExpiredBefore = time.Unix(expiredBefore, 0)
				opts.BlockSize = 1 + random.Int64N(200_000)
				opts.Compression = allCompressions[random.IntN(len(allCompressions))]
				opts.NewDictionary = random.IntN(3) == 0
				outputs, err := Compact(t.Context(), opts)
				require.NoError(t, err)

				entries := readEntries(t, outputs)
				require.Len(t, entries, len(model))
				blocks = nil
				previous := ""
				for i, e := range entries {
					want, ok := model[e.key]
					require.True(t, ok, "key %q", e.key)
					require.True(t, i == 0 || previous < e.key)
					previous = e.key
					require.Equal(t, want.keyVersioned(e.key), e.rec.keyVersioned(e.key))
					if opts.Compression != CompressionKeep {
						require.Equal(t, storedType(opts.Compression, plain[e.key], e.dictionary != nil), e.rec.compression)
					}
					kv, err := e.rec.kv(e.key, e.dictionary)
					require.NoError(t, err)
					require.True(t, bytes.Equal(plain[e.key], kv.Value), "key %q", e.key)
				}
				for _, output := range outputs {
					checkTree(t, output.Path)
					blocks = append(blocks, output.Path)
				}
			}
		})
	}
}
