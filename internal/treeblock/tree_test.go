package treeblock

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeBlock(t testing.TB, values map[string][]byte) string {
	t.Helper()

	filePath := filepath.Join(t.TempDir(), "test.block")
	w, err := create(filePath, nil)
	require.NoError(t, err)
	for i, key := range slices.Sorted(maps.Keys(values)) {
		require.NoError(t, w.add(key, record{version: uint64(i), value: values[key]}))
	}
	output, err := w.finish()
	require.NoError(t, err)
	require.Equal(t, uint64(len(values)), output.Count)
	return filePath
}

// TestTree_Shapes reads every key, a key right after each of them, and every range start, for trees of different shapes
func TestTree_Shapes(t *testing.T) {
	t.Parallel()

	const maxKeyLength = 10_240
	random := rand.New(rand.NewPCG(1, 1))
	randomKey := func(maxLength int) string {
		key := make([]byte, 1+random.IntN(maxLength))
		for i := range key {
			key[i] = byte(random.IntN(256))
		}
		return string(key)
	}

	tests := []struct {
		name   string
		count  int
		levels int
		key    func(i int) string
	}{
		{name: "one key", count: 1, levels: 0, key: func(int) string { return "k" }},
		{name: "one leaf", count: 50, levels: 0, key: func(i int) string { return fmt.Sprintf("key%04d", i) }},
		{name: "two levels", count: 5_000, levels: 1, key: func(i int) string { return fmt.Sprintf("key%06d", i) }},
		{name: "three levels", count: 60_000, levels: 2, key: func(i int) string { return fmt.Sprintf("%06d-%s", i, strings.Repeat("x", 40)) }},
		{name: "random bytes", count: 20_000, levels: 2, key: func(int) string { return randomKey(20) }},
		{name: "prefixes of each other", count: 3_000, levels: 11, key: func(i int) string { return strings.Repeat("a", i+1) }},
		// no two of them fit in a page, so every inner page has the two children it needs at least
		{name: "longest keys", count: 100, levels: 7, key: func(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("a", maxKeyLength-4), i) }},
		{name: "longest random keys", count: 300, levels: 1, key: func(int) string { return randomKey(maxKeyLength) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := make(map[string][]byte, tt.count)
			for i := range tt.count {
				value := make([]byte, random.IntN(40))
				if random.IntN(50) == 0 {
					value = make([]byte, random.IntN(3*apartValueSize))
				}
				for j := range value {
					value[j] = byte(random.IntN(256))
				}
				values[tt.key(i)] = value
			}
			keys := slices.Sorted(maps.Keys(values))

			r, err := Open(writeBlock(t, values), 64<<10)
			require.NoError(t, err)
			defer func() {
				require.NoError(t, r.Close())
			}()
			require.LessOrEqual(t, r.levels, tt.levels)

			for i, key := range keys {
				got, getErr := r.Get(t.Context(), []string{key})
				require.NoError(t, getErr)
				require.Len(t, got, 1)
				require.Equal(t, key, got[0].Key)
				require.Equal(t, uint64(i), got[0].Version)
				require.Equal(t, string(values[key]), string(got[0].Value))

				after := key + "\x00"
				if _, ok := values[after]; !ok {
					absent, existErr := r.Exist(t.Context(), []string{after})
					require.NoError(t, existErr)
					require.Empty(t, absent)
				}
			}

			// all at once, with the keys twice and in another order
			many := slices.Concat(keys, keys)
			random.Shuffle(len(many), func(i, j int) { many[i], many[j] = many[j], many[i] })
			exist, err := r.Exist(t.Context(), many)
			require.NoError(t, err)
			require.Len(t, exist, len(keys))

			require.Equal(t, keys, scanKeys(t, r, nil, len(keys)))
			for range 200 {
				i := random.IntN(len(keys))
				want := keys[i+1 : min(i+1+200, len(keys))]
				require.True(t, slices.Equal(want, scanKeys(t, r, &keys[i], 200)))
			}
			before := ""
			require.True(t, slices.Equal(keys, scanKeys(t, r, &before, len(keys))))
		})
	}
}

func scanKeys(t *testing.T, r *Reader, startKey *string, limit int) []string {
	t.Helper()

	it := r.Scan(startKey)
	var keys []string
	for len(keys) < limit {
		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		if !ok {
			break
		}
		keys = append(keys, it.Key().Key)
	}
	return keys
}

// TestTree_ConcurrentReads reads with a cache of one set, so that every page is replaced while others read it
func TestTree_ConcurrentReads(t *testing.T) {
	t.Parallel()

	values := make(map[string][]byte)
	for i := range 20_000 {
		key := fmt.Sprintf("key%06d", i)
		values[key] = []byte(strings.Repeat(key, 1+i%5))
	}
	keys := slices.Sorted(maps.Keys(values))

	r, err := Open(writeBlock(t, values), cacheWays*pageSize)
	require.NoError(t, err)
	require.Len(t, r.cache.slots, cacheWays)
	defer func() {
		require.NoError(t, r.Close())
	}()

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 5_000 {
				i := rand.IntN(len(keys) - 5)
				got, err := r.Get(t.Context(), keys[i:i+5])
				if err != nil || len(got) != 5 {
					t.Errorf("got %d keys, err: %v", len(got), err)
					return
				}
				for _, kv := range got {
					if string(values[kv.Key]) != string(kv.Value) {
						t.Errorf("wrong value of %s: %s", kv.Key, kv.Value)
						return
					}
				}
			}
		})
	}
	wg.Wait()

	// nothing holds a page anymore besides the cache
	for i := range r.cache.slots {
		if f := r.cache.slots[i].Load(); f != nil {
			require.Equal(t, int32(1), f.refs.Load())
		}
	}
}

// TestTree_CacheKeepsPages fills the only set of a cache, and checks which pages it gives up
func TestTree_CacheKeepsPages(t *testing.T) {
	t.Parallel()

	c := newCache(cacheWays * pageSize)
	add := func(offset uint64, inner bool) {
		f := c.newFrame(10, inner)
		c.add(offset, f)
		c.release(f)
	}
	has := func(offset uint64) bool {
		f := c.get(offset)
		if f == nil {
			return false
		}
		c.release(f)
		return true
	}

	for offset := range uint64(cacheWays) {
		add(offset, false)
	}
	// every page has a place, and is used now
	for offset := range uint64(cacheWays) {
		require.True(t, has(offset))
	}

	// takes the place of one page, after which no other is marked as used
	add(100, false)
	require.True(t, has(100))
	kept := 0
	for offset := range uint64(cacheWays) {
		if has(offset) {
			kept++
		}
	}
	require.Equal(t, cacheWays-1, kept)

	// inner pages take the places of the leaves, but not the other way around
	for offset := range uint64(cacheWays) {
		add(200+offset, true)
	}
	add(300, false)
	require.False(t, has(300))
	for offset := range uint64(cacheWays) {
		require.True(t, has(200+offset))
	}
	add(400, true)
	require.True(t, has(400))
}

func TestTree_Filter(t *testing.T) {
	t.Parallel()

	values := make(map[string][]byte)
	for i := range 50_000 {
		values[fmt.Sprintf("key%06d", i)] = []byte("value")
	}
	filePath := writeBlock(t, values)

	absent := make([]string, 5_000)
	for i := range absent {
		absent[i] = fmt.Sprintf("key%06d-absent", i)
	}
	keys := slices.Sorted(maps.Keys(values))

	tests := []struct {
		name string
		size int64
		want bool
	}{
		{name: "fits", size: CacheSize, want: true},
		{name: "leaves too little for the pages", size: filterReserve, want: false},
		{name: "no cache", size: 0, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := Open(filePath, tt.size)
			require.NoError(t, err)
			defer func() {
				require.NoError(t, r.Close())
			}()

			// only a key which is not found loads it
			exist, err := r.Exist(t.Context(), keys)
			require.NoError(t, err)
			require.Len(t, exist, len(keys))
			require.Nil(t, r.filter.Load())

			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					found, existErr := r.Exist(t.Context(), absent)
					if existErr != nil || len(found) != 0 {
						t.Errorf("found %d keys, err: %v", len(found), existErr)
					}
				})
			}
			wg.Wait()
			require.Equal(t, tt.want, r.filter.Load() != nil)

			exist, err = r.Exist(t.Context(), keys)
			require.NoError(t, err)
			require.Len(t, exist, len(keys))
		})
	}
}
