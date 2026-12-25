package treeblock

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/minio/minlz"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/compression"
)

var allCompressions = []Compression{
	CompressionKeep, CompressionNone, CompressionMinLZ, CompressionS2, CompressionZstd, CompressionZstdDictionary,
}

// jsonValue returns a value of the size which has its field names in common with the others, but not its content
func jsonValue(size int, seed uint64) []byte {
	random := rand.New(rand.NewPCG(seed, 30))
	var b bytes.Buffer
	for b.Len() < size {
		fmt.Fprintf(&b, `{"identifier":"%016x","customer":"user %d","score":%d,"is_active":%t},`,
			random.Uint64(), random.IntN(10_000), random.IntN(100), random.IntN(2) == 0)
	}
	return b.Bytes()[:size]
}

// jsonDictionary returns a dictionary for the values of jsonValue, another variant has other field names
func jsonDictionary(t testing.TB, variant int) *dictionary {
	t.Helper()

	var values [][]byte
	size := 0
	for i := range uint64(300) {
		value := jsonValue(500, 1_000_000+i)
		if variant != 0 {
			value = bytes.ReplaceAll(value, []byte("identifier"), fmt.Appendf(nil, "other-%d", variant))
			value = bytes.ReplaceAll(value, []byte("customer"), fmt.Appendf(nil, "name-%d", variant))
		}
		values = append(values, value)
		size += len(value)
	}
	d, err := buildDictionary(values, size)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

// storedType is what a value is expected to be stored as
func storedType(mode Compression, value []byte, hasDictionary bool) compression.Type {
	switch mode {
	case CompressionMinLZ:
		return compression.CalculateType(value)
	case CompressionS2:
		if len(value) >= 1_024 {
			return compression.S2
		}
	case CompressionZstd:
		if len(value) >= minZstdSize {
			return typeZstd
		}
	case CompressionZstdDictionary:
		if hasDictionary && len(value) >= minZstdDictionarySize && len(value) <= maxZstdDictionarySize {
			return typeZstdDictionary
		}
		if len(value) >= minZstdSize {
			return typeZstd
		}
	}
	return compression.None
}

// TestConverter_FromEveryTypeToEveryType converts values of sizes around every limit
func TestConverter_FromEveryTypeToEveryType(t *testing.T) {
	t.Parallel()

	first, second := jsonDictionary(t, 0), jsonDictionary(t, 1)
	sizes := []int{
		0, 1, minZstdDictionarySize - 1, minZstdDictionarySize + 60, minZstdSize - 1, minZstdSize + 60, 1_023, 1_024,
		maxZstdDictionarySize, maxZstdDictionarySize + 1, 200_000,
	}

	for _, target := range []*dictionary{nil, first, second} {
		for _, from := range allCompressions[1:] {
			for _, to := range allCompressions {
				source := &converter{mode: from, dictionary: first}
				destination := &converter{mode: to, dictionary: target}
				for i, size := range sizes {
					name := fmt.Sprintf("%d to %d, size %d, dictionary: %t", from, to, size, target != nil)
					value := jsonValue(size, uint64(i))
					rec, err := source.convert(record{version: 7, hasExpiration: true, expiresAt: 9, value: value}, nil)
					require.NoError(t, err, name)
					require.LessOrEqual(t, len(rec.value), len(value), name)

					converted, err := destination.convert(rec, first)
					require.NoError(t, err, name)
					require.Equal(t, uint64(7), converted.version)
					require.True(t, converted.hasExpiration)
					require.Equal(t, int64(9), converted.expiresAt)

					want := storedType(to, value, target != nil)
					if to == CompressionKeep {
						want = rec.compression
						if rec.compression == typeZstdDictionary && target == nil {
							// its dictionary is gone
							want = storedType(CompressionZstd, value, false)
						}
					}
					require.Equal(t, want, converted.compression, name)

					d := target
					if converted.compression == typeZstdDictionary && target == nil {
						t.Fatalf("%s: no dictionary to read it with", name)
					}
					got, err := decompress(converted.value, converted.compression, d)
					require.NoError(t, err, name)
					require.True(t, bytes.Equal(value, got), name)

					// nothing is left to do
					stored := bytes.Clone(converted.value)
					kept, err := destination.isConverted(converted, d)
					require.NoError(t, err)
					if want != compression.None || to == CompressionKeep || to == CompressionNone {
						require.True(t, kept, name)
					}
					again, err := destination.convert(record{compression: converted.compression, value: stored}, d)
					require.NoError(t, err, name)
					require.True(t, bytes.Equal(stored, again.value), name)
				}
			}
		}
	}
}

// TestConverter_LargestMinLZ is about values which MinLZ does not support, they are stored as S2
func TestConverter_LargestMinLZ(t *testing.T) {
	t.Parallel()

	for _, size := range []int{minlz.MaxBlockSize, minlz.MaxBlockSize + 1} {
		value := bytes.Repeat(jsonValue(1_000, 1), size/1_000+1)[:size]
		for _, from := range allCompressions[1:] {
			rec, err := (&converter{mode: from}).convert(record{value: value}, nil)
			require.NoError(t, err)
			rec, err = (&converter{mode: CompressionMinLZ}).convert(rec, nil)
			require.NoError(t, err)
			require.Equal(t, compression.CalculateType(value), rec.compression)
			got, err := decompress(rec.value, rec.compression, nil)
			require.NoError(t, err)
			require.True(t, bytes.Equal(value, got))
		}
	}
}

func TestConverter_KeepsWhatDoesNotGetSmaller(t *testing.T) {
	t.Parallel()

	random := rand.New(rand.NewPCG(1, 31))
	d := jsonDictionary(t, 0)
	for _, mode := range []Compression{CompressionZstd, CompressionZstdDictionary} {
		c := &converter{mode: mode, dictionary: d}
		for _, size := range []int{100, 1_000, 10_000, 100_000} {
			value := make([]byte, size)
			for i := range value {
				value[i] = byte(random.Uint32())
			}
			rec, err := c.convert(record{value: value}, nil)
			require.NoError(t, err)
			require.Equal(t, compression.None, rec.compression)
			require.True(t, bytes.Equal(value, rec.value))
		}
	}
}

// TestConverter_OnlyDigits has values in which nothing repeats, but which use only a few of the bytes
func TestConverter_OnlyDigits(t *testing.T) {
	t.Parallel()

	random := rand.New(rand.NewPCG(1, 33))
	c := &converter{mode: CompressionZstd}
	for _, size := range []int{minZstdSize, 511, 512, 1_024, 5_000} {
		value := make([]byte, size)
		for i := range value {
			value[i] = byte('0' + random.IntN(10))
		}
		rec, err := c.convert(record{value: value}, nil)
		require.NoError(t, err)
		require.Equal(t, typeZstd, rec.compression, "size %d", size)
		require.Less(t, len(rec.value), size*6/10, "size %d", size)
	}
}

func TestConverter_Errors(t *testing.T) {
	t.Parallel()

	d := jsonDictionary(t, 0)
	broken := []byte("not compressed")
	for _, mode := range allCompressions {
		c := &converter{mode: mode, dictionary: d}
		_, err := c.convert(record{compression: typeZstdDictionary, value: broken}, nil)
		require.ErrorContains(t, err, "block has no dictionary")
	}
	for _, valueType := range []compression.Type{compression.MinLZ, compression.S2, typeZstd} {
		_, err := (&converter{mode: CompressionNone}).convert(record{compression: valueType, value: broken}, nil)
		require.ErrorContains(t, err, "decompressing", "type %d", valueType)
	}
	_, err := (&converter{mode: CompressionMinLZ}).convert(record{compression: compression.S2}, nil)
	require.ErrorContains(t, err, "reading size of value")
	_, err = (&converter{mode: CompressionZstdDictionary, dictionary: d}).convert(record{compression: typeZstd, value: broken}, nil)
	require.ErrorContains(t, err, "reading size of value")
	_, err = (&converter{mode: CompressionNone}).convert(record{compression: typeZstdDictionary + 1, value: broken}, nil)
	require.ErrorContains(t, err, "unknown compression type")
	_, err = (&converter{mode: CompressionZstdDictionary + 1}).convert(record{}, nil)
	require.ErrorContains(t, err, "unknown compression")
}

// TestDecompress_AnyBytes has a value broken in every byte: it fails or returns something, and does not panic
func TestDecompress_AnyBytes(t *testing.T) {
	t.Parallel()

	d := jsonDictionary(t, 0)
	for _, mode := range []Compression{CompressionZstd, CompressionZstdDictionary} {
		rec, err := (&converter{mode: mode, dictionary: d}).convert(record{value: jsonValue(1_500, 1)}, nil)
		require.NoError(t, err)
		for i := range rec.value {
			for _, change := range []byte{0x01, 0x80, 0xff} {
				value := bytes.Clone(rec.value)
				value[i] ^= change
				_, _ = decompress(value, rec.compression, d)
			}
			_, _ = decompress(rec.value[:i], rec.compression, d)
		}
	}
}
