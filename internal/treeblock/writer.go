package treeblock

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/cespare/xxhash/v2"
)

const (
	// apartValueSize is the size from which a value, as stored, is not kept in the leaf. Smaller values are faster
	// to read and take less space in the leaf, for larger ones reading only the keys gets more than twice as fast.
	// A value which is apart and not in the page cache can take a second read of the disk
	apartValueSize = 512

	// leafRunSize is how many bytes of leaves are next to each other
	leafRunSize = 1 << 20

	// maxLevels is more than any block has, as every inner page but the last one of a level has two children at least
	maxLevels = 64

	fileMagic = "morodbt1"

	// footerSize is the size of: offset of the root (8 bytes), size of the root (8), inner levels (8),
	// offset of the filter (8), size of the filter (8), offset of the dictionary (8), size of the dictionary (8, 0 without
	// one), size of the file before the footer (8),
	// hash of the footer above (8), magic (8)
	footerSize       = 80
	footerHashOffset = footerSize - 16
)

// writer writes one block in one pass. In memory are the current leaf, the current run of leaves,
// and one entry for every leaf of the block
type writer struct {
	file *fileWriter

	leaf pageBuilder
	// leafBase is the base of the current leaf, the offset of its first value which is apart
	leafBase    uint64
	hasLeafBase bool

	// run are the encoded leaves not written yet
	run []byte
	// leaves of the block, the offsets of the ones from runStart on are still relative to the run
	leaves   []child
	runStart int

	lastKey string
	body    []byte

	// dictionary is written only when a value was compressed with it
	dictionary     *dictionary
	usesDictionary bool

	output Output
}

// create starts a block. The dictionary is the one of the values which are compressed with one, it can be nil
func create(filePath string, d *dictionary) (*writer, error) {
	file, err := createFile(filePath)
	if err != nil {
		return nil, err
	}
	return &writer{
		file:       file,
		dictionary: d,
		output: Output{
			Path: filePath,
		},
	}, nil
}

func (w *writer) add(key string, rec record) error {
	// the pages are searched and built on the assumption that they are in order
	if w.output.Count != 0 && key <= w.output.High {
		return fmt.Errorf("key %q is not after %q", key, w.output.High)
	}

	if rec.compression > typeZstdDictionary {
		// its bits would be read as the flags of the record
		return fmt.Errorf("unknown compression type of key %s: %d", key, uint8(rec.compression))
	}
	if rec.compression == typeZstdDictionary {
		if w.dictionary == nil {
			return fmt.Errorf("no dictionary for the value of key %s", key)
		}
		w.usesDictionary = true
	}

	if len(rec.value) >= apartValueSize {
		offset, err := w.file.append(rec.value)
		if err != nil {
			return fmt.Errorf("adding value of key %s: %w", key, err)
		}
		rec.apart = true
		rec.ref = valueRef{
			offset: offset,
			size:   uint64(len(rec.value)),
			hash:   shortHash(rec.value),
		}
	}

	w.encode(rec)
	if w.leaf.count() != 0 && !w.leaf.fits(key, len(w.body)) {
		if err := w.finishLeaf(); err != nil {
			return err
		}
		// the base of the new leaf is different
		w.encode(rec)
	}
	w.leaf.add(key, w.body)
	w.output.added(key, rec)
	return nil
}

func (w *writer) encode(rec record) {
	if rec.apart && !w.hasLeafBase {
		w.hasLeafBase = true
		w.leafBase = rec.ref.offset
	}
	w.body = appendRecord(w.body[:0], rec, w.leafBase)
}

func (w *writer) finishLeaf() error {
	first := w.leaf.keys[0]
	leaf := child{offset: uint64(len(w.run))}
	if len(w.leaves) != 0 {
		leaf.key = separator(w.lastKey, first)
	}
	w.lastKey = w.leaf.keys[w.leaf.count()-1]

	run, err := w.leaf.appendPage(w.run, w.leafBase)
	if err != nil {
		return err
	}
	w.run = run
	leaf.size = uint64(len(w.run)) - leaf.offset
	w.leaves = append(w.leaves, leaf)

	w.leaf.reset()
	w.leafBase = 0
	w.hasLeafBase = false

	if len(w.run) < leafRunSize {
		return nil
	}
	return w.finishRun()
}

func (w *writer) finishRun() error {
	offset, err := w.file.append(w.run)
	if err != nil {
		return fmt.Errorf("writing leaves: %w", err)
	}
	for i := w.runStart; i < len(w.leaves); i++ {
		w.leaves[i].offset += offset
	}
	w.runStart = len(w.leaves)
	w.run = w.run[:0]
	return nil
}

func (w *writer) finish() (Output, error) {
	if w.output.Count == 0 {
		w.abort()
		return Output{}, fmt.Errorf("block %s has no keys", w.output.Path)
	}

	err := errors.Join(w.finishTree(), w.file.close())
	if err != nil {
		return Output{}, fmt.Errorf("finishing block %s: %w", w.output.Path, err)
	}
	w.output.Checksum = w.file.checksum()
	return w.output, nil
}

func (w *writer) finishTree() error {
	if err := w.finishLeaf(); err != nil {
		return err
	}
	if len(w.run) != 0 {
		if err := w.finishRun(); err != nil {
			return err
		}
	}

	pages := w.leaves
	levels := uint64(0)
	for len(pages) > 1 {
		parents, err := w.writeLevel(pages)
		if err != nil {
			return fmt.Errorf("writing inner pages: %w", err)
		}
		pages = parents
		levels++
	}

	filterOffset, filterSize, err := w.writeFilter()
	if err != nil {
		return err
	}

	var dictionaryOffset, dictionarySize uint64
	if w.usesDictionary {
		if dictionaryOffset, dictionarySize, err = w.writeDictionary(); err != nil {
			return err
		}
	}

	root := pages[0]
	footer := make([]byte, 0, footerSize)
	footer = binary.LittleEndian.AppendUint64(footer, root.offset)
	footer = binary.LittleEndian.AppendUint64(footer, root.size)
	footer = binary.LittleEndian.AppendUint64(footer, levels)
	footer = binary.LittleEndian.AppendUint64(footer, filterOffset)
	footer = binary.LittleEndian.AppendUint64(footer, filterSize)
	footer = binary.LittleEndian.AppendUint64(footer, dictionaryOffset)
	footer = binary.LittleEndian.AppendUint64(footer, dictionarySize)
	footer = binary.LittleEndian.AppendUint64(footer, w.file.size())
	footer = binary.LittleEndian.AppendUint64(footer, xxhash.Sum64(footer))
	footer = append(footer, fileMagic...)
	_, err = w.file.append(footer)
	return err
}

// writeLevel writes the parents of the pages, every one but the last has at least two children
func (w *writer) writeLevel(pages []child) ([]child, error) {
	var parents []child
	var builder pageBuilder
	var parent child
	var base uint64

	finish := func() error {
		raw, err := builder.appendPage(nil, base)
		if err != nil {
			return err
		}
		if parent.offset, err = w.file.append(raw); err != nil {
			return err
		}
		parent.size = uint64(len(raw))
		parents = append(parents, parent)
		builder.reset()
		return nil
	}

	for _, p := range pages {
		if builder.count() != 0 {
			w.body = appendChild(w.body[:0], p, base)
			if builder.count() >= 2 && !builder.fits(p.key, len(w.body)) {
				if err := finish(); err != nil {
					return nil, err
				}
			}
		}
		if builder.count() == 0 {
			parent = child{key: p.key}
			// the pages are in the order of their offsets, so it is the lowest one
			base = p.offset
			w.body = appendChild(w.body[:0], p, base)
		}
		builder.add(p.key, w.body)
	}
	if err := finish(); err != nil {
		return nil, err
	}
	return parents, nil
}

func (w *writer) abort() {
	w.file.abort()
}
