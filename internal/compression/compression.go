package compression

import (
	"log"
	"runtime"
)

type Type uint8

const (
	None  Type = 0
	MinLZ Type = 1
	S2    Type = 2
)

func Compress(value []byte, compressionType Type) (*ReusableBytes, error) {
	switch compressionType {
	case S2:
		return s2Compress(value)
	case MinLZ:
		return minLZCompress(value)
	case None:
		log.Panic("BUG: compress on type of None is not supported")
		return nil, nil // not reachable
	}
	log.Panicf("BUG: unknown compression type: %v", compressionType)
	return nil, nil // not reachable
}

func Decompress(value []byte, compressionType Type) (*ReusableBytes, error) {
	switch compressionType {
	case S2:
		return s2Decompress(value)
	case MinLZ:
		return minLZDecompress(value)
	case None:
		log.Panic("BUG: decompress on type of None is not supported")
		return nil, nil // not reachable
	}
	log.Panicf("BUG: unknown compression type: %v", compressionType)
	return nil, nil // not reachable
}

func (t Type) String() string {
	switch t {
	case None:
		return "None"
	case S2:
		return "S2"
	case MinLZ:
		return "MinLZ"
	}
	log.Panicf("BUG: unknown compression type(%d)", t)
	return "" // not reachable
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
