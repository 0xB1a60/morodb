package treeblock

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"time"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/compression"
)

const (
	// expiresFlag is set in the first byte of a record with an expiration
	expiresFlag = 0x80

	// apartFlag is set in the first byte of a record whose value is not in the leaf
	apartFlag = 0x40

	// the other bits hold the compression
	flagsMask = expiresFlag | apartFlag
)

// record is the body of an entry of a leaf:
// flags (1 byte), version (uvarint), expiration in unix seconds (varint, only with the flag), then the value as stored
// or, when it is apart, where it is: offset from the base of the page (uvarint), size (uvarint), hash (4 bytes)
type record struct {
	version     uint64
	compression compression.Type

	hasExpiration bool
	// expiresAt is in unix seconds
	expiresAt int64

	// value is as stored, it can be compressed. It is valid only as long as the page, and nil when it is apart
	value []byte

	apart bool
	ref   valueRef
}

func (r record) expired(expiredBefore time.Time) bool {
	return r.hasExpiration && expiredBefore.After(time.Unix(r.expiresAt, 0))
}

func (r record) expiration() *string {
	if !r.hasExpiration {
		return nil
	}
	return new(strconv.FormatInt(r.expiresAt, 10))
}

// keyVersioned returns the key as the blocks return it
func (r record) keyVersioned(key string) block.KeyVersioned {
	return block.KeyVersioned{
		Key:       key,
		Version:   r.version,
		ExpiresAt: r.expiration(),
	}
}

// ownedKV is kv for an uncompressed value which nothing else uses, so it is not copied
func (r record) ownedKV(key string) block.KV {
	return block.KV{
		Key:       key,
		Value:     r.value,
		Version:   r.version,
		ExpiresAt: r.expiration(),
	}
}

// kv returns the key with a decompressed copy of its value. The dictionary is the one of the block
func (r record) kv(key string, d *dictionary) (block.KV, error) {
	value, err := decompress(r.value, r.compression, d)
	if err != nil {
		return block.KV{}, fmt.Errorf("decompressing value of key %s: %w", key, err)
	}
	r.value = value
	return r.ownedKV(key), nil
}

type valueRef struct {
	offset uint64
	size   uint64
	hash   uint32
}

func (r valueRef) verify(value []byte) error {
	if shortHash(value) != r.hash {
		return fmt.Errorf("checksum mismatch of value at offset %d", r.offset)
	}
	return nil
}

func appendRecord(dst []byte, r record, base uint64) []byte {
	flags := byte(r.compression)
	if r.hasExpiration {
		flags |= expiresFlag
	}
	if r.apart {
		flags |= apartFlag
	}

	dst = append(dst, flags)
	dst = binary.AppendUvarint(dst, r.version)
	if r.hasExpiration {
		dst = binary.AppendVarint(dst, r.expiresAt)
	}
	if !r.apart {
		return append(dst, r.value...)
	}
	dst = binary.AppendUvarint(dst, r.ref.offset-base)
	dst = binary.AppendUvarint(dst, r.ref.size)
	return binary.LittleEndian.AppendUint32(dst, r.ref.hash)
}

func parseRecord(raw []byte, base uint64) (record, error) {
	if len(raw) == 0 {
		return record{}, fmt.Errorf("record is empty")
	}

	r := record{
		compression:   compression.Type(raw[0] &^ flagsMask),
		hasExpiration: raw[0]&expiresFlag != 0,
		apart:         raw[0]&apartFlag != 0,
	}
	if r.compression > typeZstdDictionary {
		return record{}, fmt.Errorf("unknown compression type: %d", uint8(r.compression))
	}
	raw = raw[1:]

	version, n := binary.Uvarint(raw)
	if n <= 0 {
		return record{}, fmt.Errorf("invalid version")
	}
	r.version = version
	raw = raw[n:]

	if r.hasExpiration {
		expiresAt, n := binary.Varint(raw)
		if n <= 0 {
			return record{}, fmt.Errorf("invalid expiration")
		}
		r.expiresAt = expiresAt
		raw = raw[n:]
	}

	if !r.apart {
		r.value = raw
		return r, nil
	}

	offset, size, raw, err := parseRange(raw)
	if err != nil {
		return record{}, fmt.Errorf("parsing value: %w", err)
	}
	if len(raw) != 4 {
		return record{}, fmt.Errorf("invalid value hash")
	}
	r.ref = valueRef{
		offset: base + offset,
		size:   size,
		hash:   binary.LittleEndian.Uint32(raw),
	}
	return r, nil
}

// child is where a page is, as the body of an entry of an inner page: offset from the base of the page (uvarint),
// size (uvarint). The key of the entry is not after the first key of the child, and after the last key before it
type child struct {
	key    string
	offset uint64
	size   uint64
}

func appendChild(dst []byte, c child, base uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(dst, c.offset-base), c.size)
}

// child returns where a child of an inner page is
func (p *page) child(i int) (uint64, uint64, error) {
	_, body, err := p.entry(i)
	if err != nil {
		return 0, 0, err
	}
	offset, size, _, err := parseRange(body)
	if err != nil {
		return 0, 0, fmt.Errorf("parsing child %d: %w", i, err)
	}
	return p.base + offset, size, nil
}

// childOf returns the position of the child which holds the key, if the block does
func (p *page) childOf(key string) (int, error) {
	i, same, err := p.search(key)
	if err != nil {
		return 0, err
	}
	// the first key of the first child is empty, so only an invalid page has a key before it
	if !same && i > 0 {
		i--
	}
	return i, nil
}

func parseRange(raw []byte) (uint64, uint64, []byte, error) {
	offset, n := binary.Uvarint(raw)
	if n <= 0 {
		return 0, 0, nil, fmt.Errorf("invalid offset")
	}
	raw = raw[n:]

	size, n := binary.Uvarint(raw)
	if n <= 0 {
		return 0, 0, nil, fmt.Errorf("invalid size")
	}
	return offset, size, raw[n:], nil
}
