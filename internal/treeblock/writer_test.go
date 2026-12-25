package treeblock

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/compression"
)

type entry struct {
	key string
	rec record
	// dictionary the value is compressed with, when it was read from a block
	dictionary *dictionary
}

func newWriter(t testing.TB) *writer {
	t.Helper()

	w, err := create(filepath.Join(t.TempDir(), "test.block"), nil)
	require.NoError(t, err)
	return w
}

// writeEntries writes the entries, which must be in key order
func writeEntries(t testing.TB, entries ...entry) Output {
	t.Helper()

	w := newWriter(t)
	for _, e := range entries {
		require.NoError(t, w.add(e.key, e.rec))
	}
	output, err := w.finish()
	require.NoError(t, err)
	return output
}

func openBlock(t testing.TB, filePath string, size int64) *Reader {
	t.Helper()

	r, err := Open(filePath, size)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, r.Close())
	})
	return r
}

func TestWriter_Output(t *testing.T) {
	t.Parallel()

	output := writeEntries(t,
		entry{key: "a", rec: record{version: 1}},
		entry{key: "b", rec: record{version: 2, hasExpiration: true, expiresAt: 5, value: make([]byte, 1_000)}},
		entry{key: "c", rec: record{version: 3, hasExpiration: true}},
		entry{key: "d", rec: record{version: 4}},
	)
	content, err := os.ReadFile(output.Path)
	require.NoError(t, err)

	require.Equal(t, uint64(4), output.Count)
	require.Equal(t, uint64(2), output.ExpiringCount)
	require.Equal(t, "a", output.Low)
	require.Equal(t, "d", output.High)
	hash := xxhash.New()
	_, err = hash.Write(content)
	require.NoError(t, err)
	require.Equal(t, hex.EncodeToString(hash.Sum(nil)), output.Checksum)
	require.Equal(t, []uint64{
		xxhash.Sum64String("a"), xxhash.Sum64String("b"), xxhash.Sum64String("c"), xxhash.Sum64String("d"),
	}, output.KeyHashes)
}

func TestWriter_OneKey(t *testing.T) {
	t.Parallel()

	output := writeEntries(t, entry{key: "", rec: record{version: 1}})
	require.Empty(t, output.Low)
	require.Empty(t, output.High)
	require.Equal(t, uint64(1), output.Count)

	r := openBlock(t, output.Path, CacheSize)
	got, err := r.Get(t.Context(), []string{"", "a"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []string{""}, scanKeys(t, r, nil, 10))
	// the start is exclusive
	require.Empty(t, scanKeys(t, r, new(""), 10))
}

func TestWriter_RejectsOrder(t *testing.T) {
	t.Parallel()

	w := newWriter(t)
	require.NoError(t, w.add("b", record{version: 1}))
	for _, key := range []string{"b", "a", ""} {
		require.ErrorContains(t, w.add(key, record{version: 9}), "is not after")
	}
	require.NoError(t, w.add("b\x00", record{version: 2}))
	output, err := w.finish()
	require.NoError(t, err)
	require.Equal(t, uint64(2), output.Count)

	// the rejected ones left nothing
	r := openBlock(t, output.Path, 0)
	got, err := r.Exist(t.Context(), []string{"", "a", "b", "b\x00"})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, uint64(1), got[0].Version)
	require.Equal(t, uint64(2), got[1].Version)
}

// TestWriter_RejectsCompression has a type whose bits are the ones of the flags
func TestWriter_RejectsCompression(t *testing.T) {
	t.Parallel()

	w := newWriter(t)
	defer w.abort()
	for _, compressionType := range []compression.Type{typeZstdDictionary + 1, apartFlag, expiresFlag, 0xff} {
		require.ErrorContains(t, w.add("a", record{compression: compressionType}), "unknown compression")
	}
}

func TestWriter_RejectsEmpty(t *testing.T) {
	t.Parallel()

	w := newWriter(t)
	_, err := w.finish()
	require.ErrorContains(t, err, "has no keys")
	require.True(t, w.file.closed)
}

func TestWriter_RejectsTooLongKey(t *testing.T) {
	t.Parallel()

	w := newWriter(t)
	defer w.abort()
	require.NoError(t, w.add(strings.Repeat("a", 1<<16), record{}))
	require.ErrorContains(t, w.add("b", record{}), "page is too large")
}

func TestWriter_CreateFails(t *testing.T) {
	t.Parallel()

	_, err := create(filepath.Join(t.TempDir(), "missing", "test.block"), nil)
	require.ErrorIs(t, err, os.ErrNotExist)
}

// TestWriter_DiskFails closes the file under the writer, every later step has to notice it
func TestWriter_DiskFails(t *testing.T) {
	t.Parallel()

	large := make([]byte, 100_000)

	t.Run("value", func(t *testing.T) {
		t.Parallel()
		w := newWriter(t)
		require.NoError(t, w.file.file.Close())
		require.ErrorIs(t, w.add("a", record{value: large}), os.ErrClosed)
	})
	t.Run("leaves", func(t *testing.T) {
		t.Parallel()
		w := newWriter(t)
		require.NoError(t, w.file.file.Close())
		var err error
		for i := 0; err == nil && i < 100_000; i++ {
			err = w.add(fmt.Sprintf("%08d", i), record{value: large[:400]})
		}
		require.ErrorIs(t, err, os.ErrClosed)
		require.ErrorContains(t, err, "writing leaves")
	})
	t.Run("finish", func(t *testing.T) {
		t.Parallel()
		w := newWriter(t)
		require.NoError(t, w.add("a", record{}))
		require.NoError(t, w.file.file.Close())
		output, err := w.finish()
		require.ErrorIs(t, err, os.ErrClosed)
		require.Equal(t, Output{}, output)
	})
}

// limitedWriter has no space left after some bytes
type limitedWriter struct {
	left int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > w.left {
		written := w.left
		w.left = 0
		return written, syscall.ENOSPC
	}
	w.left -= len(p)
	return len(p), nil
}

// TestWriter_NoSpaceAnywhere runs out of space at every part of the file: values, leaves, inner pages, filter and footer
func TestWriter_NoSpaceAnywhere(t *testing.T) {
	t.Parallel()

	var entries []entry
	for i := range 400 {
		entries = append(entries, entry{key: strings.Repeat("k", i), rec: record{value: make([]byte, i*3)}})
	}
	stat, err := os.Stat(writeEntries(t, entries...).Path)
	require.NoError(t, err)
	size := int(stat.Size())

	write := func(limit int) error {
		w := newWriter(t)
		defer w.abort()
		w.file.buffer = bufio.NewWriterSize(&limitedWriter{left: limit}, 16)
		for _, e := range entries {
			if addErr := w.add(e.key, e.rec); addErr != nil {
				return addErr
			}
		}
		_, finishErr := w.finish()
		return finishErr
	}
	require.NoError(t, write(size))
	limits := []int{0, 1}
	for fromEnd := 1; fromEnd < size; fromEnd += 1 + fromEnd/20 {
		limits = append(limits, size-fromEnd)
	}
	for _, limit := range limits {
		require.ErrorIs(t, write(limit), syscall.ENOSPC, "limit %d of %d", limit, size)
	}
}

// TestWriter_ApartSizes has values around the size from which they are not in the leaf
func TestWriter_ApartSizes(t *testing.T) {
	t.Parallel()

	for _, size := range []int{0, 1, apartValueSize - 1, apartValueSize, apartValueSize + 1, pageSize, 1 << 20} {
		for _, compressionType := range []compression.Type{compression.None, compression.S2} {
			value := bytes.Repeat([]byte{7}, size)
			output := writeEntries(t, entry{key: "a", rec: record{compression: compressionType, value: value}})
			r := openBlock(t, output.Path, 0)
			rec, err := r.root.record(0)
			require.NoError(t, err)
			require.Equal(t, size >= apartValueSize, rec.apart)
			require.Equal(t, compressionType, rec.compression)

			it := r.Scan(nil)
			ok, err := it.Next(t.Context())
			require.NoError(t, err)
			require.True(t, ok)
			_, rec, err = it.record()
			require.NoError(t, err)
			require.True(t, bytes.Equal(value, rec.value))
			require.False(t, rec.apart)
		}
	}
}

func TestWriter_IsDeterministic(t *testing.T) {
	t.Parallel()

	var entries []entry
	for i := range 5_000 {
		entries = append(entries, entry{key: fmt.Sprintf("%06d", i), rec: record{version: uint64(i), value: make([]byte, i%700)}})
	}
	first, err := os.ReadFile(writeEntries(t, entries...).Path)
	require.NoError(t, err)
	second, err := os.ReadFile(writeEntries(t, entries...).Path)
	require.NoError(t, err)
	require.True(t, bytes.Equal(first, second))
}

// TestWriter_ReusesNothingOfTheCaller changes the value right after it was added, as a scan does
func TestWriter_ReusesNothingOfTheCaller(t *testing.T) {
	t.Parallel()

	w := newWriter(t)
	value := make([]byte, 600)
	for i := range 200 {
		part := value[:i*3]
		for j := range part {
			part[j] = byte(i)
		}
		require.NoError(t, w.add(fmt.Sprintf("%04d", i), record{value: part}))
	}
	clear(value)
	output, err := w.finish()
	require.NoError(t, err)

	r := openBlock(t, output.Path, 0)
	for i := range 200 {
		got, err := r.Get(t.Context(), []string{fmt.Sprintf("%04d", i)})
		require.NoError(t, err)
		require.True(t, bytes.Equal(bytes.Repeat([]byte{byte(i)}, i*3), got[0].Value))
	}
}

// treeStats are read from the file without the reader
type treeStats struct {
	levels int
	inner  int
	leaves int
	keys   int
	// pageBytes are the bytes of the pages, largest is the largest page
	pageBytes int
	largest   int
	// covered are the bytes of the file which belong to something
	covered []bool
}

func (s *treeStats) cover(t *testing.T, offset uint64, size uint64) {
	t.Helper()
	for i := offset; i < offset+size; i++ {
		if s.covered[i] {
			require.Fail(t, "belongs to two parts", "byte %d", i)
		}
		s.covered[i] = true
	}
}

// checkTree walks the whole tree, and checks everything the reader relies on: the order of the keys in and between the
// pages, that each key of an inner page is not after its child and after everything before it, that all leaves are on the
// same level, that the inner pages have two children at least, and that every byte of the file belongs to one part
func checkTree(t *testing.T, filePath string) treeStats {
	t.Helper()

	content, err := os.ReadFile(filePath)
	require.NoError(t, err)
	stats := treeStats{covered: make([]bool, len(content))}

	size := uint64(len(content) - footerSize)
	footer := content[size:]
	require.Equal(t, fileMagic, string(footer[72:]))
	require.Equal(t, xxhash.Sum64(footer[:64]), binary.LittleEndian.Uint64(footer[64:]))
	require.Equal(t, size, binary.LittleEndian.Uint64(footer[56:]))
	stats.cover(t, size, footerSize)
	stats.cover(t, binary.LittleEndian.Uint64(footer[24:]), binary.LittleEndian.Uint64(footer[32:]))
	stats.cover(t, binary.LittleEndian.Uint64(footer[40:]), binary.LittleEndian.Uint64(footer[48:]))
	stats.levels = int(binary.LittleEndian.Uint64(footer[16:]))

	last := ""
	var walk func(offset uint64, pageLen uint64, level int, key string, isLast bool)
	walk = func(offset uint64, pageLen uint64, level int, key string, isLast bool) {
		stats.cover(t, offset, pageLen)
		stats.pageBytes += int(pageLen)
		stats.largest = max(stats.largest, int(pageLen))
		p := mustParsePage(t, content[offset:offset+pageLen])

		if level == stats.levels {
			stats.leaves++
			for i := range p.count {
				suffix, _, err := p.entry(i)
				require.NoError(t, err)
				entryKey := p.key(suffix)
				if stats.keys > 0 {
					require.Less(t, last, entryKey)
				}
				if i == 0 {
					require.LessOrEqual(t, key, entryKey)
					if stats.keys > 0 {
						require.Less(t, last, key)
					}
				}
				last = entryKey
				stats.keys++

				rec, err := p.record(i)
				require.NoError(t, err)
				if rec.apart {
					stats.cover(t, rec.ref.offset, rec.ref.size)
					require.NoError(t, rec.ref.verify(content[rec.ref.offset:rec.ref.offset+rec.ref.size]))
				}
			}
			return
		}

		stats.inner++
		if !isLast {
			require.GreaterOrEqual(t, p.count, 2)
		}
		for i := range p.count {
			suffix, _, err := p.entry(i)
			require.NoError(t, err)
			childKey := p.key(suffix)
			if i == 0 {
				require.Equal(t, key, childKey)
			}
			childOffset, childSize, err := p.child(i)
			require.NoError(t, err)
			walk(childOffset, childSize, level+1, childKey, isLast && i == p.count-1)
		}
	}
	walk(binary.LittleEndian.Uint64(footer), binary.LittleEndian.Uint64(footer[8:]), 0, "", true)

	require.Equal(t, -1, slices.Index(stats.covered, false), "a byte belongs to nothing")
	return stats
}

func TestWriter_Tree(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		count int
		key   func(i int) string
		value func(i int) int
		// fill is how much of a page is used at least on average, 0 when long keys do not allow it
		fill float64
	}{
		{name: "numbers", count: 30_000, key: func(i int) string { return fmt.Sprintf("%08d", i) }, value: func(int) int { return 20 }, fill: 0.95},
		{name: "no values", count: 30_000, key: func(i int) string { return fmt.Sprintf("%08d", i) }, value: func(int) int { return 0 }, fill: 0.95},
		{name: "values in leaves", count: 5_000, key: func(i int) string { return fmt.Sprintf("%08d", i) }, value: func(int) int { return apartValueSize - 1 }, fill: 0.85},
		{name: "values apart", count: 5_000, key: func(i int) string { return fmt.Sprintf("%08d", i) }, value: func(int) int { return apartValueSize }, fill: 0.9},
		{name: "mixed values", count: 5_000, key: func(i int) string { return fmt.Sprintf("%08d", i) }, value: func(i int) int { return i * 7919 % 1_500 }, fill: 0.85},
		{name: "one", count: 1, key: func(int) string { return "k" }, value: func(int) int { return 5 }},
		{name: "one apart", count: 1, key: func(int) string { return "k" }, value: func(int) int { return 5_000 }},
		{name: "two long keys", count: 2, key: func(i int) string { return fmt.Sprintf("%d%s", i, strings.Repeat("k", 9_000)) }, value: func(int) int { return 5 }},
		{name: "long keys", count: 200, key: func(i int) string { return strings.Repeat("k", 9_000) + fmt.Sprintf("%04d", i) }, value: func(i int) int { return i * 10 }},
		{name: "keys grow", count: 2_000, key: func(i int) string { return strings.Repeat("a", i) }, value: func(int) int { return 3 }},
		{name: "more than a run", count: 60_000, key: func(i int) string { return fmt.Sprintf("%08d", i) }, value: func(int) int { return 60 }, fill: 0.95},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			entries := make([]entry, tt.count)
			for i := range entries {
				entries[i] = entry{key: tt.key(i), rec: record{version: uint64(i), value: make([]byte, tt.value(i))}}
			}
			stats := checkTree(t, writeEntries(t, entries...).Path)
			require.Equal(t, tt.count, stats.keys)
			if tt.fill == 0 {
				return
			}
			require.LessOrEqual(t, stats.largest, pageSize)
			require.Greater(t, float64(stats.pageBytes)/float64((stats.leaves+stats.inner)*pageSize), tt.fill)
		})
	}
}

func TestWriter_RandomTrees(t *testing.T) {
	t.Parallel()

	for seed := range uint64(40) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			entries := randomEntries(rand.New(rand.NewPCG(seed, 7)), 1_500)
			stats := checkTree(t, writeEntries(t, entries...).Path)
			require.Equal(t, len(entries), stats.keys)
		})
	}
}

// TestWriter_LeavesAreTogether checks that the keys can be read without reading the values between them
func TestWriter_LeavesAreTogether(t *testing.T) {
	t.Parallel()

	var entries []entry
	for i := range 40_000 {
		entries = append(entries, entry{key: fmt.Sprintf("%08d%s", i, strings.Repeat("k", 60)), rec: record{value: make([]byte, 520)}})
	}
	r := openBlock(t, writeEntries(t, entries...).Path, 0)
	it := r.Scan(nil)

	runs := 0
	end := uint64(0)
	for {
		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		if !ok {
			break
		}
		if it.position != 0 {
			continue
		}
		last := it.inner[len(it.inner)-1]
		offset, size, err := last.page.child(last.position)
		require.NoError(t, err)
		if offset != end {
			runs++
		}
		end = offset + size
	}
	// about 1.4 MB of leaves next to 20 MB of values
	require.LessOrEqual(t, runs, 4)
}
