package treeblock

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/compression"
)

// CacheSize keeps an open block below 2MB
const CacheSize = 1792 << 10

// Reader reads a block, it can be used concurrently. The file is read with pread and never mapped into memory
type Reader struct {
	file *os.File
	// size is the size of the file before the footer
	size uint64

	// root is always in memory
	root page
	// levels is the number of inner levels, without any the root is the only leaf
	levels int

	cache *cache

	// filter is loaded once a key is not found, only when it fits in the size of the cache
	filter        atomic.Pointer[filter]
	filterLoading atomic.Bool
	useFilter     bool
	filterOffset  uint64
	filterSize    uint64

	// dictionary is loaded with the first value which needs it
	dictionary        atomic.Pointer[dictionary]
	dictionaryLoading sync.Mutex
	dictionaryOffset  uint64
	dictionarySize    uint64
}

// Open opens the block with its own cache of size bytes for the pages, the filter and the dictionary. With 0 there are
// neither pages nor a filter in memory
func Open(filePath string, size int64) (*Reader, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", filePath, err)
	}

	r := &Reader{
		file: file,
	}
	if err = r.readRoot(); err != nil {
		return nil, errors.Join(fmt.Errorf("opening block %s: %w", filePath, err), file.Close())
	}

	if r.dictionarySize != 0 {
		size -= dictionaryMemory
	}
	pagesSize := size
	// compared without adding to the size of the file, which can be anything
	if filterSize := int64(r.filterSize); size >= filterReserve && r.filterSize <= uint64(size-filterReserve) {
		r.useFilter = true
		pagesSize -= filterSize
	}
	r.cache = newCache(pagesSize)
	return r, nil
}

func (r *Reader) readRoot() error {
	stat, err := r.file.Stat()
	if err != nil {
		return err
	}
	fileSize := uint64(stat.Size())
	if fileSize < footerSize {
		return fmt.Errorf("file is too small: %d", fileSize)
	}

	footer := make([]byte, footerSize)
	if _, err = r.file.ReadAt(footer, int64(fileSize-footerSize)); err != nil {
		return fmt.Errorf("reading footer: %w", err)
	}
	if string(footer[footerHashOffset+8:]) != fileMagic {
		return fmt.Errorf("not a block")
	}
	if xxhash.Sum64(footer[:footerHashOffset]) != binary.LittleEndian.Uint64(footer[footerHashOffset:]) {
		return fmt.Errorf("checksum mismatch of footer")
	}
	levels := binary.LittleEndian.Uint64(footer[16:])
	if levels > maxLevels {
		return fmt.Errorf("invalid number of levels: %d", levels)
	}
	r.levels = int(levels)
	r.filterOffset = binary.LittleEndian.Uint64(footer[24:])
	r.filterSize = binary.LittleEndian.Uint64(footer[32:])
	r.dictionaryOffset = binary.LittleEndian.Uint64(footer[40:])
	r.dictionarySize = binary.LittleEndian.Uint64(footer[48:])
	r.size = binary.LittleEndian.Uint64(footer[56:])
	if r.size != fileSize-footerSize {
		return fmt.Errorf("file has %d bytes instead of %d", fileSize, r.size+footerSize)
	}

	raw, err := r.readAt(binary.LittleEndian.Uint64(footer), binary.LittleEndian.Uint64(footer[8:]), nil)
	if err != nil {
		return fmt.Errorf("reading root: %w", err)
	}
	if r.root, err = parsePage(raw); err != nil {
		return fmt.Errorf("parsing root: %w", err)
	}
	return nil
}

func (r *Reader) Close() error {
	return r.file.Close()
}

// readAt reads a part of the file into buf, which is replaced when it is too small
func (r *Reader) readAt(offset uint64, size uint64, buf []byte) ([]byte, error) {
	if err := checkBounds(offset, size, r.size); err != nil {
		return nil, err
	}
	if uint64(cap(buf)) < size {
		buf = make([]byte, size)
	}
	buf = buf[:size]
	if _, err := r.file.ReadAt(buf, int64(offset)); err != nil {
		return nil, fmt.Errorf("reading %d bytes at %d: %w", size, offset, err)
	}
	return buf, nil
}

// load returns a page from the cache or the file, it must be released
func (r *Reader) load(offset uint64, size uint64, inner bool) (*frame, error) {
	if f := r.cache.get(offset); f != nil {
		return f, nil
	}

	if err := checkBounds(offset, size, r.size); err != nil {
		return nil, err
	}
	f := r.cache.newFrame(size, inner)
	if _, err := r.file.ReadAt(f.raw, int64(offset)); err != nil {
		r.cache.release(f)
		return nil, fmt.Errorf("reading page of %d bytes at %d: %w", size, offset, err)
	}

	p, err := parsePage(f.raw)
	if err != nil {
		r.cache.release(f)
		return nil, fmt.Errorf("parsing page at %d: %w", offset, err)
	}
	f.page = p
	r.cache.add(offset, f)
	return f, nil
}

// leafOf returns the only leaf which can hold the key. The frame must be released, it is nil for the root
func (r *Reader) leafOf(key string) (*page, *frame, error) {
	current := &r.root
	var held *frame
	for level := range r.levels {
		next, err := r.loadChildOf(current, key, level+1 < r.levels)
		if held != nil {
			r.cache.release(held)
		}
		if err != nil {
			return nil, nil, err
		}
		held = next
		current = &next.page
	}
	return current, held, nil
}

func (r *Reader) loadChildOf(p *page, key string, inner bool) (*frame, error) {
	i, err := p.childOf(key)
	if err != nil {
		return nil, err
	}
	offset, size, err := p.child(i)
	if err != nil {
		return nil, err
	}
	return r.load(offset, size, inner)
}

// Get returns the keys the block holds, in key order
func (r *Reader) Get(ctx context.Context, keys []string) ([]block.KV, error) {
	result := make([]block.KV, 0, len(keys))
	err := r.find(ctx, keys, func(key string, rec record) error {
		kv, err := r.loadKV(key, rec)
		if err != nil {
			return fmt.Errorf("loading value of key %s: %w", key, err)
		}
		result = append(result, kv)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Exist returns the keys the block holds without their values, in key order
func (r *Reader) Exist(ctx context.Context, keys []string) ([]block.KeyVersioned, error) {
	result := make([]block.KeyVersioned, 0, len(keys))
	err := r.find(ctx, keys, func(key string, rec record) error {
		result = append(result, rec.keyVersioned(key))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// find calls found for every key of the block, the record is valid only during the call
func (r *Reader) find(ctx context.Context, keys []string, found func(key string, rec record) error) error {
	// in key order, the keys close to each other are in the same leaf
	if !slices.IsSorted(keys) {
		keys = slices.Clone(keys)
		slices.Sort(keys)
	}

	var leaf *page
	var held *frame
	defer func() {
		if held != nil {
			r.cache.release(held)
		}
	}()

	for i, key := range keys {
		if i > 0 && key == keys[i-1] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		if f := r.filter.Load(); f != nil && !f.Contains(xxhash.Sum64String(key)) {
			continue
		}

		passed := true
		if leaf != nil {
			var err error
			if passed, err = leaf.endsBefore(key); err != nil {
				return fmt.Errorf("reading leaf: %w", err)
			}
		}
		if passed {
			if held != nil {
				r.cache.release(held)
				held = nil
			}
			var err error
			if leaf, held, err = r.leafOf(key); err != nil {
				return fmt.Errorf("finding leaf of key %s: %w", key, err)
			}
		}

		position, same, err := leaf.search(key)
		if err != nil {
			return fmt.Errorf("searching key %s: %w", key, err)
		}
		if !same {
			if err = r.loadFilter(); err != nil {
				return err
			}
			continue
		}
		rec, err := leaf.record(position)
		if err != nil {
			return fmt.Errorf("reading key %s: %w", key, err)
		}
		if err = found(key, rec); err != nil {
			return err
		}
	}
	return nil
}

func (p *page) record(i int) (record, error) {
	_, body, err := p.entry(i)
	if err != nil {
		return record{}, err
	}
	return parseRecord(body, p.base)
}

// valueBuffers hold compressed values while they are decompressed
var valueBuffers = sync.Pool{
	New: func() any {
		return new([]byte)
	},
}

func (r *Reader) loadKV(key string, rec record) (block.KV, error) {
	d, err := r.dictionaryOf(rec)
	if err != nil {
		return block.KV{}, err
	}
	if !rec.apart {
		return rec.kv(key, d)
	}

	// read directly into the slice that is returned
	if rec.compression == compression.None {
		if rec.value, err = r.readValue(rec.ref, nil); err != nil {
			return block.KV{}, err
		}
		return rec.ownedKV(key), nil
	}

	buffer := valueBuffers.Get().(*[]byte)
	defer valueBuffers.Put(buffer)

	value, err := r.readValue(rec.ref, *buffer)
	if err != nil {
		return block.KV{}, err
	}
	*buffer = value
	rec.value = value
	return rec.kv(key, d)
}

func (r *Reader) readValue(ref valueRef, buf []byte) ([]byte, error) {
	value, err := r.readAt(ref.offset, ref.size, buf)
	if err != nil {
		return nil, err
	}
	return value, ref.verify(value)
}
