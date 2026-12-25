package treeblock

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/compression"
)

// writeContent writes a changed block
func writeContent(t testing.TB, content []byte) string {
	t.Helper()

	filePath := filepath.Join(t.TempDir(), "changed.block")
	require.NoError(t, os.WriteFile(filePath, content, 0o600))
	return filePath
}

func TestOpen_Rejects(t *testing.T) {
	t.Parallel()

	content, err := os.ReadFile(writeEntries(t, numberedEntries(1_000)...).Path)
	require.NoError(t, err)

	// change sets a number of the footer and fixes its hash
	change := func(offset int, value uint64) []byte {
		changed := slices.Clone(content)
		footer := changed[len(changed)-footerSize:]
		binary.LittleEndian.PutUint64(footer[offset:], value)
		binary.LittleEndian.PutUint64(footer[64:], xxhash.Sum64(footer[:64]))
		return changed
	}
	flip := func(fromEnd int) []byte {
		changed := slices.Clone(content)
		changed[len(changed)-fromEnd] ^= 1
		return changed
	}

	tests := []struct {
		name    string
		content []byte
		want    string
	}{
		{name: "empty", content: nil, want: "too small"},
		{name: "shorter than the footer", content: content[len(content)-footerSize+1:], want: "too small"},
		{name: "only the footer", content: content[len(content)-footerSize:], want: "instead of"},
		{name: "cut at the end", content: content[:len(content)-1], want: "not a block"},
		{name: "cut at the start", content: content[1:], want: "instead of"},
		{name: "longer at the start", content: append([]byte{0}, content...), want: "instead of"},
		{name: "longer at the end", content: append(slices.Clone(content), 0), want: "not a block"},
		{name: "SQLite", content: append([]byte("SQLite format 3\x00"), make([]byte, 4_096)...), want: "not a block"},
		{name: "zeros", content: make([]byte, 100_000), want: "not a block"},
		{name: "wrong magic", content: flip(1), want: "not a block"},
		{name: "wrong hash", content: flip(9), want: "checksum mismatch of footer"},
		{name: "wrong footer", content: flip(footerSize), want: "checksum mismatch of footer"},
		{name: "root out of the file", content: change(0, uint64(len(content))), want: "out of the file"},
		{name: "root far out of the file", content: change(0, math.MaxUint64), want: "out of the file"},
		{name: "root is too large", content: change(8, math.MaxUint64), want: "out of the file"},
		{name: "root is not a page", content: change(0, 0), want: "parsing root"},
		{name: "root is empty", content: change(8, 0), want: "too small"},
		{name: "too many levels", content: change(16, maxLevels+1), want: "invalid number of levels"},
		{name: "far too many levels", content: change(16, math.MaxUint64), want: "invalid number of levels"},
		{name: "wrong size", content: change(56, 5), want: "instead of"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, openErr := Open(writeContent(t, tt.content), CacheSize)
			require.ErrorContains(t, openErr, tt.want)
			require.Nil(t, r)
		})
	}

	_, err = Open(filepath.Join(t.TempDir(), "missing.block"), CacheSize)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = Open(t.TempDir(), CacheSize)
	require.Error(t, err)
}

// TestOpen_AnyFilterSize has filters which can not be read, the keys that are there do not need one
func TestOpen_AnyFilterSize(t *testing.T) {
	t.Parallel()

	content, err := os.ReadFile(writeEntries(t, numberedEntries(1_000)...).Path)
	require.NoError(t, err)
	for _, size := range []uint64{math.MaxUint64, math.MaxInt64, math.MaxInt64 + 1, math.MaxUint64 - filterReserve, 1 << 40} {
		changed := slices.Clone(content)
		footer := changed[len(changed)-footerSize:]
		binary.LittleEndian.PutUint64(footer[32:], size)
		binary.LittleEndian.PutUint64(footer[64:], xxhash.Sum64(footer[:64]))

		r := openBlock(t, writeContent(t, changed), CacheSize)
		require.False(t, r.useFilter, "size %d", size)
		got, err := r.Exist(t.Context(), []string{"absent", "key00000005"})
		require.NoError(t, err)
		require.Len(t, got, 1)
	}
}

func TestReader_Get(t *testing.T) {
	t.Parallel()

	plain := bytes.Repeat([]byte("value "), 1_000)
	entries := []entry{
		{key: "a", rec: record{version: 1, value: []byte("small")}},
		{key: "b", rec: record{version: 2, value: plain}},
	}
	want := []block.KV{
		{Key: "a", Version: 1, Value: []byte("small")},
		{Key: "b", Version: 2, Value: plain},
	}
	for i, compressionType := range []compression.Type{compression.MinLZ, compression.S2} {
		compressed, err := compression.Compress(plain, compressionType)
		require.NoError(t, err)
		key := fmt.Sprintf("c%d", i)
		entries = append(entries, entry{key: key, rec: record{version: 3, compression: compressionType, hasExpiration: true, expiresAt: 77, value: compressed.B}})
		want = append(want, block.KV{Key: key, Version: 3, Value: plain, ExpiresAt: new("77")})
	}
	filePath := writeEntries(t, entries...).Path

	for _, size := range []int64{0, cacheWays * pageSize, CacheSize} {
		r := openBlock(t, filePath, size)
		tests := []struct {
			name string
			keys []string
			want []block.KV
		}{
			{name: "nil", keys: nil, want: []block.KV{}},
			{name: "absent", keys: []string{"", "aa", "z"}, want: []block.KV{}},
			{name: "one", keys: []string{"b"}, want: want[1:2]},
			{name: "all", keys: []string{"a", "b", "c0", "c1"}, want: want},
			{name: "not in order", keys: []string{"c1", "a", "c0", "b"}, want: want},
			{name: "twice", keys: []string{"b", "a", "b", "a"}, want: want[:2]},
			{name: "with absent ones", keys: []string{"", "a", "a\x00", "b", "bb", "z"}, want: want[:2]},
			{name: "absent twice", keys: []string{"q", "q", "q"}, want: []block.KV{}},
		}
		for _, tt := range tests {
			// twice, as the second time the pages and the filter are in memory
			for range 2 {
				keys := slices.Clone(tt.keys)
				got, err := r.Get(t.Context(), keys)
				require.NoError(t, err)
				require.Equal(t, tt.want, got, tt.name)
				require.Equal(t, tt.keys, keys, "the keys of the caller were changed")

				exist, err := r.Exist(t.Context(), keys)
				require.NoError(t, err)
				require.Len(t, exist, len(tt.want))
				for i, kv := range tt.want {
					require.Equal(t, block.KeyVersioned{Key: kv.Key, Version: kv.Version, ExpiresAt: kv.ExpiresAt}, exist[i])
				}
			}
		}
	}
}

// TestReader_CompressedApart has values which are not in the leaf even when they are compressed. Smaller ones are read
// after larger ones, as the memory for the compressed value is reused
func TestReader_CompressedApart(t *testing.T) {
	t.Parallel()

	random := rand.New(rand.NewPCG(1, 11))
	var entries []entry
	plain := make(map[string][]byte)
	for i, size := range []int{2_000_000, 1_024, 70_000, 5_000, 1_100} {
		for _, compressionType := range []compression.Type{compression.MinLZ, compression.S2} {
			key := fmt.Sprintf("%d%s", i, compressionType)
			plain[key] = randomContent(random, size)
			compressed, err := compression.Compress(plain[key], compressionType)
			require.NoError(t, err)
			require.Greater(t, len(compressed.B), apartValueSize)
			entries = append(entries, entry{key: key, rec: record{compression: compressionType, value: compressed.B}})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.key, b.key) })
	r := openBlock(t, writeEntries(t, entries...).Path, CacheSize)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				got, err := r.Get(t.Context(), slices.Collect(maps.Keys(plain)))
				if err != nil || len(got) != len(plain) {
					t.Errorf("got %d keys, err: %v", len(got), err)
					return
				}
				for _, kv := range got {
					if !bytes.Equal(plain[kv.Key], kv.Value) {
						t.Errorf("wrong value of %s", kv.Key)
					}
				}
			}
		})
	}
	wg.Wait()
}

// TestReader_InvalidTree has pages with a right hash which lead nowhere
func TestReader_InvalidTree(t *testing.T) {
	t.Parallel()

	file, err := os.Open(writeEntries(t, numberedEntries(10)...).Path)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, file.Close())
	}()
	root := func(body []byte, change func(raw []byte)) page {
		var b pageBuilder
		b.add("", body)
		b.add("m", body)
		raw, buildErr := b.appendPage(nil, 0)
		require.NoError(t, buildErr)
		change(raw)
		return mustParsePage(t, rehash(raw))
	}
	same := func([]byte) {}

	tests := []struct {
		name string
		root page
		want string
	}{
		{name: "no child", root: root(nil, same), want: "parsing child"},
		{name: "child out of the file", root: root(appendChild(nil, child{offset: 1 << 40, size: 10}, 0), same), want: "out of the file"},
		{name: "child is too large", root: root(appendChild(nil, child{size: math.MaxUint64}, 0), same), want: "out of the file"},
		{name: "child is empty", root: root(appendChild(nil, child{}, 0), same), want: "too small"},
		{name: "child is not a page", root: root(appendChild(nil, child{size: 100}, 0), same), want: "checksum mismatch"},
		{name: "invalid entry", root: root([]byte{1, 1}, func(raw []byte) { raw[len(raw)-trailerSize-1] = 0xff }), want: "invalid entry"},
	}
	for _, tt := range tests {
		for levels := 1; levels <= 3; levels++ {
			t.Run(fmt.Sprintf("%s/%d", tt.name, levels), func(t *testing.T) {
				r := &Reader{file: file, size: 200, root: tt.root, levels: levels, cache: newCache(CacheSize)}
				_, getErr := r.Get(t.Context(), []string{"z"})
				require.ErrorContains(t, getErr, tt.want)
				_, existErr := r.Exist(t.Context(), []string{"z"})
				require.ErrorContains(t, existErr, tt.want)

				ok, nextErr := r.Scan(new("z")).Next(t.Context())
				require.False(t, ok)
				require.ErrorContains(t, nextErr, tt.want)
				ok, nextErr = r.Scan(nil).Next(t.Context())
				require.False(t, ok)
				require.Error(t, nextErr)
			})
		}
	}
}

// TestReader_ValuesAreCopies changes everything that was returned, and reads it again
func TestReader_ValuesAreCopies(t *testing.T) {
	t.Parallel()

	compressed, err := compression.Compress(bytes.Repeat([]byte("abc"), 2_000), compression.MinLZ)
	require.NoError(t, err)
	r := openBlock(t, writeEntries(t,
		entry{key: "apart", rec: record{value: bytes.Repeat([]byte("x"), 600)}},
		entry{key: "compressed", rec: record{compression: compression.MinLZ, value: compressed.B}},
		entry{key: "leaf", rec: record{value: []byte("small")}},
	).Path, CacheSize)

	keys := []string{"apart", "compressed", "leaf"}
	first, err := r.Get(t.Context(), keys)
	require.NoError(t, err)
	want := make([][]byte, len(first))
	for i, kv := range first {
		want[i] = slices.Clone(kv.Value)
		clear(kv.Value)
	}
	second, err := r.Get(t.Context(), keys)
	require.NoError(t, err)
	for i, kv := range second {
		require.True(t, bytes.Equal(want[i], kv.Value), kv.Key)
	}

	// and reading others does not change what was returned before
	for range 100 {
		_, err = r.Get(t.Context(), keys)
		require.NoError(t, err)
	}
	for i, kv := range second {
		require.True(t, bytes.Equal(want[i], kv.Value), kv.Key)
	}
}

func TestReader_Context(t *testing.T) {
	t.Parallel()

	r := openBlock(t, writeEntries(t, numberedEntries(10)...).Path, CacheSize)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := r.Get(ctx, []string{"key00000001"})
	require.ErrorIs(t, err, context.Canceled)
	_, err = r.Exist(ctx, []string{"key00000001"})
	require.ErrorIs(t, err, context.Canceled)
}

func TestReader_Closed(t *testing.T) {
	t.Parallel()

	r, err := Open(writeEntries(t, numberedEntries(5_000)...).Path, CacheSize)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	require.ErrorIs(t, r.Close(), os.ErrClosed)
	_, err = r.Get(t.Context(), []string{"key00000001"})
	require.ErrorIs(t, err, os.ErrClosed)
	_, err = r.Exist(t.Context(), []string{"key00000001"})
	require.ErrorIs(t, err, os.ErrClosed)
	_, err = r.Scan(nil).Next(t.Context())
	require.ErrorIs(t, err, os.ErrClosed)
}

// TestReader_FailedPageIsNotKept breaks a leaf, and repairs it while the block is open
func TestReader_FailedPageIsNotKept(t *testing.T) {
	t.Parallel()

	filePath := writeEntries(t, numberedEntries(5_000)...).Path
	r := openBlock(t, filePath, CacheSize)
	require.Equal(t, 1, r.levels)
	offset, _, err := r.root.child(0)
	require.NoError(t, err)

	file, err := os.OpenFile(filePath, os.O_RDWR, 0)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, file.Close())
	}()
	original := make([]byte, 1)
	_, err = file.ReadAt(original, int64(offset))
	require.NoError(t, err)
	_, err = file.WriteAt([]byte{original[0] ^ 1}, int64(offset))
	require.NoError(t, err)

	for range 3 {
		_, err = r.Get(t.Context(), []string{"key00000000"})
		require.ErrorContains(t, err, "checksum mismatch of page")
	}
	// the other leaves are fine
	got, err := r.Get(t.Context(), []string{"key00004999"})
	require.NoError(t, err)
	require.Len(t, got, 1)

	_, err = file.WriteAt(original, int64(offset))
	require.NoError(t, err)
	got, err = r.Get(t.Context(), []string{"key00000000"})
	require.NoError(t, err)
	require.Len(t, got, 1)

	// now it is in the cache, so the file is not read
	_, err = file.WriteAt([]byte{original[0] ^ 1}, int64(offset))
	require.NoError(t, err)
	got, err = r.Get(t.Context(), []string{"key00000001"})
	require.NoError(t, err)
	require.Len(t, got, 1)
}

// TestReader_BrokenValue breaks only a value, everything about the keys can still be read
func TestReader_BrokenValue(t *testing.T) {
	t.Parallel()

	for _, compressionType := range []compression.Type{compression.None, compression.S2} {
		filePath := writeEntries(t,
			entry{key: "a", rec: record{compression: compressionType, value: make([]byte, 1_000)}},
			entry{key: "b", rec: record{version: 2}},
		).Path
		content, err := os.ReadFile(filePath)
		require.NoError(t, err)
		content[500] ^= 1

		r := openBlock(t, writeContent(t, content), CacheSize)
		_, err = r.Get(t.Context(), []string{"a", "b"})
		require.ErrorContains(t, err, "loading value of key a")
		require.ErrorContains(t, err, "checksum mismatch of value")
		got, err := r.Get(t.Context(), []string{"b"})
		require.NoError(t, err)
		require.Len(t, got, 1)
		exist, err := r.Exist(t.Context(), []string{"a", "b"})
		require.NoError(t, err)
		require.Len(t, exist, 2)

		require.Equal(t, []string{"a", "b"}, scanKeys(t, r, nil, 10))
		it := r.Scan(nil)
		_, err = it.Next(t.Context())
		require.NoError(t, err)
		_, err = it.KV()
		require.ErrorContains(t, err, "loading value of key a")
	}
}

// TestReader_SeparatorsLeadToTheRightLeaf asks for the keys around every separator of the tree
func TestReader_SeparatorsLeadToTheRightLeaf(t *testing.T) {
	t.Parallel()

	entries := numberedEntries(20_000)
	keys := make([]string, len(entries))
	for i, e := range entries {
		keys[i] = e.key
	}
	r := openBlock(t, writeEntries(t, entries...).Path, 0)
	require.Equal(t, 1, r.levels)
	for i := range r.root.count {
		suffix, _, err := r.root.entry(i)
		require.NoError(t, err)
		separator := r.root.key(suffix)

		after, found := slices.BinarySearch(keys, separator)
		if found {
			after++
		}
		for _, key := range keys[max(0, after-2):min(len(keys), after+2)] {
			got, err := r.Exist(t.Context(), []string{key})
			require.NoError(t, err)
			require.Len(t, got, 1, "key %q at separator %q", key, separator)
		}
		require.Equal(t, keys[after:min(len(keys), after+3)], scanKeys(t, r, &separator, 3))
	}
}

func TestReader_ConcurrentMix(t *testing.T) {
	t.Parallel()

	entries := numberedEntries(30_000)
	for i := range entries {
		entries[i].rec.value = bytes.Repeat([]byte{byte(i)}, i*31%900)
	}
	filePath := writeEntries(t, entries...).Path

	for _, size := range []int64{0, cacheWays * pageSize, CacheSize} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()

			r := openBlock(t, filePath, size)
			var wg sync.WaitGroup
			for worker := range 8 {
				wg.Go(func() {
					for round := range 200 {
						i := (worker*7919 + round*104_729) % (len(entries) - 60)
						switch round % 4 {
						case 0:
							got, err := r.Get(t.Context(), []string{entries[i].key, entries[i+50].key})
							if err != nil || len(got) != 2 || !bytes.Equal(got[0].Value, entries[i].rec.value) {
								t.Errorf("get: %d keys, err: %v", len(got), err)
							}
						case 1:
							got, err := r.Exist(t.Context(), []string{entries[i].key + "-absent", entries[i].key})
							if err != nil || len(got) != 1 {
								t.Errorf("exist: %d keys, err: %v", len(got), err)
							}
						default:
							it := r.Scan(&entries[i].key)
							for j := i + 1; j < i+50; j++ {
								ok, err := it.Next(t.Context())
								if err != nil || !ok {
									t.Errorf("next: %t, err: %v", ok, err)
									return
								}
								kv, err := it.KV()
								if err != nil || kv.Key != entries[j].key || !bytes.Equal(kv.Value, entries[j].rec.value) {
									t.Errorf("scan: %s instead of %s, err: %v", kv.Key, entries[j].key, err)
									return
								}
							}
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

// TestReader_Allocations keeps the reads as cheap as they were measured to be
func TestReader_Allocations(t *testing.T) {
	entries := numberedEntries(20_000)
	entries[500].rec.value = make([]byte, 5_000)
	r := openBlock(t, writeEntries(t, entries...).Path, CacheSize)
	require.NoError(t, r.loadFilter())

	for _, tt := range []struct {
		name string
		key  string
		read func(keys []string) error
		want float64
	}{
		{name: "get", key: "key00000100", want: 3, read: func(keys []string) error { _, err := r.Get(t.Context(), keys); return err }},
		{name: "get apart", key: "key00000500", want: 3, read: func(keys []string) error { _, err := r.Get(t.Context(), keys); return err }},
		{name: "exist", key: "key00000100", want: 2, read: func(keys []string) error { _, err := r.Exist(t.Context(), keys); return err }},
		{name: "absent", key: strings.Repeat("absent", 3), want: 2, read: func(keys []string) error { _, err := r.Exist(t.Context(), keys); return err }},
	} {
		keys := []string{tt.key}
		require.NoError(t, tt.read(keys))
		var failed error
		allocations := testing.AllocsPerRun(500, func() {
			if err := tt.read(keys); err != nil {
				failed = err
			}
		})
		require.NoError(t, failed)
		require.LessOrEqual(t, allocations, tt.want, tt.name)
	}
}
