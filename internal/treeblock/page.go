// Package treeblock is a prototype of a block stored as an immutable B+ tree made for morodb, instead of a SQLite
// database. Nothing uses it besides the tests and the block benchmarks.
//
// A block is written once, in key order, and then only read by key or by range. So the tree is built bottom up with full
// pages, there is no free space, no page is ever split, and a page is read without a lock. The file holds, in this order:
//
//	values and leaf runs, in the order they were filled
//	inner pages, the levels from the bottom up, the last one is the root
//	filter of the keys
//	dictionary of the values, only when they are compressed with one
//	footer
//
// The leaves hold the keys with everything about them but the larger values, and are collected into runs of 1 MiB,
// so reading only the keys reads the file in few places. Every part is checked with a hash when it is read
package treeblock

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/cespare/xxhash/v2"

	"github.com/0xB1a60/morodb/internal/primitive"
)

const (
	// pageSize is the largest size of a page, except of one which cannot be smaller because of long keys.
	// A page takes only the space it needs in the file
	pageSize = 4096

	// trailerSize is the size of: base (8 bytes), prefix length (2), count (2), hash (4)
	trailerSize = 16

	slotSize = 2
)

// page is a leaf or an inner page:
//
//	the prefix all keys of the page share
//	entries in key order: length of the rest of the key (uvarint), the rest of the key, body
//	offset of every entry (2 bytes each), for the binary search
//	trailer
//
// The body of an entry is a record in a leaf, and a child in an inner page. Offsets in the file are stored
// relative to the base, which makes them short
type page struct {
	prefix  []byte
	entries []byte
	slots   []byte
	base    uint64
	count   int
}

func parsePage(raw []byte) (page, error) {
	if len(raw) < trailerSize {
		return page{}, fmt.Errorf("page is too small: %d", len(raw))
	}
	hashed := raw[:len(raw)-4]
	if shortHash(hashed) != binary.LittleEndian.Uint32(raw[len(hashed):]) {
		return page{}, fmt.Errorf("checksum mismatch of page")
	}

	trailer := raw[len(raw)-trailerSize:]
	p := page{
		base:  binary.LittleEndian.Uint64(trailer),
		count: int(binary.LittleEndian.Uint16(trailer[10:])),
	}
	prefixLen := int(binary.LittleEndian.Uint16(trailer[8:]))
	slotsStart := len(raw) - trailerSize - p.count*slotSize
	if p.count == 0 || slotsStart < prefixLen {
		return page{}, fmt.Errorf("invalid page, size: %d, count: %d, prefix: %d", len(raw), p.count, prefixLen)
	}
	p.prefix = raw[:prefixLen]
	p.entries = raw[:slotsStart]
	p.slots = raw[slotsStart : len(raw)-trailerSize]
	return p, nil
}

func shortHash(b []byte) uint32 {
	return uint32(xxhash.Sum64(b))
}

// entry returns the key without the prefix, and the body
func (p *page) entry(i int) ([]byte, []byte, error) {
	start := int(binary.LittleEndian.Uint16(p.slots[i*slotSize:]))
	end := len(p.entries)
	if i+1 < p.count {
		end = int(binary.LittleEndian.Uint16(p.slots[(i+1)*slotSize:]))
	}
	if start >= end || end > len(p.entries) {
		return nil, nil, fmt.Errorf("invalid entry %d, start: %d, end: %d", i, start, end)
	}

	raw := p.entries[start:end]
	suffixLen, n := binary.Uvarint(raw)
	if n <= 0 || suffixLen > uint64(len(raw)-n) {
		return nil, nil, fmt.Errorf("invalid key of entry %d", i)
	}
	raw = raw[n:]
	return raw[:suffixLen], raw[suffixLen:], nil
}

// search returns the position of the first key which is not before the searched one, and if it is the same
func (p *page) search(key string) (int, bool, error) {
	prefix := primitive.BytesToString(p.prefix)
	if !strings.HasPrefix(key, prefix) {
		if key < prefix {
			return 0, false, nil
		}
		return p.count, false, nil
	}
	rest := key[len(prefix):]

	low, high := 0, p.count
	for low < high {
		middle := int(uint(low+high) >> 1)
		suffix, _, err := p.entry(middle)
		if err != nil {
			return 0, false, err
		}

		switch strings.Compare(primitive.BytesToString(suffix), rest) {
		case 0:
			return middle, true, nil
		case -1:
			low = middle + 1
		default:
			high = middle
		}
	}
	return low, false, nil
}

// endsBefore returns if every key of the page is before the key
func (p *page) endsBefore(key string) (bool, error) {
	prefix := primitive.BytesToString(p.prefix)
	if !strings.HasPrefix(key, prefix) {
		return prefix < key, nil
	}
	suffix, _, err := p.entry(p.count - 1)
	if err != nil {
		return false, err
	}
	return primitive.BytesToString(suffix) < key[len(prefix):], nil
}

// key returns a copy of a key
func (p *page) key(suffix []byte) string {
	key := make([]byte, len(p.prefix)+len(suffix))
	copy(key[copy(key, p.prefix):], suffix)
	return primitive.BytesToString(key)
}

// pageBuilder collects the entries of a page, their keys must be added in order
type pageBuilder struct {
	keys   []string
	bodies []byte
	// ends are the ends of the bodies
	ends []int

	prefixLen int
	keysLen   int
	longest   int
}

func (b *pageBuilder) count() int {
	return len(b.keys)
}

func (b *pageBuilder) reset() {
	clear(b.keys)
	*b = pageBuilder{
		keys:   b.keys[:0],
		bodies: b.bodies[:0],
		ends:   b.ends[:0],
	}
}

// fits returns if the page is not larger than pageSize with one more entry
func (b *pageBuilder) fits(key string, bodyLen int) bool {
	return b.size(b.prefixWith(key), len(b.keys)+1, b.keysLen+len(key), max(b.longest, len(key)), len(b.bodies)+bodyLen) <= pageSize
}

func (b *pageBuilder) size(prefixLen int, count int, keysLen int, longest int, bodiesLen int) int {
	suffixLenSize := len(binary.AppendUvarint(make([]byte, 0, binary.MaxVarintLen64), uint64(longest-prefixLen)))
	return prefixLen + keysLen - count*prefixLen + bodiesLen + count*(suffixLenSize+slotSize) + trailerSize
}

func (b *pageBuilder) prefixWith(key string) int {
	if len(b.keys) == 0 {
		return len(key)
	}
	// the keys are in order, so the prefix of the first and the last one is shared by all
	return commonPrefix(b.keys[0][:b.prefixLen], key)
}

func (b *pageBuilder) add(key string, body []byte) {
	b.prefixLen = b.prefixWith(key)
	b.keys = append(b.keys, key)
	b.keysLen += len(key)
	b.longest = max(b.longest, len(key))
	b.bodies = append(b.bodies, body...)
	b.ends = append(b.ends, len(b.bodies))
}

// appendPage appends the encoded page to dst
func (b *pageBuilder) appendPage(dst []byte, base uint64) ([]byte, error) {
	start := len(dst)
	dst = append(dst, b.keys[0][:b.prefixLen]...)

	slots := make([]byte, 0, len(b.keys)*slotSize)
	bodyStart := 0
	for i, key := range b.keys {
		offset := len(dst) - start
		if offset > math.MaxUint16 {
			return nil, fmt.Errorf("page is too large, key length: %d", len(key))
		}
		slots = binary.LittleEndian.AppendUint16(slots, uint16(offset))

		suffix := key[b.prefixLen:]
		dst = binary.AppendUvarint(dst, uint64(len(suffix)))
		dst = append(dst, suffix...)
		dst = append(dst, b.bodies[bodyStart:b.ends[i]]...)
		bodyStart = b.ends[i]
	}

	dst = append(dst, slots...)
	dst = binary.LittleEndian.AppendUint64(dst, base)
	dst = binary.LittleEndian.AppendUint16(dst, uint16(b.prefixLen))
	dst = binary.LittleEndian.AppendUint16(dst, uint16(len(b.keys)))
	return binary.LittleEndian.AppendUint32(dst, shortHash(dst[start:])), nil
}

func commonPrefix(a string, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// separator returns the shortest key which is after a and not after b
func separator(a string, b string) string {
	return b[:min(commonPrefix(a, b)+1, len(b))]
}
