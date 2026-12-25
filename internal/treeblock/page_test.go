package treeblock

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// buildPage returns the encoded page of the keys, which must be in order. The body of a key is the key with a suffix
func buildPage(t *testing.T, base uint64, keys ...string) []byte {
	t.Helper()

	var b pageBuilder
	for _, key := range keys {
		b.add(key, []byte(key+"-body"))
	}
	raw, err := b.appendPage(nil, base)
	require.NoError(t, err)
	return raw
}

func mustParsePage(t *testing.T, raw []byte) page {
	t.Helper()

	p, err := parsePage(raw)
	require.NoError(t, err)
	return p
}

// rehash fixes the hash of a changed page
func rehash(raw []byte) []byte {
	hashed := raw[:len(raw)-4]
	return binary.LittleEndian.AppendUint32(slices.Clone(hashed), shortHash(hashed))
}

func TestPage_RoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		keys   []string
		prefix string
	}{
		{name: "one key", keys: []string{"key"}, prefix: "key"},
		{name: "empty key", keys: []string{""}, prefix: ""},
		{name: "empty key first", keys: []string{"", "a", "b"}, prefix: ""},
		{name: "nothing in common", keys: []string{"a", "b", "c"}, prefix: ""},
		{name: "shared prefix", keys: []string{"user/1", "user/2", "user/30"}, prefix: "user/"},
		{name: "first key is the prefix", keys: []string{"user", "user/1", "user/2"}, prefix: "user"},
		{name: "prefix shrinks with the last key", keys: []string{"aaaa1", "aaaa2", "aab"}, prefix: "aa"},
		{name: "zero bytes", keys: []string{"\x00", "\x00\x00", "\x00\x01"}, prefix: "\x00"},
		{name: "high bytes", keys: []string{"\x7f", "\x80", "\xff", "\xff\xff"}, prefix: ""},
		{name: "not ASCII", keys: []string{"ключ1", "ключ2"}, prefix: "ключ"},
		{name: "prefix splits a character", keys: []string{"а", "б"}, prefix: "\xd0"},
		// the length of the rest of the key takes two bytes from 128 on
		{name: "long rest", keys: []string{"a", "a" + strings.Repeat("b", 127), "a" + strings.Repeat("b", 128)}, prefix: "a"},
		{name: "longest key", keys: []string{strings.Repeat("k", 10_240)}, prefix: strings.Repeat("k", 10_240)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := mustParsePage(t, buildPage(t, 42, tt.keys...))
			require.Equal(t, tt.prefix, string(p.prefix))
			require.Equal(t, uint64(42), p.base)
			require.Equal(t, len(tt.keys), p.count)

			for i, key := range tt.keys {
				suffix, body, err := p.entry(i)
				require.NoError(t, err)
				require.Equal(t, key, p.key(suffix))
				require.Equal(t, key+"-body", string(body))

				position, same, err := p.search(key)
				require.NoError(t, err)
				require.True(t, same)
				require.Equal(t, i, position)
			}
		})
	}
}

func TestPage_EmptyBodies(t *testing.T) {
	t.Parallel()

	var b pageBuilder
	b.add("a", nil)
	b.add("b", nil)
	raw, err := b.appendPage(nil, 0)
	require.NoError(t, err)

	p := mustParsePage(t, raw)
	for i := range 2 {
		_, body, err := p.entry(i)
		require.NoError(t, err)
		require.Empty(t, body)
	}
}

func TestPage_KeyIsACopy(t *testing.T) {
	t.Parallel()

	raw := buildPage(t, 0, "user/1", "user/2")
	p := mustParsePage(t, raw)
	suffix, _, err := p.entry(1)
	require.NoError(t, err)
	key := p.key(suffix)

	// the memory of a page is reused for another one
	clear(raw)
	require.Equal(t, "user/2", key)
}

func TestPage_Search(t *testing.T) {
	t.Parallel()

	p := mustParsePage(t, buildPage(t, 0, "user/b", "user/d", "user/dd", "user/f"))
	tests := []struct {
		key        string
		position   int
		same       bool
		endsBefore bool
	}{
		{key: "", position: 0},
		{key: "a", position: 0},
		// a part of the prefix is before every key
		{key: "user", position: 0},
		{key: "user/", position: 0},
		{key: "user.", position: 0},
		{key: "user/a", position: 0},
		{key: "user/b", position: 0, same: true},
		{key: "user/b\x00", position: 1},
		{key: "user/c", position: 1},
		{key: "user/d", position: 1, same: true},
		{key: "user/d\x00", position: 2},
		{key: "user/dd", position: 2, same: true},
		{key: "user/de", position: 3},
		{key: "user/f", position: 3, same: true},
		{key: "user/f\x00", position: 4, endsBefore: true},
		{key: "user/g", position: 4, endsBefore: true},
		{key: "user0", position: 4, endsBefore: true},
		{key: "v", position: 4, endsBefore: true},
		{key: "\xff", position: 4, endsBefore: true},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.key), func(t *testing.T) {
			position, same, err := p.search(tt.key)
			require.NoError(t, err)
			require.Equal(t, tt.position, position)
			require.Equal(t, tt.same, same)

			endsBefore, err := p.endsBefore(tt.key)
			require.NoError(t, err)
			require.Equal(t, tt.endsBefore, endsBefore)
		})
	}
}

// TestPage_SearchRandom compares with the search of the standard library
func TestPage_SearchRandom(t *testing.T) {
	t.Parallel()

	for seed := range uint64(200) {
		random := rand.New(rand.NewPCG(seed, 1))
		// a small alphabet makes keys that are prefixes of each other
		newKey := func() string {
			key := make([]byte, random.IntN(6))
			for i := range key {
				key[i] = "ab\x00\xff"[random.IntN(4)]
			}
			return string(key)
		}
		prefix := strings.Repeat("p", random.IntN(3))

		unique := make(map[string]struct{})
		for range 1 + random.IntN(60) {
			unique[prefix+newKey()] = struct{}{}
		}
		keys := make([]string, 0, len(unique))
		for key := range unique {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		p := mustParsePage(t, buildPage(t, 0, keys...))

		for range 200 {
			key := newKey()
			if random.IntN(4) != 0 {
				key = prefix + key
			}
			want, wantSame := slices.BinarySearch(keys, key)
			position, same, err := p.search(key)
			require.NoError(t, err)
			require.Equal(t, want, position, "seed %d, key %q of %q", seed, key, keys)
			require.Equal(t, wantSame, same, "seed %d, key %q of %q", seed, key, keys)

			endsBefore, err := p.endsBefore(key)
			require.NoError(t, err)
			require.Equal(t, keys[len(keys)-1] < key, endsBefore, "seed %d, key %q of %q", seed, key, keys)
		}
	}
}

func TestPage_ChildOf(t *testing.T) {
	t.Parallel()

	// the first key is empty, as in every inner page on the left side
	p := mustParsePage(t, buildPage(t, 0, "", "d", "h"))
	for key, want := range map[string]int{"": 0, "a": 0, "czzz": 0, "d": 1, "d\x00": 1, "g": 1, "h": 2, "z": 2} {
		got, err := p.childOf(key)
		require.NoError(t, err)
		require.Equal(t, want, got, "key %q", key)
	}

	// a key before all of an inner page still leads to a child
	p = mustParsePage(t, buildPage(t, 0, "d", "h"))
	got, err := p.childOf("a")
	require.NoError(t, err)
	require.Zero(t, got)
}

func TestPage_ParseRejects(t *testing.T) {
	t.Parallel()

	valid := buildPage(t, 7, "key1", "key2", "key3")
	change := func(fn func(trailer []byte)) []byte {
		raw := slices.Clone(valid)
		fn(raw[len(raw)-trailerSize:])
		return rehash(raw)
	}

	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{name: "nil", raw: nil, want: "too small"},
		{name: "shorter than the trailer", raw: valid[:trailerSize-1], want: "too small"},
		{name: "cut", raw: valid[:len(valid)-1], want: "checksum mismatch"},
		{name: "longer", raw: append(slices.Clone(valid), 0), want: "checksum mismatch"},
		{name: "zeros", raw: make([]byte, pageSize), want: "checksum mismatch"},
		{name: "no keys", raw: change(func(b []byte) { binary.LittleEndian.PutUint16(b[10:], 0) }), want: "invalid page"},
		{name: "more keys than fit", raw: change(func(b []byte) { binary.LittleEndian.PutUint16(b[10:], math.MaxUint16) }), want: "invalid page"},
		{name: "prefix longer than the page", raw: change(func(b []byte) { binary.LittleEndian.PutUint16(b[8:], math.MaxUint16) }), want: "invalid page"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parsePage(tt.raw)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// TestPage_EveryBitIsChecked flips every bit of a page
func TestPage_EveryBitIsChecked(t *testing.T) {
	t.Parallel()

	raw := buildPage(t, 7, "key1", "key2", "key3")
	for i := range raw {
		for bit := range 8 {
			raw[i] ^= 1 << bit
			_, err := parsePage(raw)
			require.Error(t, err, "byte %d, bit %d", i, bit)
			raw[i] ^= 1 << bit
		}
	}
	_, err := parsePage(raw)
	require.NoError(t, err)
}

func TestPage_InvalidEntries(t *testing.T) {
	t.Parallel()

	valid := buildPage(t, 0, "a", "b", "c")
	slotsStart := len(valid) - trailerSize - 3*slotSize
	slot := func(i int, offset uint16) func(raw []byte) {
		return func(raw []byte) { binary.LittleEndian.PutUint16(raw[slotsStart+i*slotSize:], offset) }
	}

	tests := []struct {
		name   string
		change func(raw []byte)
		entry  int
		want   string
	}{
		{name: "ends before its start", change: slot(1, 0), entry: 0, want: "invalid entry"},
		{name: "starts after the entries", change: slot(2, uint16(slotsStart)), entry: 2, want: "invalid entry"},
		{name: "ends after the entries", change: slot(1, math.MaxUint16), entry: 0, want: "invalid entry"},
		{name: "key is longer than the entry", change: func(raw []byte) { raw[0] = 0x7f }, entry: 0, want: "invalid key"},
		{name: "length of the key does not end", change: func(raw []byte) {
			for i := range int(binary.LittleEndian.Uint16(raw[slotsStart+slotSize:])) {
				raw[i] = 0xff
			}
		}, entry: 0, want: "invalid key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := slices.Clone(valid)
			tt.change(raw)
			p := mustParsePage(t, rehash(raw))

			_, _, err := p.entry(tt.entry)
			require.ErrorContains(t, err, tt.want)
			_, err = p.record(tt.entry)
			require.Error(t, err)
			_, _, err = p.child(tt.entry)
			require.Error(t, err)

			// either not reached by the search, or an error
			failed := false
			for _, key := range []string{"", "a", "b", "c", "d"} {
				_, _, searchErr := p.search(key)
				_, childErr := p.childOf(key)
				require.Equal(t, searchErr != nil, childErr != nil)
				failed = failed || searchErr != nil
			}
			require.True(t, failed)
		})
	}

	raw := slices.Clone(valid)
	slot(2, uint16(slotsStart))(raw)
	p := mustParsePage(t, rehash(raw))
	_, err := p.endsBefore("z")
	require.Error(t, err)
}

// TestPageBuilder_FitsIsExact adds as many keys as fit, the page must be neither larger than allowed nor have space for
// one more. The size is computed before encoding, with the longest length of a key for all of them
func TestPageBuilder_FitsIsExact(t *testing.T) {
	t.Parallel()

	for seed := range uint64(300) {
		random := rand.New(rand.NewPCG(seed, 2))
		maxRest, maxBody := 1+random.IntN(300), 1+random.IntN(600)
		prefix := strings.Repeat("p", random.IntN(200))

		var b pageBuilder
		for i := 0; ; i++ {
			key := fmt.Sprintf("%s%06d%s", prefix, i, strings.Repeat("x", random.IntN(maxRest)))
			body := bytes.Repeat([]byte("b"), random.IntN(maxBody))
			computed := b.size(b.prefixWith(key), b.count()+1, b.keysLen+len(key), max(b.longest, len(key)), len(b.bodies)+len(body))
			fits := b.fits(key, len(body))
			require.Equal(t, computed <= pageSize, fits)
			if b.count() != 0 && !fits {
				break
			}

			b.add(key, body)
			raw, err := b.appendPage(nil, 0)
			require.NoError(t, err)
			require.LessOrEqual(t, len(raw), computed)
			// a byte for every key at most
			require.LessOrEqual(t, computed-len(raw), b.count())
		}

		raw, err := b.appendPage(nil, 0)
		require.NoError(t, err)
		require.LessOrEqual(t, len(raw), pageSize)
	}
}

func TestPageBuilder_ResetAndAppend(t *testing.T) {
	t.Parallel()

	var b pageBuilder
	b.add("long prefix/1", []byte("1"))
	b.add("long prefix/2", []byte("2"))
	first, err := b.appendPage(nil, 1)
	require.NoError(t, err)

	b.reset()
	require.Zero(t, b.count())
	b.add("other", []byte("3"))
	both, err := b.appendPage(slices.Clone(first), 2)
	require.NoError(t, err)

	// a page is encoded the same no matter what is before it, and nothing is left from the previous one
	require.Equal(t, first, both[:len(first)])
	var fresh pageBuilder
	fresh.add("other", []byte("3"))
	want, err := fresh.appendPage(nil, 2)
	require.NoError(t, err)
	require.Equal(t, want, both[len(first):])
}

func TestPageBuilder_TooLarge(t *testing.T) {
	t.Parallel()

	// an offset in the page has 2 bytes
	var b pageBuilder
	b.add(strings.Repeat("k", math.MaxUint16), nil)
	_, err := b.appendPage(nil, 0)
	require.NoError(t, err)

	b = pageBuilder{}
	b.add(strings.Repeat("k", math.MaxUint16+1), nil)
	_, err = b.appendPage(nil, 0)
	require.ErrorContains(t, err, "page is too large")
}

func TestCommonPrefix(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"", "a", 0}, {"a", "b", 0}, {"a", "a", 1}, {"a", "ab", 1}, {"abc", "abd", 2}, {"\x00", "\x00\x00", 1},
	} {
		require.Equal(t, tt.want, commonPrefix(tt.a, tt.b))
		require.Equal(t, tt.want, commonPrefix(tt.b, tt.a))
	}
}

func TestSeparator(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ a, b, want string }{
		{"", "a", "a"},
		{"a", "b", "b"},
		{"a", "a\x00", "a\x00"},
		{"abc", "abd", "abd"},
		{"abc", "b-long-key", "b"},
		{"user/1999", "user/2000", "user/2"},
		{"a", "aaaa", "aa"},
	} {
		require.Equal(t, tt.want, separator(tt.a, tt.b))
	}

	random := rand.New(rand.NewPCG(1, 3))
	newKey := func() string {
		key := make([]byte, random.IntN(5))
		for i := range key {
			key[i] = "ab\x00"[random.IntN(3)]
		}
		return string(key)
	}
	for range 20_000 {
		a, b := newKey(), newKey()
		if a == b {
			continue
		}
		a, b = min(a, b), max(a, b)
		s := separator(a, b)
		require.Less(t, a, s)
		require.LessOrEqual(t, s, b)
		// no shorter one is after a
		require.LessOrEqual(t, s[:len(s)-1], a)
	}
}
