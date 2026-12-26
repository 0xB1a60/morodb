package compression

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/minio/minlz"
	"github.com/stretchr/testify/require"
)

// Compress picks one of them by the size of the value
var compressors = map[string]func([]byte) (*ReusableBytes, error){
	"MinLZ": minLZCompress,
	"S2":    s2Compress,
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()

	b := make([]byte, n)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return b
}

func compressible(n int) []byte {
	return []byte(strings.Repeat("morodb compresses repetitive content very well. ", n/48+1))[:n]
}

func TestCompressDecompress_RoundTrip(t *testing.T) {
	t.Parallel()

	sizes := []int{1, 2, 100, 255, 256, 257, 1_023, 1_024, 4_096, 65_535, 100_000, 300_000, 1 << 20}

	for name, compress := range compressors {
		for _, size := range sizes {
			for kind, gen := range map[string]func(int) []byte{
				"compressible": compressible,
				"random":       func(n int) []byte { return randomBytes(t, n) },
			} {
				t.Run(fmt.Sprintf("%s/%d/%s", name, size, kind), func(t *testing.T) {
					input := gen(size)
					original := bytes.Clone(input)

					compressed, err := compress(input)
					require.NoError(t, err)
					require.NotNil(t, compressed)
					require.Equal(t, original, input, "input must not be modified")

					decompressed, err := Decompress(bytes.Clone(compressed.B))
					require.NoError(t, err)
					require.True(t, bytes.Equal(original, decompressed.B), "round trip mismatch")
				})
			}
		}
	}
}

func TestCompressDecompress_EmptyInput(t *testing.T) {
	t.Parallel()

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress([]byte{})
			require.NoError(t, err)

			decompressed, err := Decompress(bytes.Clone(compressed.B))
			require.NoError(t, err)
			require.Empty(t, decompressed.B)
		})
	}
}

func TestCompressDecompress_NilInput(t *testing.T) {
	t.Parallel()

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(nil)
			require.NoError(t, err)

			decompressed, err := Decompress(bytes.Clone(compressed.B))
			require.NoError(t, err)
			require.Empty(t, decompressed.B)
		})
	}
}

func TestCompress_ShrinksCompressibleData(t *testing.T) {
	t.Parallel()

	input := compressible(200_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(input)
			require.NoError(t, err)

			require.Less(t, len(compressed.B), len(input)/4)
		})
	}
}

func TestCompress_IsDeterministic(t *testing.T) {
	t.Parallel()

	input := compressible(50_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			a, err := compress(input)
			require.NoError(t, err)
			aCopy := bytes.Clone(a.B)

			b, err := compress(input)
			require.NoError(t, err)

			require.Equal(t, aCopy, b.B)
		})
	}
}

func TestCompress_ResultDoesNotAliasInput(t *testing.T) {
	t.Parallel()

	input := compressible(10_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(input)
			require.NoError(t, err)
			snapshot := bytes.Clone(compressed.B)

			for i := range input {
				input[i] ^= 0xff
			}
			defer func() {
				for i := range input {
					input[i] ^= 0xff
				}
			}()

			require.Equal(t, snapshot, compressed.B)
		})
	}
}

func TestDecompress_NotCompressedPanics(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { _, _ = Decompress(nil) })
	require.Panics(t, func() { _, _ = Decompress([]byte{}) })
	require.Panics(t, func() { _, _ = Decompress([]byte(`{"k":"v"}`)) })
}

func TestDecompress_InvalidData(t *testing.T) {
	t.Parallel()

	for name, data := range map[string][]byte{
		"garbage":     randomBytes(t, 512),
		"single byte": {0xff},
		"all ones":    bytes.Repeat([]byte{0xff}, 64),
		"plain text":  []byte("this was never compressed"),
		"huge length": {0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	} {
		t.Run(name, func(t *testing.T) {
			var res *ReusableBytes
			var err error
			require.NotPanics(t, func() { res, err = Decompress(data) })

			require.Error(t, err)
			require.Nil(t, res)
		})
	}
}

func TestIsCompressed_NoValue(t *testing.T) {
	t.Parallel()

	require.False(t, IsCompressed(nil))
	require.False(t, IsCompressed([]byte{}))
}

func TestShouldCompress(t *testing.T) {
	t.Parallel()

	require.False(t, ShouldCompress(nil))
	require.False(t, ShouldCompress(make([]byte, 1_023)))
	require.True(t, ShouldCompress(make([]byte, 1_024)))
}

func TestCompress_TooSmallPanics(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { _, _ = Compress(nil) })
	require.Panics(t, func() { _, _ = Compress(make([]byte, 1_023)) })
}

// the type is not stored, so the first byte has to tell a compressed value for every size
func TestIsCompressed(t *testing.T) {
	t.Parallel()

	sizes := []int{
		2, 123, 1_023, // not compressed
		1_024, 65_535, 1 << 20, minlz.MaxBlockSize, // MinLZ
		minlz.MaxBlockSize + 1, minlz.MaxBlockSize + 123, 12 << 20, 16 << 20, // S2
	}

	for _, size := range sizes {
		for kind, value := range map[string][]byte{
			"compressible": compressible(size),
			"random":       randomBytes(t, size),
		} {
			t.Run(fmt.Sprintf("%d/%s", size, kind), func(t *testing.T) {
				value[0] = '{'

				require.False(t, IsCompressed(value))

				if !ShouldCompress(value) {
					return
				}

				compressed, err := Compress(value)
				require.NoError(t, err)
				require.True(t, IsCompressed(compressed.B))
				require.Equal(t, size <= minlz.MaxBlockSize, compressed.B[0] == 0, "MinLZ starts with 0")

				decompressed, err := Decompress(compressed.B)
				require.NoError(t, err)
				require.True(t, bytes.Equal(value, decompressed.B))
			})
		}
	}
}

func TestDecompress_TruncatedCompressibleData(t *testing.T) {
	t.Parallel()

	input := compressible(50_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(input)
			require.NoError(t, err)

			for _, cut := range []int{len(compressed.B) - 1, len(compressed.B) / 2, 3} {
				res, err := Decompress(bytes.Clone(compressed.B[:cut]))

				require.Error(t, err, "cut at %d of %d", cut, len(compressed.B))
				require.Nil(t, res)
			}
		})
	}
}

func TestDecompress_CorruptedData(t *testing.T) {
	t.Parallel()

	input := compressible(50_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(input)
			require.NoError(t, err)

			corrupted := bytes.Clone(compressed.B)
			for i := len(corrupted) / 2; i < len(corrupted); i++ {
				corrupted[i] ^= 0xa5
			}

			var res *ReusableBytes
			require.NotPanics(t, func() { res, err = Decompress(corrupted) })

			// either the corruption is detected, or the data must at least differ from the input
			if err == nil {
				require.False(t, bytes.Equal(input, res.B))
			}
		})
	}
}

func TestDecompress_DoesNotModifyInput(t *testing.T) {
	t.Parallel()

	input := compressible(30_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(input)
			require.NoError(t, err)
			data := bytes.Clone(compressed.B)
			snapshot := bytes.Clone(data)

			_, err = Decompress(data)
			require.NoError(t, err)

			require.Equal(t, snapshot, data)
		})
	}
}

func TestReusableBytes_Reuse(t *testing.T) {
	t.Parallel()

	rb := &ReusableBytes{B: make([]byte, 100, 4096)}

	require.NotPanics(t, rb.Reuse)
	require.Empty(t, rb.B, "reuse resets the length")
	require.GreaterOrEqual(t, cap(rb.B), 4096)
}

func TestReuse_AcceptsAnySlice(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		Reuse(nil)
		Reuse([]byte{})
		Reuse(make([]byte, 10))
		Reuse(make([]byte, 300_000)) // bigger than the biggest pooled buffer
	})

	var empty ReusableBytes
	require.NotPanics(t, empty.Reuse)
}

func TestReuse_DoesNotBreakSubsequentOperations(t *testing.T) {
	t.Parallel()

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			for i := range 200 {
				input := compressible(1_024 + i*997)

				compressed, err := compress(input)
				require.NoError(t, err)

				decompressed, err := Decompress(bytes.Clone(compressed.B))
				require.NoError(t, err)
				require.True(t, bytes.Equal(input, decompressed.B), "iteration %d", i)

				decompressed.Reuse()
				compressed.Reuse()
			}
		})
	}
}

func TestReuse_RecycledBuffersDoNotLeakOldContent(t *testing.T) {
	t.Parallel()

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			big := compressible(100_000)
			c, err := compress(big)
			require.NoError(t, err)
			d, err := Decompress(bytes.Clone(c.B))
			require.NoError(t, err)
			c.Reuse()
			d.Reuse()

			small := []byte(strings.Repeat("tiny ", 300))
			c, err = compress(small)
			require.NoError(t, err)
			d, err = Decompress(bytes.Clone(c.B))
			require.NoError(t, err)

			require.Equal(t, small, d.B)
		})
	}
}

func TestReuse_ReusedDecompressResultsAreIndependent(t *testing.T) {
	t.Parallel()

	a := compressible(5_000)
	b := randomBytes(t, 5_000)

	ca, err := minLZCompress(a)
	require.NoError(t, err)
	cb, err := minLZCompress(b)
	require.NoError(t, err)

	da, err := Decompress(bytes.Clone(ca.B))
	require.NoError(t, err)
	db, err := Decompress(bytes.Clone(cb.B))
	require.NoError(t, err)

	require.True(t, bytes.Equal(a, da.B))
	require.True(t, bytes.Equal(b, db.B))
}

func TestCompressDecompress_Concurrent(t *testing.T) {
	t.Parallel()

	var wg sync.WaitGroup
	for g := range 32 {
		wg.Go(func() {

			compress := minLZCompress
			if g%2 == 0 {
				compress = s2Compress
			}

			for i := range 30 {
				input := compressible(1_024 + g*131 + i*1_777)

				compressed, err := compress(input)
				if !assertNoErr(t, err) {
					return
				}
				decompressed, err := Decompress(bytes.Clone(compressed.B))
				if !assertNoErr(t, err) {
					return
				}
				if !bytes.Equal(input, decompressed.B) {
					t.Errorf("goroutine %d iteration %d: round trip mismatch", g, i)
					return
				}
				compressed.Reuse()
				decompressed.Reuse()
			}
		})
	}
	wg.Wait()
}

func assertNoErr(t *testing.T, err error) bool {
	t.Helper()
	if err != nil {
		t.Errorf("unexpected error: %v", err)
		return false
	}
	return true
}

func TestCompress_MaxEncodedLenIsNeverExceeded(t *testing.T) {
	t.Parallel()

	// incompressible data must not blow up beyond a sane bound
	input := randomBytes(t, 100_000)

	for name, compress := range compressors {
		t.Run(name, func(t *testing.T) {
			compressed, err := compress(input)
			require.NoError(t, err)

			require.LessOrEqual(t, len(compressed.B), len(input)+len(input)/10+64)
		})
	}
}
