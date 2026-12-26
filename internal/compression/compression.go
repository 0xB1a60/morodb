package compression

import (
	"log"
	"runtime"

	"github.com/minio/minlz"
)

// ShouldCompress reports whether the value is big enough to be compressed
func ShouldCompress(value []byte) bool {
	const minSizeToCompress = 1_024
	return len(value) >= minSizeToCompress
}

// Compress compresses the value with MinLZ, or with S2 when it is bigger than the MinLZ maximum block size
func Compress(value []byte) (*ReusableBytes, error) {
	if !ShouldCompress(value) {
		log.Panic("BUG: compress on a value which is too small is not supported")
	}

	if len(value) <= minlz.MaxBlockSize {
		return minLZCompress(value)
	}
	return s2Compress(value)
}

// IsCompressed reports whether a stored value is compressed, which its first byte tells:
//   - an uncompressed value is a JSON object, so it starts with '{' (see json.IsValid)
//   - MinLZ starts with 0
//   - S2 starts with the varint length of the value, its first byte is at least 0x80 for a length of 128 or more.
//     A value of 123 bytes would start with '{', so S2 must only be used for the sizes Compress picks it for
//
// A deleted key has no value, which is not compressed.
func IsCompressed(value []byte) bool {
	return len(value) != 0 && value[0] != '{'
}

func Decompress(value []byte) (*ReusableBytes, error) {
	if len(value) == 0 {
		log.Panic("BUG: decompress on an empty value is not supported")
	}

	firstByte := value[0]
	if firstByte == '{' {
		log.Panic("BUG: decompress on a value which is not compressed is not supported")
	}

	if firstByte == 0 {
		return minLZDecompress(value)
	}
	return s2Decompress(value)
}

var (
	pool leveledBytePool

	// Compression/decompression operations are CPU-bound, and they might allocate large amounts of memory
	// Limit the number of concurrent goroutines, in order to limit memory usage under high load
	// without sacrificing the performance
	concurrencyLimiterCh = make(chan struct{}, runtime.GOMAXPROCS(-1))
)

type ReusableBytes struct {
	B []byte
}

func (rb *ReusableBytes) Reuse() {
	pool.put(rb)
}

func Reuse(val []byte) {
	pool.put(&ReusableBytes{
		B: val,
	})
}
