package treeblock

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/cespare/xxhash/v2"
	"github.com/klauspost/compress/dict"
	"github.com/klauspost/compress/zstd"

	"github.com/0xB1a60/morodb/internal/compression"
)

const (
	// dictionarySize is the size of a dictionary. One of 64 KiB mostly saves less than another 2% of the original size
	dictionarySize = 16 << 10

	// maxDictionarySize is the largest one that is read
	maxDictionarySize = 64 << 10

	// dictionaryMemory is what a dictionary with its decoder takes, it is a part of the cache of the block
	dictionaryMemory = 128 << 10

	// samplesPerDictionary is how many times larger than the dictionary the values are which it is built from
	samplesPerDictionary = 100

	// maxSamples limits the reads when the values are small
	maxSamples = 5_000

	// maxMisses is after how many positions in a row without a new sample there are probably no others
	maxMisses = 200

	// a dictionary has an ID to find out if a value was compressed with it. The type of the value tells that here already,
	// a small one takes a byte
	dictionaryID = 1
)

// dictionary holds what the values of a block have in common, so that it is not stored with every value again
type dictionary struct {
	raw     []byte
	hash    uint64
	decoder *zstd.Decoder
}

func newDictionary(raw []byte) (*dictionary, error) {
	decoder, err := newZstdDecoder(zstd.WithDecoderDicts(raw))
	if err != nil {
		return nil, err
	}
	return &dictionary{
		raw:     raw,
		hash:    xxhash.Sum64(raw),
		decoder: decoder,
	}, nil
}

// same returns if a value compressed with one dictionary can be decompressed with the other
func (d *dictionary) same(other *dictionary) bool {
	if d == nil || other == nil {
		return false
	}
	return d == other || (d.hash == other.hash && len(d.raw) == len(other.raw))
}

// writeDictionary writes the dictionary and its hash (8 bytes), it returns the offset and the size
func (w *writer) writeDictionary() (uint64, uint64, error) {
	raw := binary.LittleEndian.AppendUint64(append([]byte(nil), w.dictionary.raw...), w.dictionary.hash)
	offset, err := w.file.append(raw)
	if err != nil {
		return 0, 0, fmt.Errorf("writing dictionary: %w", err)
	}
	return offset, uint64(len(raw)), nil
}

// loadDictionary returns nil when the block has none. It is read with the first value that needs it
func (r *Reader) loadDictionary() (*dictionary, error) {
	if d := r.dictionary.Load(); d != nil || r.dictionarySize == 0 {
		return d, nil
	}

	r.dictionaryLoading.Lock()
	defer r.dictionaryLoading.Unlock()
	if d := r.dictionary.Load(); d != nil {
		return d, nil
	}

	d, err := r.readDictionary()
	if err != nil {
		return nil, fmt.Errorf("loading dictionary: %w", err)
	}
	r.dictionary.Store(d)
	return d, nil
}

func (r *Reader) readDictionary() (*dictionary, error) {
	if r.dictionarySize <= 8 || r.dictionarySize > maxDictionarySize+8 {
		return nil, fmt.Errorf("invalid size: %d", r.dictionarySize)
	}
	raw, err := r.readAt(r.dictionaryOffset, r.dictionarySize, nil)
	if err != nil {
		return nil, err
	}
	hash := binary.LittleEndian.Uint64(raw[len(raw)-8:])
	raw = raw[:len(raw)-8]
	if xxhash.Sum64(raw) != hash {
		return nil, fmt.Errorf("checksum mismatch of dictionary")
	}
	return newDictionary(raw)
}

// dictionaryOf returns the dictionary the record is compressed with, nil when it does not need one
func (r *Reader) dictionaryOf(rec record) (*dictionary, error) {
	if rec.compression != typeZstdDictionary {
		return nil, nil
	}
	return r.loadDictionary()
}

// samples are the values a dictionary is built from
type samples struct {
	values [][]byte
	size   int
	// limit is the size to stop at
	limit int
}

// add takes only the values which would be compressed with the dictionary. It decompresses the value or copies it
func (s *samples) add(rec record, d *dictionary) error {
	size, err := decodedSize(rec.value, rec.compression)
	if err != nil {
		return fmt.Errorf("adding sample: %w", err)
	}
	if size < minZstdDictionarySize || size > maxZstdDictionarySize {
		return nil
	}
	value, err := decompress(rec.value, rec.compression, d)
	if err != nil {
		return fmt.Errorf("decompressing sample: %w", err)
	}
	s.values = append(s.values, value)
	s.size += len(value)
	return nil
}

// spread returns the n-th of any number of positions from 0 to 1, which are far from each other however many are taken
func spread(n int) float64 {
	_, fraction := math.Modf(float64(n+1) / math.Phi)
	return fraction
}

// newDictionaryFor builds a dictionary for the values of the blocks and the merge log. It is nil when there are too few
// values, or when they have nothing in common
func newDictionaryFor(ctx context.Context, opts CompactOptions) (*dictionary, error) {
	s := &samples{}

	// the blocks and the merge log are asked for as much as they are a part of the data
	var readers []*Reader
	defer func() {
		for _, r := range readers {
			_ = r.Close() // only read
		}
	}()
	var blocksSize uint64
	for _, blockPath := range opts.Blocks {
		r, err := Open(blockPath, 0)
		if err != nil {
			return nil, err
		}
		readers = append(readers, r)
		blocksSize += r.size
	}
	changesSize, err := fileSize(opts.MergeLogPath)
	if err != nil {
		return nil, err
	}

	const limit = samplesPerDictionary * dictionarySize
	total := float64(blocksSize + changesSize)
	for _, r := range readers {
		share := float64(r.size) / total
		s.limit = s.size + int(share*limit)
		if err = r.sample(ctx, int(share*maxSamples), s); err != nil {
			return nil, fmt.Errorf("sampling block: %w", err)
		}
	}
	share := float64(changesSize) / total
	s.limit = s.size + int(share*limit)
	if err = sampleChanges(ctx, opts, int(share*maxSamples), s); err != nil {
		return nil, fmt.Errorf("sampling merge log: %w", err)
	}
	return buildDictionary(s.values, s.size)
}

func buildDictionary(values [][]byte, size int) (*dictionary, error) {
	const (
		minValues = 16
		// a smaller one hardly helps, and one that is large for the data takes more than it saves
		minSize = 1 << 10
		share   = 10
	)
	size = min(dictionarySize, size/share)
	if len(values) < minValues || size < minSize {
		return nil, nil
	}

	raw, err := dict.BuildZstdDict(values, dict.Options{
		MaxDictSize: size,
		HashBytes:   6,
		ZstdDictID:  dictionaryID,
		ZstdLevel:   zstd.SpeedDefault,
	})
	if err != nil {
		// the only errors are about values that have too little in common, they are compressed without a dictionary
		return nil, nil //nolint:nilerr // see above
	}
	return newDictionary(raw)
}

// sample adds values from all over the block. It reads only their leaves, not the whole block
func (r *Reader) sample(ctx context.Context, count int, s *samples) error {
	// a small block has fewer entries than there are positions
	seen := make(map[string]struct{})
	misses := 0
	for n := range count {
		if s.size >= s.limit || misses == maxMisses {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		before := len(s.values)
		if err := r.sampleAt(spread(n), seen, s); err != nil {
			return err
		}
		misses++
		if len(s.values) != before {
			misses = 0
		}
	}
	return nil
}

func (r *Reader) sampleAt(position float64, seen map[string]struct{}, s *samples) error {
	// next returns the entry at the position, which becomes the one inside of the entry
	next := func(p *page) int {
		position *= float64(p.count)
		i := min(int(position), p.count-1)
		position -= float64(i)
		return i
	}

	current := &r.root
	for level := range r.levels {
		offset, size, err := current.child(next(current))
		if err != nil {
			return err
		}
		f, err := r.load(offset, size, level+1 < r.levels)
		if err != nil {
			return err
		}
		// at most one page for every level until the value is copied
		defer r.cache.release(f)
		current = &f.page
	}

	i := next(current)
	suffix, _, err := current.entry(i)
	if err != nil {
		return err
	}
	key := current.key(suffix)
	if _, ok := seen[key]; ok {
		return nil
	}
	seen[key] = struct{}{}

	rec, err := current.record(i)
	if err != nil {
		return err
	}
	if rec.apart {
		if rec.ref.size > maxZstdDictionarySize {
			return nil
		}
		if rec.value, err = r.readValue(rec.ref, nil); err != nil {
			return err
		}
	}
	d, err := r.dictionaryOf(rec)
	if err != nil {
		return err
	}
	return s.add(rec, d)
}

// sampleChanges finds the rows by their row ID, so it does not read the whole merge log
func sampleChanges(ctx context.Context, opts CompactOptions, count int, s *samples) error {
	db, err := openMergeLog(opts.MergeLogPath)
	if err != nil {
		return err
	}
	return errors.Join(sampleRows(ctx, db, opts.Keyspace, count, s), db.Close())
}

func sampleRows(ctx context.Context, db *sql.DB, keyspace string, count int, s *samples) error {
	var rows sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT max(rowid) FROM kvs").Scan(&rows); err != nil {
		return fmt.Errorf("counting changes: %w", err)
	}

	stmt, err := db.PrepareContext(ctx,
		"SELECT value, compression FROM kvs WHERE rowid = ? AND keyspace = ? AND NOT is_deleted AND length(value) <= ?")
	if err != nil {
		return fmt.Errorf("preparing: %w", err)
	}
	defer stmt.Close() //nolint:errcheck // closed with the database

	for n := range min(int64(count), rows.Int64) {
		if s.size >= s.limit {
			return nil
		}

		// all of them when there are few
		row := n + 1
		if rows.Int64 > int64(count) {
			row = 1 + int64(spread(int(n))*float64(rows.Int64))
		}
		var rec record
		err = stmt.QueryRowContext(ctx, row, keyspace, maxZstdDictionarySize).Scan(&rec.value, &rec.compression)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading change: %w", err)
		}
		if rec.compression > compression.S2 {
			return fmt.Errorf("unknown compression type: %d", uint8(rec.compression))
		}
		if err = s.add(rec, nil); err != nil {
			return err
		}
	}
	return nil
}
