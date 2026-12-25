package treeblock

import (
	"fmt"
	"runtime"
	"sync"

	"github.com/klauspost/compress/s2"
	"github.com/klauspost/compress/zstd"
	"github.com/minio/minlz"

	"github.com/0xB1a60/morodb/internal/compression"
)

// Compression is how Compact stores the values
type Compression uint8

const (
	// CompressionKeep keeps every value as it is stored
	CompressionKeep Compression = iota

	CompressionNone

	// CompressionMinLZ is what morodb uses for the SQLite blocks: MinLZ, and S2 for values MinLZ does not support
	CompressionMinLZ

	CompressionS2

	// CompressionZstd compresses every value on its own
	CompressionZstd

	// CompressionZstdDictionary compresses every value on its own too, but with a dictionary of what the values of the block
	// have in common. The dictionary is stored once, and is the one of the current blocks if they have one
	CompressionZstdDictionary
)

const (
	// the types which only a tree block has, after the ones of the compression package
	typeZstd           compression.Type = 3
	typeZstdDictionary compression.Type = 4

	// a smaller value is not compressed: its frame takes about as much as it saves
	minZstdSize           = 256
	minZstdDictionarySize = 64

	// maxZstdDictionarySize is the largest value which uses the dictionary. A larger one finds what repeats in itself, and
	// would leave large buffers in the decoder of every open block
	maxZstdDictionarySize = 16 << 10

	// maxDecodedSize protects from a broken value, the largest one morodb accepts is much smaller
	maxDecodedSize = 256 << 20
)

// zstdDecoder is shared by all blocks for the values without a dictionary
var zstdDecoder = sync.OnceValues(func() (*zstd.Decoder, error) {
	return newZstdDecoder()
})

func newZstdDecoder(opts ...zstd.DOption) (*zstd.Decoder, error) {
	decoder, err := zstd.NewReader(nil, append(opts,
		// that many values at the same time, others wait
		zstd.WithDecoderConcurrency(runtime.GOMAXPROCS(0)),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxMemory(maxDecodedSize),
	)...)
	if err != nil {
		return nil, fmt.Errorf("creating zstd decoder: %w", err)
	}
	return decoder, nil
}

func newZstdEncoder(opts ...zstd.EOption) (*zstd.Encoder, error) {
	encoder, err := zstd.NewWriter(nil, append(opts,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
		// without it a small value in which nothing repeats is not compressed at all, even one of only digits
		zstd.WithAllLitEntropyCompression(true),
		// with it the size is stored for small values too, decodedSize needs it
		zstd.WithSingleSegment(true),
		// the values have a hash already
		zstd.WithEncoderCRC(false),
	)...)
	if err != nil {
		return nil, fmt.Errorf("creating zstd encoder: %w", err)
	}
	return encoder, nil
}

// decompress returns the value in memory nothing else uses. The dictionary can be nil for the types which do not need it
func decompress(value []byte, valueType compression.Type, d *dictionary) ([]byte, error) {
	switch valueType {
	case compression.None:
		return append([]byte(nil), value...), nil
	case typeZstd:
		decoder, err := zstdDecoder()
		if err != nil {
			return nil, err
		}
		return decoder.DecodeAll(value, nil)
	case typeZstdDictionary:
		if d == nil {
			return nil, fmt.Errorf("block has no dictionary")
		}
		return d.decoder.DecodeAll(value, nil)
	}
	if valueType > typeZstdDictionary {
		return nil, fmt.Errorf("unknown compression type: %d", uint8(valueType))
	}
	decompressed, err := compression.Decompress(value, valueType)
	if err != nil {
		return nil, err
	}
	return decompressed.B, nil
}

// decodedSize returns the size of the value without decompressing it
func decodedSize(value []byte, valueType compression.Type) (uint64, error) {
	var size int
	var err error
	switch valueType {
	case compression.None:
		return uint64(len(value)), nil
	case compression.MinLZ:
		size, err = minlz.DecodedLen(value)
	case compression.S2:
		size, err = s2.DecodedLen(value)
	case typeZstd, typeZstdDictionary:
		var header zstd.Header
		if err = header.Decode(value); err == nil {
			if header.HasFCS {
				return header.FrameContentSize, nil
			}
			err = fmt.Errorf("frame has no size")
		}
	default:
		err = fmt.Errorf("unknown compression type: %d", uint8(valueType))
	}
	if err != nil {
		return 0, fmt.Errorf("reading size of value: %w", err)
	}
	return uint64(size), nil
}

// converter stores values the way a compaction asks for. The values it returns are valid only until the next call
type converter struct {
	mode Compression
	// dictionary of the new blocks, nil when there is none
	dictionary *dictionary

	// both are created when the first value needs them
	encoder           *zstd.Encoder
	dictionaryEncoder *zstd.Encoder

	buffer []byte
	// reusable is the previous value
	reusable *compression.ReusableBytes
}

// convert returns the record with its value compressed as the mode asks. The source is the dictionary of the block the
// record is from
func (c *converter) convert(rec record, source *dictionary) (record, error) {
	keep, err := c.isConverted(rec, source)
	if err != nil || keep {
		return rec, err
	}

	if rec.compression != compression.None {
		if rec.value, err = decompress(rec.value, rec.compression, source); err != nil {
			return record{}, fmt.Errorf("decompressing: %w", err)
		}
		rec.compression = compression.None
	}
	return c.compress(rec)
}

// isConverted returns if the value is already stored as compress would, as far as it can tell without decompressing it.
// Compressing again would give the same
func (c *converter) isConverted(rec record, source *dictionary) (bool, error) {
	if rec.compression == typeZstdDictionary {
		return (c.mode == CompressionKeep || c.mode == CompressionZstdDictionary) && source.same(c.dictionary), nil
	}

	switch c.mode {
	case CompressionKeep:
		return true, nil
	case CompressionNone:
		return rec.compression == compression.None, nil
	case CompressionMinLZ:
		if rec.compression != compression.S2 {
			return rec.compression == compression.MinLZ, nil
		}
		size, err := decodedSize(rec.value, rec.compression)
		return size > minlz.MaxBlockSize, err
	case CompressionS2:
		return rec.compression == compression.S2, nil
	case CompressionZstd:
		return rec.compression == typeZstd, nil
	case CompressionZstdDictionary:
		if rec.compression != typeZstd || c.dictionary == nil {
			return rec.compression == typeZstd, nil
		}
		size, err := decodedSize(rec.value, rec.compression)
		return size > maxZstdDictionarySize, err
	}
	return false, fmt.Errorf("unknown compression: %d", c.mode)
}

// compress is called with a value which is not compressed
func (c *converter) compress(rec record) (record, error) {
	switch c.mode {
	case CompressionMinLZ:
		return c.compressBlock(rec, compression.CalculateType(rec.value))
	case CompressionS2:
		if compression.CalculateType(rec.value) == compression.None {
			return rec, nil
		}
		return c.compressBlock(rec, compression.S2)
	case CompressionZstd:
		return c.compressZstd(rec)
	case CompressionKeep, CompressionZstdDictionary:
		// a kept value gets here only when it had another dictionary
		if c.dictionary == nil || len(rec.value) > maxZstdDictionarySize {
			return c.compressZstd(rec)
		}
		return c.compressZstdDictionary(rec)
	}
	return rec, nil
}

func (c *converter) compressBlock(rec record, valueType compression.Type) (record, error) {
	if valueType == compression.None {
		return rec, nil
	}
	if c.reusable != nil {
		c.reusable.Reuse()
		c.reusable = nil
	}
	compressed, err := compression.Compress(rec.value, valueType)
	if err != nil {
		return record{}, fmt.Errorf("compressing: %w", err)
	}
	c.reusable = compressed
	rec.value = compressed.B
	rec.compression = valueType
	return rec, nil
}

func (c *converter) compressZstd(rec record) (record, error) {
	if len(rec.value) < minZstdSize {
		return rec, nil
	}
	if c.encoder == nil {
		encoder, err := newZstdEncoder()
		if err != nil {
			return record{}, err
		}
		c.encoder = encoder
	}
	return c.encode(rec, c.encoder, typeZstd), nil
}

func (c *converter) compressZstdDictionary(rec record) (record, error) {
	if len(rec.value) < minZstdDictionarySize {
		return rec, nil
	}
	if c.dictionaryEncoder == nil {
		encoder, err := newZstdEncoder(zstd.WithEncoderDict(c.dictionary.raw))
		if err != nil {
			return record{}, err
		}
		c.dictionaryEncoder = encoder
	}
	return c.encode(rec, c.dictionaryEncoder, typeZstdDictionary), nil
}

func (c *converter) encode(rec record, encoder *zstd.Encoder, valueType compression.Type) record {
	c.buffer = encoder.EncodeAll(rec.value, c.buffer[:0])
	// a value that hardly gets smaller is not worth decompressing on every read
	if len(c.buffer) > len(rec.value)-len(rec.value)/16 {
		return rec
	}
	rec.value = c.buffer
	rec.compression = valueType
	return rec
}
