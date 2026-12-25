package treeblock

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// randomEntries returns up to count entries in key order, with keys and values of one of many shapes
func randomEntries(random *rand.Rand, count int) []entry {
	const maxKeyLength = 10_240

	shape := random.IntN(7)
	prefix := strings.Repeat("prefix/", random.IntN(100))
	newKey := func() string {
		number := random.IntN(4 * count)
		switch shape {
		case 0:
			return fmt.Sprintf("%08d", number)
		case 1:
			return fmt.Sprintf("%s%d", prefix, number)
		case 2:
			// any bytes
			key := make([]byte, random.IntN(12))
			for i := range key {
				key[i] = byte(random.Uint32())
			}
			return string(key)
		case 3:
			// prefixes of each other
			return strings.Repeat("a", number%2_000) + strings.Repeat("b", random.IntN(2))
		case 4:
			// a few of them are the longest ones
			key := fmt.Sprintf("%06d", number)
			if number%20 == 0 {
				key += strings.Repeat("x", maxKeyLength-len(key))
			}
			return key
		case 5:
			// different only at the end
			return strings.Repeat("s", 3_000) + fmt.Sprintf("%06d", number)
		default:
			return fmt.Sprintf("tenant%d/user%d/%s", number%5, number%50, strings.Repeat("z", number%300))
		}
	}

	// often all of the same size
	sizes := []int{0, 1, 30, 200, apartValueSize - 1, apartValueSize, 1_023, 1_024, 5_000, 40_000}
	if random.IntN(2) == 0 {
		sizes = sizes[random.IntN(7):][:1]
	}

	records := make(map[string]record)
	for range 1 + random.IntN(count) {
		value := make([]byte, sizes[random.IntN(len(sizes))])
		for i := range value {
			// can be compressed, but is different for every key
			value[i] = byte(random.Uint32() % 7)
		}
		rec := record{version: random.Uint64() >> random.IntN(64) >> 1, value: value}
		if random.IntN(3) == 0 {
			rec.hasExpiration = true
			rec.expiresAt = []int64{0, -1, 1_800_000_000, math.MaxInt64, math.MinInt64}[random.IntN(5)]
		}
		records[newKey()] = rec
	}

	entries := make([]entry, 0, len(records))
	for _, key := range slices.Sorted(maps.Keys(records)) {
		entries = append(entries, entry{key: key, rec: records[key]})
	}
	return entries
}

// checkReads makes random reads of every kind, and compares them with the entries
func checkReads(random *rand.Rand, t *testing.T, r *Reader, entries []entry, count int) error {
	find := func(key string) (int, bool) {
		return slices.BinarySearchFunc(entries, key, func(e entry, key string) int { return strings.Compare(e.key, key) })
	}
	newKey := func() string {
		key := entries[random.IntN(len(entries))].key
		switch random.IntN(8) {
		case 0:
			return key + "\x00"
		case 1:
			return key[:random.IntN(len(key)+1)]
		case 2:
			if key != "" {
				return key[:len(key)-1] + string([]byte{key[len(key)-1] + 1})
			}
		}
		return key
	}

	for range count {
		if random.IntN(4) == 0 {
			var start *string
			from := 0
			if random.IntN(10) != 0 {
				start = new(newKey())
				var found bool
				if from, found = find(*start); found {
					from++
				}
			}
			it := r.Scan(start)
			for i := from; i < min(len(entries)+1, from+random.IntN(100)); i++ {
				ok, err := it.Next(t.Context())
				if err != nil {
					return err
				}
				if ok != (i < len(entries)) {
					return fmt.Errorf("scan from %v: position %d of %d, has next: %t", start, i, len(entries), ok)
				}
				if !ok {
					break
				}
				if got := it.Key(); got.Key != entries[i].key || got.Version != entries[i].rec.version {
					return fmt.Errorf("scan from %v: got %q instead of %q", start, got.Key, entries[i].key)
				}
				if random.IntN(2) == 0 {
					kv, err := it.KV()
					if err != nil {
						return err
					}
					if !bytes.Equal(kv.Value, entries[i].rec.value) {
						return fmt.Errorf("scan from %v: wrong value of %q", start, kv.Key)
					}
				}
			}
			continue
		}

		keys := make([]string, 1+random.IntN(8))
		want := make(map[string]record)
		for i := range keys {
			keys[i] = newKey()
			if at, found := find(keys[i]); found {
				want[keys[i]] = entries[at].rec
			}
		}
		wantKeys := slices.Sorted(maps.Keys(want))
		if random.IntN(2) == 0 {
			got, err := r.Exist(t.Context(), keys)
			if err != nil {
				return err
			}
			if len(got) != len(want) {
				return fmt.Errorf("exist %q: got %d keys instead of %d", keys, len(got), len(want))
			}
			for i, key := range wantKeys {
				if got[i].Key != key || got[i].Version != want[key].version {
					return fmt.Errorf("exist %q: got %q instead of %q", keys, got[i].Key, key)
				}
			}
			continue
		}
		got, err := r.Get(t.Context(), keys)
		if err != nil {
			return err
		}
		if len(got) != len(want) {
			return fmt.Errorf("get %q: got %d keys instead of %d", keys, len(got), len(want))
		}
		for i, key := range wantKeys {
			if got[i].Key != key || !bytes.Equal(got[i].Value, want[key].value) || (got[i].ExpiresAt != nil) != want[key].hasExpiration {
				return fmt.Errorf("get %q: got %q instead of %q, or a wrong value", keys, got[i].Key, key)
			}
		}
	}
	return nil
}

// writeAnyCompression has a dictionary of the values themselves when they have enough in common
func writeAnyCompression(random *rand.Rand, t *testing.T, entries []entry) string {
	t.Helper()

	mode := allCompressions[random.IntN(len(allCompressions))]
	var d *dictionary
	if mode == CompressionZstdDictionary {
		s := &samples{}
		for _, e := range entries {
			require.NoError(t, s.add(e.rec, nil))
		}
		var err error
		d, err = buildDictionary(s.values[:min(len(s.values), 300)], s.size)
		require.NoError(t, err)
	}
	return writeCompressed(t, mode, d, entries...).Path
}

func checkSeed(t *testing.T, seed uint64) {
	t.Helper()

	random := rand.New(rand.NewPCG(seed, 9))
	entries := randomEntries(random, []int{1, 10, 200, 3_000}[random.IntN(4)])
	filePath := writeAnyCompression(random, t, entries)

	sizes := []int64{0, cacheWays * pageSize, 4 * cacheWays * pageSize, filterReserve + 8<<10, CacheSize}
	r, err := Open(filePath, sizes[random.IntN(len(sizes))])
	require.NoError(t, err)

	var wg sync.WaitGroup
	for worker := range uint64(4) {
		wg.Go(func() {
			if err := checkReads(rand.New(rand.NewPCG(seed, 10+worker)), t, r, entries, 60); err != nil {
				t.Errorf("seed %d: %v", seed, err)
			}
		})
	}
	wg.Wait()
	for i := range r.cache.slots {
		if f := r.cache.slots[i].Load(); f != nil {
			require.Equal(t, int32(1), f.refs.Load(), "seed %d", seed)
		}
	}
	require.NoError(t, r.Close())
}

// TestModel compares blocks of random shapes with their entries, read by a few goroutines at the same time.
// FuzzModel does the same for as many seeds as there is time for
func TestModel(t *testing.T) {
	t.Parallel()

	const workers = 8
	for worker := range uint64(workers) {
		t.Run(fmt.Sprintf("worker=%d", worker), func(t *testing.T) {
			t.Parallel()
			for seed := worker; seed < 400; seed += workers {
				checkSeed(t, seed)
			}
		})
	}
}

func FuzzModel(f *testing.F) {
	f.Add(uint64(time.Second))
	f.Fuzz(checkSeed)
}
