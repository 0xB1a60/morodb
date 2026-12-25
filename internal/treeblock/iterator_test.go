package treeblock

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIterator_EveryStart(t *testing.T) {
	t.Parallel()

	// two levels, so the start is at every place of a leaf
	entries := numberedEntries(3_000)
	keys := make([]string, len(entries))
	for i, e := range entries {
		keys[i] = e.key
	}
	r := openBlock(t, writeEntries(t, entries...).Path, 0)
	require.Equal(t, 1, r.levels)

	require.Equal(t, keys, scanKeys(t, r, nil, len(keys)+1))
	require.Equal(t, keys, scanKeys(t, r, new(""), len(keys)+1))
	for i := range keys {
		want := keys[i+1 : min(i+4, len(keys))]
		require.True(t, slices.Equal(want, scanKeys(t, r, &keys[i], 3)), keys[i])
		// between two keys
		require.True(t, slices.Equal(want, scanKeys(t, r, new(keys[i]+"\x00"), 3)), keys[i])
	}
	require.Empty(t, scanKeys(t, r, new("z"), 1))
}

func TestIterator_End(t *testing.T) {
	t.Parallel()

	r := openBlock(t, writeEntries(t, numberedEntries(1)...).Path, 0)
	it := r.Scan(nil)
	ok, err := it.Next(t.Context())
	require.NoError(t, err)
	require.True(t, ok)
	for range 3 {
		ok, err = it.Next(t.Context())
		require.NoError(t, err)
		require.False(t, ok)
	}
}

// TestIterator_CancelIsNotTheEnd continues after a canceled call where it was
func TestIterator_CancelIsNotTheEnd(t *testing.T) {
	t.Parallel()

	r := openBlock(t, writeEntries(t, numberedEntries(2_000)...).Path, 0)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	it := r.Scan(nil)
	for i := range 2_000 {
		_, err := it.Next(canceled)
		require.ErrorIs(t, err, context.Canceled)
		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, fmt.Sprintf("key%08d", i), it.Key().Key)
	}
}

// TestIterator_ErrorIsFinal breaks a leaf in the middle. A caller which goes on after the error must not get the keys
// after the leaf, as if the ones in it did not exist
func TestIterator_ErrorIsFinal(t *testing.T) {
	t.Parallel()

	filePath := writeEntries(t, numberedEntries(5_000)...).Path
	valid := openBlock(t, filePath, 0)
	require.Greater(t, valid.root.count, 4)
	content, err := os.ReadFile(filePath)
	require.NoError(t, err)

	for _, broken := range []int{0, 2, valid.root.count - 1} {
		offset, _, err := valid.root.child(broken)
		require.NoError(t, err)
		changed := slices.Clone(content)
		changed[offset] ^= 1
		r := openBlock(t, writeContent(t, changed), 0)

		for _, start := range []*string{nil, new("")} {
			it := r.Scan(start)
			var failed error
			for failed == nil {
				var ok bool
				ok, failed = it.Next(t.Context())
				require.True(t, ok || failed != nil, "the end was reached")
			}
			require.ErrorContains(t, failed, "checksum mismatch of page")
			for range 3 {
				ok, err := it.Next(t.Context())
				require.False(t, ok)
				require.Equal(t, failed, err)
			}
		}
	}
}

// TestIterator_InvalidEntry has a page with a right hash and a wrong record
func TestIterator_InvalidEntry(t *testing.T) {
	t.Parallel()

	var b pageBuilder
	b.add("a", appendRecord(nil, record{}, 0))
	b.add("b", []byte{5, 0})
	b.add("c", appendRecord(nil, record{}, 0))
	raw, err := b.appendPage(nil, 0)
	require.NoError(t, err)

	r := &Reader{root: mustParsePage(t, raw), cache: newCache(0)}
	it := r.Scan(nil)
	ok, err := it.Next(t.Context())
	require.NoError(t, err)
	require.True(t, ok)
	for range 2 {
		ok, err = it.Next(t.Context())
		require.ErrorContains(t, err, "parsing record of key b")
		require.False(t, ok)
	}

	_, err = r.Get(t.Context(), []string{"b"})
	require.ErrorContains(t, err, "unknown compression")
}

func TestIterator_KeysAreCopies(t *testing.T) {
	t.Parallel()

	entries := numberedEntries(5_000)
	r := openBlock(t, writeEntries(t, entries...).Path, 0)
	it := r.Scan(nil)
	var keys []string
	var values [][]byte
	for {
		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		if !ok {
			break
		}
		kv, err := it.KV()
		require.NoError(t, err)
		keys = append(keys, it.Key().Key)
		values = append(values, kv.Value)
	}
	// the memory of the leaves was reused many times
	require.Len(t, keys, len(entries))
	for i, e := range entries {
		require.Equal(t, e.key, keys[i])
		require.True(t, bytes.Equal(e.rec.value, values[i]))
	}
}

// TestIterator_KVAsOftenAsNeeded reads the values of some keys never, and of others twice
func TestIterator_KVAsOftenAsNeeded(t *testing.T) {
	t.Parallel()

	entries := numberedEntries(1_000)
	for i := range entries {
		value := binary.LittleEndian.AppendUint32(nil, uint32(i))
		entries[i].rec.value = bytes.Repeat(value, 1+i%400)
	}
	entries[700].rec.value = bytes.Repeat([]byte("large"), 100_000)
	r := openBlock(t, writeEntries(t, entries...).Path, 0)

	it := r.Scan(nil)
	for i := range entries {
		ok, err := it.Next(t.Context())
		require.NoError(t, err)
		require.True(t, ok)
		for range i % 3 {
			kv, err := it.KV()
			require.NoError(t, err)
			require.Equal(t, entries[i].key, kv.Key)
			require.True(t, bytes.Equal(entries[i].rec.value, kv.Value), "key %d", i)
		}
		require.Equal(t, uint64(i), it.Key().Version)
	}
}

// TestIterator_LeavesTheCacheAlone scans everything, the pages which are read by key stay
func TestIterator_LeavesTheCacheAlone(t *testing.T) {
	t.Parallel()

	r := openBlock(t, writeEntries(t, numberedEntries(20_000)...).Path, cacheWays*pageSize)
	_, err := r.Get(t.Context(), []string{"key00000001"})
	require.NoError(t, err)
	var before []*frame
	for i := range r.cache.slots {
		before = append(before, r.cache.slots[i].Load())
	}
	require.Len(t, scanKeys(t, r, nil, 20_001), 20_000)
	for i := range r.cache.slots {
		require.Same(t, before[i], r.cache.slots[i].Load())
	}
}
