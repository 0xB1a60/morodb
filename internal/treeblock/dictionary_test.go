package treeblock

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/compression"
)

// jsonEntries returns entries which have much in common, their values are of the sizes in turns
func jsonEntries(count int, sizes ...int) []entry {
	entries := make([]entry, count)
	for i := range entries {
		entries[i] = entry{
			key: fmt.Sprintf("key%06d", i),
			rec: record{version: uint64(i), value: jsonValue(sizes[i%len(sizes)], uint64(i))},
		}
	}
	return entries
}

// writeCompressed writes the entries as they are stored with the mode
func writeCompressed(t testing.TB, mode Compression, d *dictionary, entries ...entry) Output {
	t.Helper()

	w := newWriter(t)
	w.dictionary = d
	c := &converter{mode: mode, dictionary: d}
	for _, e := range entries {
		rec, err := c.convert(e.rec, nil)
		require.NoError(t, err)
		require.NoError(t, w.add(e.key, rec))
	}
	output, err := w.finish()
	require.NoError(t, err)
	return output
}

func requireValues(t testing.TB, filePath string, entries []entry) {
	t.Helper()

	r := openBlock(t, filePath, CacheSize)
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		keys = append(keys, e.key)
	}
	got, err := r.Get(t.Context(), keys)
	require.NoError(t, err)
	require.Len(t, got, len(entries))
	it := r.Scan(nil)
	for i, e := range entries {
		require.Equal(t, e.key, got[i].Key)
		require.True(t, bytes.Equal(e.rec.value, got[i].Value), "key %s", e.key)

		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		require.True(t, ok)
		kv, err := it.KV()
		require.NoError(t, err)
		require.Equal(t, got[i], kv)
	}
}

func blockDictionaryOf(t testing.TB, filePath string) *dictionary {
	t.Helper()

	d, err := blockDictionary(filePath)
	require.NoError(t, err)
	return d
}

func TestDictionary_Block(t *testing.T) {
	t.Parallel()

	entries := jsonEntries(3_000, 10, 100, 400, 1_000, 3_000, maxZstdDictionarySize+100)
	d := jsonDictionary(t, 0)
	sizes := make(map[Compression]int64)
	for _, mode := range allCompressions {
		output := writeCompressed(t, mode, d, entries...)
		requireValues(t, output.Path, entries)
		checkTree(t, output.Path)
		stat, err := os.Stat(output.Path)
		require.NoError(t, err)
		sizes[mode] = stat.Size()

		// stored only when a value needs it
		stored := blockDictionaryOf(t, output.Path)
		if mode != CompressionZstdDictionary {
			require.Nil(t, stored)
			continue
		}
		require.True(t, stored.same(d))
		require.Equal(t, d.raw, stored.raw)
	}
	require.Less(t, sizes[CompressionZstd], sizes[CompressionMinLZ])
	require.Less(t, sizes[CompressionZstdDictionary], sizes[CompressionZstd])
}

// TestDictionary_LoadedOnce has many first reads at the same time
func TestDictionary_LoadedOnce(t *testing.T) {
	t.Parallel()

	entries := jsonEntries(500, 700)
	r := openBlock(t, writeCompressed(t, CompressionZstdDictionary, jsonDictionary(t, 0), entries...).Path, CacheSize)
	_, err := r.Exist(t.Context(), []string{entries[0].key})
	require.NoError(t, err)
	require.Nil(t, r.dictionary.Load(), "keys do not need it")

	loaded := make([]*dictionary, 8)
	var wg sync.WaitGroup
	for worker := range loaded {
		wg.Go(func() {
			for i := range 200 {
				e := entries[(i*7+worker)%len(entries)]
				got, err := r.Get(t.Context(), []string{e.key})
				if err != nil || len(got) != 1 || !bytes.Equal(got[0].Value, e.rec.value) {
					t.Errorf("key %s: got %d values, err: %v", e.key, len(got), err)
					return
				}
				if i == 0 {
					loaded[worker] = r.dictionary.Load()
				}
			}
		})
	}
	wg.Wait()
	require.NotNil(t, loaded[0])
	for _, d := range loaded {
		require.Same(t, loaded[0], d)
	}

	// all of them wait for the first one
	r.dictionary.Store(nil)
	r.dictionaryLoading.Lock()
	for worker := range loaded {
		wg.Go(func() {
			d, err := r.loadDictionary()
			if err != nil {
				t.Error(err)
			}
			loaded[worker] = d
		})
	}
	time.Sleep(20 * time.Millisecond)
	r.dictionaryLoading.Unlock()
	wg.Wait()
	for _, d := range loaded {
		require.Same(t, loaded[0], d)
	}
}

// TestDictionary_IsPartOfTheCache checks that a block with a dictionary does not get more memory than one without
func TestDictionary_IsPartOfTheCache(t *testing.T) {
	t.Parallel()

	entries := jsonEntries(500, 700)
	with := openBlock(t, writeCompressed(t, CompressionZstdDictionary, jsonDictionary(t, 0), entries...).Path, CacheSize)
	without := openBlock(t, writeCompressed(t, CompressionZstd, nil, entries...).Path, CacheSize)
	require.LessOrEqual(t, (len(with.cache.slots)+1)*pageSize+dictionaryMemory, (len(without.cache.slots)+cacheWays+1)*pageSize)
	require.Less(t, len(with.cache.slots), len(without.cache.slots))
}

func TestDictionary_Broken(t *testing.T) {
	t.Parallel()

	entries := jsonEntries(300, 700)
	path := writeCompressed(t, CompressionZstdDictionary, jsonDictionary(t, 0), entries...).Path
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	footer := content[len(content)-footerSize:]
	offset, size := binary.LittleEndian.Uint64(footer[40:]), binary.LittleEndian.Uint64(footer[48:])

	// setFooter also fixes the hash
	setFooter := func(content []byte, position int, value uint64) {
		footer := content[len(content)-footerSize:]
		binary.LittleEndian.PutUint64(footer[position:], value)
		binary.LittleEndian.PutUint64(footer[footerHashOffset:], xxhash.Sum64(footer[:footerHashOffset]))
	}
	tests := []struct {
		name   string
		change func(content []byte)
		want   string
	}{
		{name: "changed", change: func(content []byte) { content[offset+size/2] ^= 1 }, want: "checksum mismatch of dictionary"},
		{name: "missing", change: func(content []byte) { setFooter(content, 48, 0) }, want: "block has no dictionary"},
		{name: "only a hash", change: func(content []byte) { setFooter(content, 48, 8) }, want: "invalid size"},
		{name: "too large", change: func(content []byte) { setFooter(content, 48, maxDictionarySize+9) }, want: "invalid size"},
		{name: "largest number", change: func(content []byte) { setFooter(content, 48, 1<<64-1) }, want: "invalid size"},
		{name: "outside", change: func(content []byte) { setFooter(content, 40, uint64(len(content))) }, want: "out of the file"},
		{name: "not a dictionary", change: func(content []byte) {
			clear(content[offset : offset+size-8])
			binary.LittleEndian.PutUint64(content[offset+size-8:], xxhash.Sum64(content[offset:offset+size-8]))
		}, want: "creating zstd decoder"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := bytes.Clone(content)
			tt.change(changed)
			r := openBlock(t, writeContent(t, changed), CacheSize)

			// the keys do not need it
			exist, err := r.Exist(t.Context(), []string{entries[5].key})
			require.NoError(t, err)
			require.Len(t, exist, 1)

			// it fails every time
			for range 2 {
				_, err = r.Get(t.Context(), []string{entries[5].key})
				require.ErrorContains(t, err, tt.want)
			}
			it := r.Scan(nil)
			ok, err := it.Next(t.Context())
			require.NoError(t, err)
			require.True(t, ok)
			_, err = it.KV()
			require.ErrorContains(t, err, tt.want)

			opts := compactOptions(t, writeMergeLog(t), r.file.Name())
			opts.Compression = CompressionMinLZ
			_, err = Compact(t.Context(), opts)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestDictionary_WriterNeedsOne(t *testing.T) {
	t.Parallel()

	w := newWriter(t)
	defer w.abort()
	require.ErrorContains(t, w.add("a", record{compression: typeZstdDictionary, value: []byte("a")}), "no dictionary")
}

func TestDictionary_Same(t *testing.T) {
	t.Parallel()

	first, again, other := jsonDictionary(t, 0), jsonDictionary(t, 0), jsonDictionary(t, 1)
	var none *dictionary
	require.True(t, first.same(first))
	require.True(t, first.same(again), "building one is deterministic")
	require.False(t, first.same(other))
	require.False(t, first.same(nil))
	require.False(t, none.same(first))
	require.False(t, none.same(nil))
}

func TestBuildDictionary_NothingInCommon(t *testing.T) {
	t.Parallel()

	build := func(values ...[]byte) *dictionary {
		size := 0
		for _, value := range values {
			size += len(value)
		}
		d, err := buildDictionary(values, size)
		require.NoError(t, err)
		return d
	}

	require.Nil(t, build())
	require.Nil(t, build(jsonValue(50_000, 1)), "too few values")
	require.Nil(t, build(bytes.Split(jsonValue(5_000, 1), []byte("}"))...), "too small")

	var same, repeated, different [][]byte
	random := rand.New(rand.NewPCG(1, 32))
	for i := range 200 {
		same = append(same, jsonValue(1_000, 1))
		repeated = append(repeated, bytes.Repeat([]byte{byte(i)}, 1_000))
		different = append(different, randomContent(random, 1_000))
	}
	// whatever comes out has to work
	for name, values := range map[string][][]byte{"same": same, "repeated": repeated, "different": different} {
		c := &converter{mode: CompressionZstdDictionary, dictionary: build(values...)}
		for _, value := range values {
			rec, err := c.convert(record{value: value}, nil)
			require.NoError(t, err, name)
			got, err := decompress(rec.value, rec.compression, c.dictionary)
			require.NoError(t, err, name)
			require.True(t, bytes.Equal(value, got), name)
		}
	}
}

func TestSpread(t *testing.T) {
	t.Parallel()

	for _, count := range []int{10, 100, 5_000} {
		// every tenth gets about as many as the others
		var tenths [10]int
		for n := range count {
			position := spread(n)
			require.GreaterOrEqual(t, position, 0.0)
			require.Less(t, position, 1.0)
			tenths[int(position*10)]++
		}
		for _, got := range tenths {
			require.InDelta(t, count/10, got, 2)
		}
	}
}

// TestSample checks that the samples are from all over the block, and only of values which can use the dictionary
func TestSample(t *testing.T) {
	t.Parallel()

	entries := jsonEntries(30_000, 10, 100, 600, maxZstdDictionarySize+1)[:20_000]
	byValue := make(map[string]int)
	for i, e := range entries {
		byValue[string(e.rec.value)] = i
	}
	for _, mode := range allCompressions[1:] {
		r := openBlock(t, writeCompressed(t, mode, jsonDictionary(t, 0), entries[:4_000]...).Path, 0)
		require.Positive(t, r.levels)

		s := &samples{limit: 1 << 30}
		require.NoError(t, r.sample(t.Context(), 1_000, s))
		require.InDelta(t, 500, len(s.values), 100)
		size := 0
		var quarters [4]int
		for _, value := range s.values {
			i, ok := byValue[string(value)]
			require.True(t, ok)
			require.Contains(t, []int{100, 600}, len(value))
			quarters[i/1_000]++
			size += len(value)
		}
		require.Equal(t, size, s.size)
		for _, count := range quarters {
			require.Greater(t, count, 50)
		}

		// a small block has every value only once
		few := openBlock(t, writeCompressed(t, mode, jsonDictionary(t, 0), entries[:40]...).Path, 0)
		s = &samples{limit: 1 << 30}
		require.NoError(t, few.sample(t.Context(), 1_000, s))
		require.Len(t, s.values, 20)

		// stops at the limit
		s = &samples{limit: 5_000}
		require.NoError(t, r.sample(t.Context(), 1_000, s))
		require.GreaterOrEqual(t, s.size, 5_000)
		require.LessOrEqual(t, s.size, 5_600)
	}
}

func TestSampleChanges(t *testing.T) {
	t.Parallel()

	var changes []change
	wanted := make(map[string]bool)
	for i, e := range jsonEntries(2_000, 100, 600, 1_100, 30_000) {
		c := change{key: e.key, rec: e.rec}
		switch i % 10 {
		case 4:
			c.deleted = true
		case 5:
			c.keyspace = "other"
		default:
			if len(e.rec.value) < 30_000 {
				wanted[string(e.rec.value)] = true
			}
		}
		if len(e.rec.value) == 1_100 {
			compressed, err := compression.Compress(e.rec.value, compression.MinLZ)
			require.NoError(t, err)
			c.rec.value, c.rec.compression = compressed.B, compression.MinLZ
		}
		changes = append(changes, c)
	}
	opts := compactOptions(t, writeMergeLog(t, changes...))
	for _, count := range []int{0, 1, 100, 1_999, 2_000, 10_000} {
		s := &samples{limit: 1 << 30}
		require.NoError(t, sampleChanges(t.Context(), opts, count, s))
		for _, value := range s.values {
			require.True(t, wanted[string(value)])
		}
		require.LessOrEqual(t, len(s.values), count)
		if count >= 2_000 {
			require.Len(t, s.values, len(wanted), "all of them")
		}
	}

	s := &samples{limit: 1_000}
	require.NoError(t, sampleChanges(t.Context(), opts, 1_000, s))
	require.Less(t, s.size, 3_000)

	for name, tt := range map[string]struct {
		rec  record
		want string
	}{
		"unknown type": {rec: record{compression: typeZstd, value: jsonValue(100, 1)}, want: "unknown compression type"},
		"broken value": {rec: record{compression: compression.MinLZ, value: []byte("not compressed")}, want: "sample"},
	} {
		opts = compactOptions(t, writeMergeLog(t, change{key: "a", rec: tt.rec}))
		opts.Compression = CompressionZstdDictionary
		_, err := Compact(t.Context(), opts)
		require.ErrorContains(t, err, tt.want, name)
	}
}

// TestCompact_Dictionary goes through the life of a dictionary: built, kept, replaced and removed
func TestCompact_Dictionary(t *testing.T) {
	t.Parallel()

	entries := jsonEntries(4_000, 40, 200, 700, 2_000, 20_000)
	var changes []change
	for i, e := range entries {
		if i%2 == 0 {
			changes = append(changes, change{key: e.key, rec: e.rec})
		}
	}
	compact := func(mode Compression, newDictionary bool, mergeLog string, blocks ...string) []string {
		opts := compactOptions(t, mergeLog, blocks...)
		opts.Compression = mode
		opts.NewDictionary = newDictionary
		opts.BlockSize = 500_000
		outputs, err := Compact(t.Context(), opts)
		require.NoError(t, err)
		paths := make([]string, 0, len(outputs))
		for _, output := range outputs {
			checkTree(t, output.Path)
			paths = append(paths, output.Path)
		}
		return paths
	}
	check := func(paths []string, entries []entry) {
		t.Helper()
		position := 0
		for _, path := range paths {
			r := openBlock(t, path, 0)
			it := r.Scan(nil)
			for {
				ok, err := it.Next(t.Context())
				require.NoError(t, err)
				if !ok {
					break
				}
				kv, err := it.KV()
				require.NoError(t, err)
				require.Equal(t, entries[position].key, kv.Key)
				require.True(t, bytes.Equal(entries[position].rec.value, kv.Value))
				position++
			}
		}
		require.Equal(t, len(entries), position)
	}
	var half []entry
	for i, e := range entries {
		if i%2 == 0 {
			half = append(half, e)
		}
	}
	empty := writeMergeLog(t)

	// built from the changes, there are no blocks yet. Every block has the same one
	blocks := compact(CompressionZstdDictionary, false, writeMergeLog(t, changes...))
	require.Greater(t, len(blocks), 2)
	check(blocks, half)
	first := blockDictionaryOf(t, blocks[0])
	require.NotNil(t, first)
	for _, path := range blocks {
		require.True(t, first.same(blockDictionaryOf(t, path)))
	}

	// the other half is new, and has other field names. The dictionary stays, with both modes
	changes = nil
	for i, e := range entries {
		if i%2 == 1 {
			value := bytes.ReplaceAll(e.rec.value, []byte("identifier"), []byte("new-identifier"))
			entries[i].rec.value = bytes.ReplaceAll(value, []byte("customer"), []byte("new-customer"))
			changes = append(changes, change{key: e.key, rec: entries[i].rec})
		}
	}
	mergeLog := writeMergeLog(t, changes...)
	kept := compact(CompressionKeep, false, mergeLog, blocks...)
	check(kept, entries)
	merged := compact(CompressionZstdDictionary, false, mergeLog, blocks...)
	check(merged, entries)
	for _, path := range append(kept, merged...) {
		require.True(t, first.same(blockDictionaryOf(t, path)))
	}
	// without changes, the files are the same
	again := compact(CompressionZstdDictionary, false, empty, merged...)
	require.Equal(t, totalSize(t, merged), totalSize(t, again))

	// a new one knows the new values too
	replaced := compact(CompressionZstdDictionary, true, empty, merged...)
	check(replaced, entries)
	second := blockDictionaryOf(t, replaced[0])
	require.False(t, first.same(second))
	require.Less(t, totalSize(t, replaced), totalSize(t, merged))

	// blocks with different dictionaries: the values of the second one are compressed again
	for _, mode := range allCompressions {
		firstEntries, secondEntries := jsonEntries(1_000, 700), jsonEntries(1_000, 700)
		for i := range secondEntries {
			secondEntries[i].key = "z" + secondEntries[i].key
		}
		mixed := compact(mode, false, empty,
			writeCompressed(t, CompressionZstdDictionary, first, firstEntries...).Path,
			writeCompressed(t, CompressionZstdDictionary, second, secondEntries...).Path)
		check(mixed, append(firstEntries, secondEntries...))
		for _, path := range mixed {
			d := blockDictionaryOf(t, path)
			if mode == CompressionKeep || mode == CompressionZstdDictionary {
				require.True(t, first.same(d))
			} else {
				require.Nil(t, d)
			}
		}
	}

	// and gone
	for _, mode := range allCompressions[1:5] {
		plain := compact(mode, false, empty, replaced...)
		check(plain, entries)
		for _, path := range plain {
			require.Nil(t, blockDictionaryOf(t, path))
		}
	}
}

func totalSize(t *testing.T, paths []string) int64 {
	t.Helper()

	total := int64(0)
	for _, path := range paths {
		stat, err := os.Stat(path)
		require.NoError(t, err)
		total += stat.Size()
	}
	return total
}

func TestCompact_DictionaryNotWorthIt(t *testing.T) {
	t.Parallel()

	for name, entries := range map[string][]entry{
		"nothing":      nil,
		"one":          jsonEntries(1, 5_000),
		"small values": jsonEntries(1_000, 20),
		"large values": jsonEntries(100, 100_000),
	} {
		var changes []change
		for _, e := range entries {
			changes = append(changes, change{key: e.key, rec: e.rec})
		}
		opts := compactOptions(t, writeMergeLog(t, changes...))
		opts.Compression = CompressionZstdDictionary
		outputs, err := Compact(t.Context(), opts)
		require.NoError(t, err, name)
		for _, output := range outputs {
			require.Nil(t, blockDictionaryOf(t, output.Path), name)
			requireValues(t, output.Path, entries)
		}
	}
}

func TestCompact_DictionaryCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	path := writeEntries(t, jsonEntries(100, 1_000)...).Path
	r := openBlock(t, path, 0)
	require.ErrorIs(t, r.sample(ctx, 10, &samples{limit: 1 << 20}), context.Canceled)

	opts := compactOptions(t, writeMergeLog(t, change{key: "a", rec: record{value: []byte(strings.Repeat("a", 100))}}), path)
	opts.ExpiredBefore = time.Unix(0, 0)
	_, err := newDictionaryFor(ctx, opts)
	require.ErrorIs(t, err, context.Canceled)
}

// TestSample_LargeValues checks that values which can not use a dictionary are not decompressed to find that out
func TestSample_LargeValues(t *testing.T) {
	t.Parallel()

	for _, mode := range allCompressions[1:] {
		r := openBlock(t, writeCompressed(t, mode, nil, entry{key: "a", rec: record{value: bytes.Repeat([]byte("a"), 4<<20)}}).Path, 0)
		s := &samples{limit: 1 << 20}
		result := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := r.sample(b.Context(), 1_000, s); err != nil {
					b.Fatal(err)
				}
			}
		})
		require.Empty(t, s.values)
		require.Less(t, result.AllocedBytesPerOp(), int64(1<<20))
	}
}

func TestDecodedSize(t *testing.T) {
	t.Parallel()

	d := jsonDictionary(t, 0)
	for _, mode := range allCompressions[1:] {
		c := &converter{mode: mode, dictionary: d}
		for _, size := range []int{0, 1, 100, 255, 256, 1_500, maxZstdDictionarySize, 70_000, 300_000} {
			rec, err := c.convert(record{value: jsonValue(size, 1)}, nil)
			require.NoError(t, err)
			got, err := decodedSize(rec.value, rec.compression)
			require.NoError(t, err)
			require.Equal(t, uint64(size), got)
		}
	}
	_, err := decodedSize(nil, typeZstdDictionary+1)
	require.ErrorContains(t, err, "unknown compression type")
}
