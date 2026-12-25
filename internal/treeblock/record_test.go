package treeblock

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/compression"
)

func TestRecord_RoundTrip(t *testing.T) {
	t.Parallel()

	refs := []valueRef{
		{},
		{offset: 100, size: 512, hash: 1},
		{offset: 1 << 40, size: 1 << 30, hash: math.MaxUint32},
		{offset: math.MaxInt64, size: math.MaxUint64, hash: 0xdeadbeef},
	}
	for _, version := range []uint64{0, 1, 127, 128, 1 << 32, math.MaxUint64} {
		for _, compressionType := range []compression.Type{compression.None, compression.MinLZ, compression.S2, typeZstd, typeZstdDictionary} {
			for _, expiresAt := range []*int64{nil, new(int64(0)), new(int64(-1)), new(int64(1_800_000_000)), new(int64(math.MaxInt64)), new(int64(math.MinInt64))} {
				want := record{version: version, compression: compressionType}
				if expiresAt != nil {
					want.hasExpiration = true
					want.expiresAt = *expiresAt
				}

				for _, value := range [][]byte{{}, {0}, []byte("value"), bytes.Repeat([]byte{0xff}, apartValueSize-1)} {
					want.value = value
					got, err := parseRecord(appendRecord(nil, want, 99), 99)
					require.NoError(t, err)
					require.Equal(t, want, got)
				}

				want.value = nil
				want.apart = true
				for _, ref := range refs {
					want.ref = ref
					for _, base := range []uint64{0, ref.offset / 2, ref.offset} {
						got, err := parseRecord(appendRecord(nil, want, base), base)
						require.NoError(t, err)
						require.Equal(t, want, got)
					}
				}
			}
		}
	}
}

func TestRecord_AppendKeepsWhatIsThere(t *testing.T) {
	t.Parallel()

	got := appendRecord([]byte("before"), record{version: 1, value: []byte("v")}, 0)
	require.Equal(t, "before\x00\x01v", string(got))
}

// TestRecord_Encoding pins the bytes, blocks which are already written have to stay readable
func TestRecord_Encoding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		rec  record
		want []byte
	}{
		{name: "empty", rec: record{}, want: []byte{0, 0}},
		{name: "value", rec: record{version: 300, value: []byte("ab")}, want: []byte{0, 0xac, 0x02, 'a', 'b'}},
		{name: "compressed", rec: record{version: 1, compression: compression.S2, value: []byte("a")}, want: []byte{2, 1, 'a'}},
		{name: "expires", rec: record{version: 1, hasExpiration: true, expiresAt: -1, value: []byte("a")}, want: []byte{0x80, 1, 1, 'a'}},
		{
			name: "apart",
			rec:  record{version: 1, compression: compression.MinLZ, apart: true, ref: valueRef{offset: 105, size: 600, hash: 0x04030201}},
			want: []byte{0x41, 1, 5, 0xd8, 0x04, 1, 2, 3, 4},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, appendRecord(nil, tt.rec, 100))
		})
	}
}

func TestRecord_ParseRejects(t *testing.T) {
	t.Parallel()

	endless := bytes.Repeat([]byte{0xff}, 11)
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{name: "empty", raw: nil, want: "record is empty"},
		{name: "unknown compression", raw: []byte{5, 1}, want: "unknown compression"},
		{name: "unknown compression with flags", raw: []byte{0xff, 1}, want: "unknown compression"},
		{name: "no version", raw: []byte{0}, want: "invalid version"},
		{name: "endless version", raw: append([]byte{0}, endless...), want: "invalid version"},
		{name: "no expiration", raw: []byte{0x80, 1}, want: "invalid expiration"},
		{name: "endless expiration", raw: append([]byte{0x80, 1}, endless...), want: "invalid expiration"},
		{name: "no offset", raw: []byte{0x40, 1}, want: "invalid offset"},
		{name: "no size", raw: []byte{0x40, 1, 1}, want: "invalid size"},
		{name: "endless size", raw: append([]byte{0x40, 1, 1}, endless...), want: "invalid size"},
		{name: "no hash", raw: []byte{0x40, 1, 1, 1}, want: "invalid value hash"},
		{name: "short hash", raw: []byte{0x40, 1, 1, 1, 0, 0, 0}, want: "invalid value hash"},
		{name: "long hash", raw: []byte{0x40, 1, 1, 1, 0, 0, 0, 0, 0}, want: "invalid value hash"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseRecord(tt.raw, 0)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestRecord_Expired(t *testing.T) {
	t.Parallel()

	at := time.Unix(1_000, 0)
	rec := record{hasExpiration: true, expiresAt: 1_000}
	require.False(t, rec.expired(at.Add(-time.Second)))
	// the same moment is not after it
	require.False(t, rec.expired(at))
	require.True(t, rec.expired(at.Add(time.Nanosecond)))
	require.True(t, rec.expired(at.Add(time.Hour)))

	require.False(t, record{}.expired(at))
	require.False(t, record{expiresAt: 1}.expired(at))
	require.True(t, record{hasExpiration: true, expiresAt: -5}.expired(time.Unix(0, 0)))
}

func TestRecord_KeyVersioned(t *testing.T) {
	t.Parallel()

	require.Equal(t, block.KeyVersioned{Key: "k", Version: 5}, record{version: 5, expiresAt: 7}.keyVersioned("k"))
	require.Equal(t, block.KeyVersioned{Key: "k", Version: 5, ExpiresAt: new("-7")},
		record{version: 5, hasExpiration: true, expiresAt: -7}.keyVersioned("k"))
	require.Equal(t, block.KeyVersioned{Key: "k", ExpiresAt: new("0")}, record{hasExpiration: true}.keyVersioned("k"))
}

func TestRecord_KV(t *testing.T) {
	t.Parallel()

	plain := bytes.Repeat([]byte("some value "), 200)
	for _, compressionType := range []compression.Type{compression.None, compression.MinLZ, compression.S2} {
		t.Run(compressionType.String(), func(t *testing.T) {
			stored := slices.Clone(plain)
			if compressionType != compression.None {
				compressed, err := compression.Compress(plain, compressionType)
				require.NoError(t, err)
				stored = slices.Clone(compressed.B)
			}
			rec := record{version: 3, compression: compressionType, hasExpiration: true, expiresAt: 9, value: stored}
			kv, err := rec.kv("key", nil)
			require.NoError(t, err)

			// the stored value is in a page, whose memory is reused
			clear(stored)
			require.Equal(t, block.KV{Key: "key", Value: plain, Version: 3, ExpiresAt: new("9")}, kv)
		})
	}

	for _, compressionType := range []compression.Type{compression.MinLZ, compression.S2} {
		_, err := record{compression: compressionType, value: []byte("not compressed")}.kv("broken", nil)
		require.ErrorContains(t, err, "decompressing value of key broken")
	}
}

func TestValueRef_Verify(t *testing.T) {
	t.Parallel()

	ref := valueRef{offset: 77, hash: shortHash([]byte("value"))}
	require.NoError(t, ref.verify([]byte("value")))
	require.ErrorContains(t, ref.verify([]byte("valuE")), "offset 77")
	require.Error(t, ref.verify(nil))
}

func TestChild_RoundTrip(t *testing.T) {
	t.Parallel()

	children := []child{
		{key: "", offset: 1_000, size: 1},
		{key: "b", offset: 1_001, size: 4_096},
		{key: "c", offset: 1 << 45, size: math.MaxUint32},
	}
	var b pageBuilder
	for _, c := range children {
		b.add(c.key, appendChild(nil, c, children[0].offset))
	}
	raw, err := b.appendPage(nil, children[0].offset)
	require.NoError(t, err)
	p := mustParsePage(t, raw)
	for i, c := range children {
		offset, size, err := p.child(i)
		require.NoError(t, err)
		require.Equal(t, c.offset, offset)
		require.Equal(t, c.size, size)
	}

	for i, body := range [][]byte{nil, {1}, bytes.Repeat([]byte{0xff}, 11)} {
		t.Run(fmt.Sprintf("invalid %d", i), func(t *testing.T) {
			var b pageBuilder
			b.add("a", body)
			raw, err := b.appendPage(nil, 0)
			require.NoError(t, err)
			p := mustParsePage(t, raw)
			_, _, err = p.child(0)
			require.ErrorContains(t, err, "parsing child 0")
		})
	}
}

func TestParseRange(t *testing.T) {
	t.Parallel()

	raw := binary.AppendUvarint(binary.AppendUvarint(nil, math.MaxUint64), 300)
	offset, size, rest, err := parseRange(append(raw, 'x'))
	require.NoError(t, err)
	require.Equal(t, uint64(math.MaxUint64), offset)
	require.Equal(t, uint64(300), size)
	require.Equal(t, []byte("x"), rest)
}
