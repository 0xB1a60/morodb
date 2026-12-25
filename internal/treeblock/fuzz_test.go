package treeblock

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
)

// fuzzRecords decodes the input into records. The keys share prefixes with the ones before them, and can be up to the
// longest allowed length, so a short input makes trees of many levels
func fuzzRecords(data []byte) map[string]record {
	const maxKeyLength = 10_240

	next := func() int {
		if len(data) == 0 {
			return 0
		}
		b := data[0]
		data = data[1:]
		return int(b)
	}

	records := make(map[string]record)
	previous := ""
	for len(data) > 0 && len(records) < 400 {
		flags := next()
		key := ""
		if flags&1 != 0 {
			key = previous[:min(len(previous), next()*(1+flags>>5))]
		}
		suffixLen := next() % 16
		suffix := data[:min(len(data), suffixLen)]
		data = data[len(suffix):]
		key += string(suffix)
		if flags&2 != 0 {
			key += strings.Repeat(string(rune(next())), next()*(1+flags>>5))
		}
		key = key[:min(len(key), maxKeyLength)]

		size := next()
		if flags&4 != 0 {
			// around the size from which a value is not in the leaf, and larger than a window of a scan
			size = []int{apartValueSize - 1, apartValueSize, apartValueSize + 1, pageSize, 70_000}[size%5]
		}
		rec := record{
			version:       uint64(next()) << (flags >> 2),
			hasExpiration: flags&8 != 0,
			value:         bytes.Repeat([]byte{byte(len(records))}, size),
		}
		if rec.hasExpiration {
			rec.expiresAt = int64(next()-128) << (flags >> 3)
		}
		records[key] = rec
		previous = key
	}
	return records
}

func writeRecords(t testing.TB, records map[string]record) string {
	t.Helper()

	filePath := filepath.Join(t.TempDir(), "fuzz.block")
	w, err := create(filePath, nil)
	require.NoError(t, err)
	for _, key := range slices.Sorted(maps.Keys(records)) {
		require.NoError(t, w.add(key, records[key]))
	}
	_, err = w.finish()
	require.NoError(t, err)
	return filePath
}

// FuzzTree_Contents writes any records, and compares every kind of read with the records themselves
func FuzzTree_Contents(f *testing.F) {
	f.Add(uint8(0), []byte("\x00"))
	f.Add(uint8(3), []byte("\x00\x03key\x05\x01\x01\x02\x021\x04\x02\x01\x02\x022\x05\x03"))
	f.Add(uint8(1), bytes.Repeat([]byte("\xe7\xff\x04abcdx\xff\x01\x09\xe3\xf0\x02zzy\xf0\x02\x07"), 40))
	f.Add(uint8(2), bytes.Repeat([]byte("\x05\x0f\x07\x01\x02\x03\x04\x05\x06\x07\x01\x08\x0c\x04wxyz\x03\x02\x09"), 60))

	f.Fuzz(func(t *testing.T, cache uint8, data []byte) {
		records := fuzzRecords(data)
		if len(records) == 0 {
			return
		}
		keys := slices.Sorted(maps.Keys(records))

		sizes := []int64{0, cacheWays * pageSize, filterReserve + 4<<10, CacheSize}
		r, err := Open(writeRecords(t, records), sizes[int(cache)%len(sizes)])
		require.NoError(t, err)
		defer func() {
			require.NoError(t, r.Close())
		}()

		// the keys, and the ones closest to them
		asked := make([]string, 0, len(keys)*4+1)
		asked = append(asked, "")
		for _, key := range keys {
			asked = append(asked, key, key+"\x00")
			if len(key) > 0 {
				last := len(key) - 1
				asked = append(asked, key[:last], key[:last]+string([]byte{key[last] - 1, 0xff}))
			}
		}

		for _, key := range asked {
			got, getErr := r.Get(t.Context(), []string{key})
			require.NoError(t, getErr)
			rec, ok := records[key]
			if !ok {
				require.Empty(t, got, "key %q", key)
				continue
			}
			require.Len(t, got, 1, "key %q", key)
			requireRecord(t, key, rec, got[0].Key, got[0].Version, got[0].ExpiresAt)
			require.True(t, bytes.Equal(rec.value, got[0].Value), "key %q", key)
		}

		slices.Reverse(asked)
		exist, err := r.Exist(t.Context(), asked)
		require.NoError(t, err)
		require.Len(t, exist, len(keys))
		for i, key := range keys {
			requireRecord(t, key, records[key], exist[i].Key, exist[i].Version, exist[i].ExpiresAt)
		}

		require.Equal(t, keys, scanKeys(t, r, nil, len(keys)+1))
		for i := 0; i < len(asked); i += 1 + len(asked)/20 {
			after, found := slices.BinarySearch(keys, asked[i])
			if found {
				after++
			}
			require.True(t, slices.Equal(keys[after:], scanKeys(t, r, &asked[i], len(keys)+1)), "start %q", asked[i])
		}
	})
}

func requireRecord(t *testing.T, key string, rec record, gotKey string, gotVersion uint64, gotExpiresAt *string) {
	t.Helper()

	require.Equal(t, key, gotKey)
	want := rec.keyVersioned(key)
	require.Equal(t, want.Version, gotVersion)
	require.Equal(t, want.ExpiresAt, gotExpiresAt)
}

type fuzzedBlock struct {
	records map[string]record
	keys    []string
	content []byte
	// pages are the offsets and the sizes of all pages
	pages [][2]uint64
}

// fuzzBlock is a block with inner levels, values in and apart from the leaves, and a filter
var fuzzBlock = sync.OnceValues(func() (fuzzedBlock, error) {
	b := fuzzedBlock{records: make(map[string]record)}
	for i := range 300 {
		key := fmt.Sprintf("%s%04d", strings.Repeat("k", i%700), i)
		b.records[key] = record{
			version:       uint64(i),
			hasExpiration: i%3 == 0,
			expiresAt:     int64(i),
			value:         bytes.Repeat([]byte{byte(i)}, []int{0, 20, 200, 600}[i%4]),
		}
		if i%3 == 1 {
			// compressed, the largest ones are not in the leaf even then
			rec := b.records[key]
			rec.value = jsonValue([]int{100, 400, 3_000}[i%9/3], uint64(i))
			b.records[key] = rec
		}
	}
	b.keys = slices.Sorted(maps.Keys(b.records))

	dir, err := os.MkdirTemp("", "treeblock-fuzz")
	if err != nil {
		return fuzzedBlock{}, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a leftover of a test
	filePath := filepath.Join(dir, "valid.block")

	s := &samples{}
	for i := range uint64(100) {
		s.values = append(s.values, jsonValue(500, 1_000+i))
		s.size += 500
	}
	d, err := buildDictionary(s.values, s.size)
	if err != nil {
		return fuzzedBlock{}, err
	}
	w, err := create(filePath, d)
	if err != nil {
		return fuzzedBlock{}, err
	}
	converters := []*converter{{mode: CompressionZstdDictionary, dictionary: d}, {mode: CompressionZstd}, {mode: CompressionMinLZ}}
	for i, key := range b.keys {
		rec, convertErr := converters[i%len(converters)].convert(b.records[key], nil)
		if convertErr != nil {
			return fuzzedBlock{}, convertErr
		}
		if err = w.add(key, rec); err != nil {
			return fuzzedBlock{}, err
		}
	}
	if _, err = w.finish(); err != nil {
		return fuzzedBlock{}, err
	}
	if b.content, err = os.ReadFile(filePath); err != nil {
		return fuzzedBlock{}, err
	}

	footer := b.content[len(b.content)-footerSize:]
	level := [][2]uint64{{binary.LittleEndian.Uint64(footer), binary.LittleEndian.Uint64(footer[8:])}}
	for range binary.LittleEndian.Uint64(footer[16:]) {
		b.pages = append(b.pages, level...)
		var below [][2]uint64
		for _, at := range level {
			p, err := parsePage(b.content[at[0] : at[0]+at[1]])
			if err != nil {
				return fuzzedBlock{}, err
			}
			for i := range p.count {
				offset, size, err := p.child(i)
				if err != nil {
					return fuzzedBlock{}, err
				}
				below = append(below, [2]uint64{offset, size})
			}
		}
		level = below
	}
	b.pages = append(b.pages, level...)
	return b, nil
})

// readAll reads the block in every way and returns the first error, everything read before it has to be right
func readAll(t *testing.T, content []byte, valid fuzzedBlock) error {
	t.Helper()

	keys := valid.keys
	check := func(key string, version uint64, value []byte) {
		rec, ok := valid.records[key]
		require.True(t, ok, "unknown key %q", key)
		require.Equal(t, rec.version, version)
		require.True(t, bytes.Equal(rec.value, value), "key %q", key)
	}

	filePath := filepath.Join(t.TempDir(), "fuzz.block")
	require.NoError(t, os.WriteFile(filePath, content, 0o600))

	r, err := Open(filePath, CacheSize)
	if err != nil {
		return err
	}
	defer func() {
		require.NoError(t, r.Close())
	}()

	// not found, so the filter is loaded
	absent, err := r.Get(t.Context(), []string{"absent"})
	if err != nil {
		return err
	}
	for _, kv := range absent {
		check(kv.Key, kv.Version, kv.Value)
	}

	got, err := r.Get(t.Context(), keys)
	if err != nil {
		return err
	}
	require.Len(t, got, len(keys))
	for _, kv := range got {
		check(kv.Key, kv.Version, kv.Value)
	}

	it := r.Scan(nil)
	count := 0
	for {
		ok, err := it.Next(t.Context())
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		kv, err := it.KV()
		if err != nil {
			return err
		}
		check(kv.Key, kv.Version, kv.Value)
		count++
	}
	require.Len(t, keys, count)
	return nil
}

// FuzzTree_Corruption changes any bytes of a block or cuts it: a read fails or returns the right value, never hides a key
func FuzzTree_Corruption(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1}, uint32(0))
	f.Add([]byte{0xff, 0xff, 0xff, 0x80}, uint32(1))
	f.Add([]byte{1, 0, 0, 1, 2, 0, 0, 1}, uint32(100))

	f.Fuzz(func(t *testing.T, changes []byte, cut uint32) {
		valid, err := fuzzBlock()
		require.NoError(t, err)

		content := slices.Clone(valid.content)
		for len(changes) >= 4 {
			offset := int(changes[0]) | int(changes[1])<<8 | int(changes[2])<<16
			content[len(content)-1-offset%len(content)] ^= changes[3]
			changes = changes[4:]
		}
		if cut%4 == 0 {
			content = content[:len(content)-int(cut/4)%len(content)]
		}

		if err = readAll(t, content, valid); err == nil {
			require.True(t, bytes.Equal(valid.content, content), "a change was not noticed")
		}
	})
}

// TestTree_EveryPartIsChecked changes bytes of every part of a block, each has to be noticed
func TestTree_EveryPartIsChecked(t *testing.T) {
	t.Parallel()

	valid, err := fuzzBlock()
	require.NoError(t, err)
	require.NoError(t, readAll(t, valid.content, valid))

	size := len(valid.content)
	footer := valid.content[size-footerSize:]
	filterOffset := int(binary.LittleEndian.Uint64(footer[24:]))
	filterSize := int(binary.LittleEndian.Uint64(footer[32:]))
	dictionaryOffset := int(binary.LittleEndian.Uint64(footer[40:]))
	dictionarySize := int(binary.LittleEndian.Uint64(footer[48:]))
	require.Positive(t, dictionarySize)

	var offsets []int
	for offset := dictionaryOffset; offset < dictionaryOffset+dictionarySize; offset += 61 {
		offsets = append(offsets, offset)
	}
	for offset := size - footerSize; offset < size; offset++ {
		offsets = append(offsets, offset)
	}
	for offset := filterOffset; offset < filterOffset+filterSize; offset += 7 {
		offsets = append(offsets, offset)
	}
	for _, page := range valid.pages {
		start, end := int(page[0]), int(page[0]+page[1])
		offsets = append(offsets, start, (start+end)/2, end-trailerSize, end-8, end-5, end-1)
	}
	// the values, and whatever else there is
	for offset := 0; offset < size; offset += 211 {
		offsets = append(offsets, offset)
	}

	for _, offset := range offsets {
		content := slices.Clone(valid.content)
		content[offset] ^= 0x01
		require.Error(t, readAll(t, content, valid), "offset %d of %d", offset, size)
	}
}

// FuzzTree_ValidHashes changes a block and fixes the hashes, as a broken writer would: a read can return anything,
// but must neither panic, nor run forever, nor allocate more than the file has
func FuzzTree_ValidHashes(f *testing.F) {
	for part := range uint8(4) {
		f.Add(part, uint16(0), []byte{0, 0, 0xff, 1, 0, 0xff, 2, 0, 0xff})
		f.Add(part, uint16(3), []byte{16, 0, 0xff, 17, 0, 0xff, 20, 0, 1, 40, 0, 0x80})
	}

	// from the start: the shape of the filter, and the number of levels
	f.Add(uint8(0x81), uint16(0), []byte{8, 0, 0xff})
	f.Add(uint8(0x81), uint16(0), []byte{12, 0, 0xff})
	f.Add(uint8(0x81), uint16(0), []byte{12, 0, 0, 13, 0, 0})
	f.Add(uint8(0x80), uint16(0), []byte{23, 0, 0xff})

	// the dictionary, from its start and its end
	f.Add(uint8(0xc0), uint16(0), []byte{4, 0, 0xff, 8, 0, 0xff, 30, 0, 0})
	f.Add(uint8(0x40), uint16(0), []byte{4, 0, 0xff, 200, 0, 0xff})

	f.Fuzz(func(t *testing.T, part uint8, index uint16, changes []byte) {
		valid, err := fuzzBlock()
		require.NoError(t, err)
		content := slices.Clone(valid.content)

		footer := content[len(content)-footerSize:]
		var start, end uint64
		hashSize := 8
		switch {
		case part&0x40 != 0:
			start = binary.LittleEndian.Uint64(footer[40:])
			end = start + binary.LittleEndian.Uint64(footer[48:])
		case part%4 == 0:
			start, end = uint64(len(content)-footerSize), uint64(len(content)-8)
		case part%4 == 1:
			start = binary.LittleEndian.Uint64(footer[24:])
			end = start + binary.LittleEndian.Uint64(footer[32:])
		default:
			page := valid.pages[int(index)%len(valid.pages)]
			start, end, hashSize = page[0], page[0]+page[1], 4
		}

		changed := content[start : end-uint64(hashSize)]
		for len(changes) >= 3 {
			// from the end, where the counts and sizes of a page are
			offset := (int(changes[0]) | int(changes[1])<<8) % len(changed)
			if part&0x80 == 0 {
				offset = len(changed) - 1 - offset
			}
			changed[offset] = changes[2]
			changes = changes[3:]
		}
		hash := binary.LittleEndian.AppendUint64(nil, xxhash.Sum64(changed))
		copy(content[end-uint64(hashSize):end], hash)

		filePath := filepath.Join(t.TempDir(), "fuzz.block")
		require.NoError(t, os.WriteFile(filePath, content, 0o600))
		readAnything(t, filePath, valid.keys)
	})
}

// readAnything reads the block in every way, no matter what is returned
func readAnything(t *testing.T, filePath string, keys []string) {
	t.Helper()

	r, err := Open(filePath, CacheSize)
	if err != nil {
		return
	}
	defer func() {
		require.NoError(t, r.Close())
	}()

	for _, key := range append([]string{"", "absent", "zzz"}, keys...) {
		_, _ = r.Get(t.Context(), []string{key})
	}
	_, _ = r.Exist(t.Context(), keys)

	for _, start := range []*string{nil, &keys[len(keys)/2]} {
		it := r.Scan(start)
		for range 10 * len(keys) {
			ok, err := it.Next(t.Context())
			if err != nil || !ok {
				break
			}
			_, _ = it.KV()
		}
	}
}

// FuzzTree_Page parses any bytes with a valid hash as a page
func FuzzTree_Page(f *testing.F) {
	var b pageBuilder
	b.add("key1", appendRecord(nil, record{value: []byte("value")}, 0))
	b.add("key2", appendRecord(nil, record{apart: true, ref: valueRef{offset: 10, size: 20}}, 5))
	valid, err := b.appendPage(nil, 5)
	require.NoError(f, err)
	f.Add(valid[:len(valid)-4], "key1")
	f.Add(make([]byte, trailerSize), "")

	f.Fuzz(func(_ *testing.T, raw []byte, key string) {
		p, err := parsePage(binary.LittleEndian.AppendUint32(slices.Clone(raw), shortHash(raw)))
		if err != nil {
			return
		}
		_, _, _ = p.search(key)
		_, _ = p.endsBefore(key)
		_, _ = p.childOf(key)
		for i := range p.count {
			_, _, _ = p.entry(i)
			_, _ = p.record(i)
			_, _, _ = p.child(i)
		}
	})
}
