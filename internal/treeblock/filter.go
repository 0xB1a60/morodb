package treeblock

import (
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/FastFilter/xorfilter"
	"github.com/cespare/xxhash/v2"
)

// The filter tells that a key is not in the block without reading a page. It is a binary fuse filter of 8 bits, which
// takes about 1.13 bytes for a key and is wrong for one of 256 keys that are not there, those are searched in the tree.
// Unlike the pages it has to be in memory as a whole

// filterReserve is how much of the cache is left for the pages, with less of it the filter is not used
const filterReserve = 256 << 10

// filterHeaderSize is the size of: seed (8 bytes), segment length (4), segment count (4)
const filterHeaderSize = 16

type filter = xorfilter.BinaryFuse[uint8]

// writeFilter writes the header, a fingerprint for every slot (1 byte) and the hash of both (8 bytes). It returns
// the offset and the size
func (w *writer) writeFilter() (uint64, uint64, error) {
	f, err := xorfilter.NewBinaryFuse[uint8](w.output.KeyHashes)
	if err != nil {
		return 0, 0, fmt.Errorf("building filter: %w", err)
	}

	encoded := make([]byte, 0, filterHeaderSize+len(f.Fingerprints)+8)
	encoded = binary.LittleEndian.AppendUint64(encoded, f.Seed)
	encoded = binary.LittleEndian.AppendUint32(encoded, f.SegmentLength)
	encoded = binary.LittleEndian.AppendUint32(encoded, f.SegmentCount)
	encoded = append(encoded, f.Fingerprints...)
	encoded = binary.LittleEndian.AppendUint64(encoded, xxhash.Sum64(encoded))
	offset, err := w.file.append(encoded)
	if err != nil {
		return 0, 0, fmt.Errorf("writing filter: %w", err)
	}
	return offset, uint64(len(encoded)), nil
}

// loadFilter is called after a key was not found, so a block whose keys are always found neither reads the filter nor
// keeps it in memory
func (r *Reader) loadFilter() error {
	if !r.useFilter || r.filter.Load() != nil || !r.filterLoading.CompareAndSwap(false, true) {
		return nil
	}
	defer r.filterLoading.Store(false)

	f, err := r.readFilter()
	if err != nil {
		return fmt.Errorf("loading filter: %w", err)
	}
	r.filter.Store(f)
	return nil
}

func (r *Reader) readFilter() (*filter, error) {
	raw, err := r.readAt(r.filterOffset, r.filterSize, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) < filterHeaderSize+8 {
		return nil, fmt.Errorf("filter is too small: %d", len(raw))
	}
	encoded := raw[:len(raw)-8]
	if xxhash.Sum64(encoded) != binary.LittleEndian.Uint64(raw[len(encoded):]) {
		return nil, fmt.Errorf("checksum mismatch of filter")
	}

	f := &filter{
		Seed:          binary.LittleEndian.Uint64(encoded),
		SegmentLength: binary.LittleEndian.Uint32(encoded[8:]),
		SegmentCount:  binary.LittleEndian.Uint32(encoded[12:]),
		Fingerprints:  encoded[filterHeaderSize:],
	}
	// a key is looked up in three segments next to each other without checking the bounds, the first one is one of the
	// counted segments
	segments := uint64(f.SegmentCount) + 2
	if f.SegmentCount == 0 || bits.OnesCount32(f.SegmentLength) != 1 ||
		segments*uint64(f.SegmentLength) != uint64(len(f.Fingerprints)) {
		return nil, fmt.Errorf("invalid filter, segments: %d of %d, size: %d", f.SegmentCount, f.SegmentLength, len(f.Fingerprints))
	}
	f.SegmentLengthMask = f.SegmentLength - 1
	f.SegmentCountLength = f.SegmentCount * f.SegmentLength
	return f, nil
}
