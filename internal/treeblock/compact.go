package treeblock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/0xB1a60/morodb/internal/extendedsqlite"
)

type CompactOptions struct {
	Keyspace string

	// Blocks are the paths of the current blocks of the keyspace, ordered by their keys
	Blocks []string

	// MergeLogPath is the merge log, it is only read
	MergeLogPath string

	// keys that expired before it are dropped
	ExpiredBefore time.Time

	// Compression is how the values are stored
	Compression Compression

	// NewDictionary builds a dictionary from the values, even when the current blocks have one. The values which were
	// compressed with that one are compressed again. It is only for CompressionZstdDictionary
	NewDictionary bool

	// BlockSize splits the keys into blocks of about that size
	BlockSize int64

	// NewPath returns the path of the next block to write
	NewPath func() string
}

// Compact merges the changes of a keyspace into its blocks. The blocks and the merge log are read once, in key order,
// and written into new blocks: removing the expired keys, merging, changing the compression, splitting by size,
// counting and hashing all happen in that pass, and only one record is held in memory.
// The files written before an error are left for the caller, as it removes the whole compaction directory
func Compact(ctx context.Context, opts CompactOptions) ([]Output, error) {
	if opts.BlockSize <= 0 {
		return nil, fmt.Errorf("invalid block size: %d", opts.BlockSize)
	}

	changes, err := openChanges(ctx, opts.MergeLogPath, opts.Keyspace)
	if err != nil {
		return nil, err
	}
	defer changes.close(ctx)

	d, err := compactDictionary(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("getting dictionary: %w", err)
	}
	values := &converter{mode: opts.Compression, dictionary: d}

	out := &splitter{opts: opts, dictionary: d}
	defer out.abort()

	// add writes a record of a block or a change
	add := func(key string, rec record, source *dictionary) error {
		if rec.expired(opts.ExpiredBefore) {
			return nil
		}
		converted, convertErr := values.convert(rec, source)
		if convertErr != nil {
			return fmt.Errorf("converting value of key %s: %w", key, convertErr)
		}
		return out.add(key, converted)
	}

	// addChange writes the current change, unless it is a delete, and moves to the next one
	addChange := func() error {
		if !changes.isDeleted {
			if addErr := add(changes.key, changes.rec, nil); addErr != nil {
				return addErr
			}
		}
		return changes.next()
	}

	if err = changes.next(); err != nil {
		return nil, err
	}

	for _, blockPath := range opts.Blocks {
		err = eachRecord(ctx, blockPath, func(key string, rec record, source *dictionary) error {
			for !changes.exhausted && changes.key < key {
				if changeErr := addChange(); changeErr != nil {
					return changeErr
				}
			}
			// the change replaces or deletes the key of the block
			if !changes.exhausted && changes.key == key {
				return addChange()
			}
			return add(key, rec, source)
		})
		if err != nil {
			return nil, fmt.Errorf("merging block %s: %w", blockPath, err)
		}
	}

	for !changes.exhausted {
		if err = addChange(); err != nil {
			return nil, fmt.Errorf("adding the remaining changes: %w", err)
		}
	}
	return out.finish()
}

// compactDictionary returns the dictionary of the new blocks, nil when they do not need one
func compactDictionary(ctx context.Context, opts CompactOptions) (*dictionary, error) {
	if opts.Compression != CompressionKeep && opts.Compression != CompressionZstdDictionary {
		return nil, nil
	}
	if !opts.NewDictionary || opts.Compression == CompressionKeep {
		// with the same one, the values which do not change are copied as they are
		for _, blockPath := range opts.Blocks {
			d, err := blockDictionary(blockPath)
			if err != nil || d != nil {
				return d, err
			}
		}
	}
	if opts.Compression == CompressionKeep {
		return nil, nil
	}
	return newDictionaryFor(ctx, opts)
}

func blockDictionary(blockPath string) (*dictionary, error) {
	r, err := Open(blockPath, 0)
	if err != nil {
		return nil, err
	}
	d, err := r.loadDictionary()
	return d, errors.Join(err, r.Close())
}

// eachRecord calls fn with every record as it is stored, and the dictionary it is compressed with
func eachRecord(ctx context.Context, blockPath string, fn func(key string, rec record, source *dictionary) error) error {
	// read once from the start to the end, a cache would hold only pages that are not read again
	reader, err := Open(blockPath, 0)
	if err != nil {
		return err
	}

	it := reader.Scan(nil)
	for {
		var ok bool
		if ok, err = it.Next(ctx); err != nil || !ok {
			break
		}
		var key string
		var rec record
		if key, rec, err = it.record(); err != nil {
			break
		}
		var source *dictionary
		if source, err = reader.dictionaryOf(rec); err != nil {
			break
		}
		if err = fn(key, rec, source); err != nil {
			break
		}
	}
	return errors.Join(err, reader.Close())
}

// splitter writes the records into blocks of about the block size, the same way the distributor assigns them
type splitter struct {
	opts       CompactOptions
	dictionary *dictionary

	current *writer

	// location of the current block and the size of the records before the next one
	location int64
	total    int64

	last string

	outputs []Output
}

func (s *splitter) add(key string, rec record) error {
	// a block checks the order of its own keys, but not that they are after the ones of the block before it
	if s.total != 0 && key <= s.last {
		return fmt.Errorf("key %q is not after %q", key, s.last)
	}
	s.last = key

	location := s.total / s.opts.BlockSize
	s.total += int64(len(key)+len(rec.value)) + 16

	if s.current != nil && location != s.location {
		if err := s.finishCurrent(); err != nil {
			return err
		}
	}
	s.location = location

	if s.current == nil {
		w, err := create(s.opts.NewPath(), s.dictionary)
		if err != nil {
			return err
		}
		s.current = w
	}
	return s.current.add(key, rec)
}

func (s *splitter) finishCurrent() error {
	output, err := s.current.finish()
	if err != nil {
		return err
	}
	s.current = nil
	s.outputs = append(s.outputs, output)
	return nil
}

func (s *splitter) finish() ([]Output, error) {
	if s.current != nil {
		if err := s.finishCurrent(); err != nil {
			return nil, err
		}
	}
	return s.outputs, nil
}

func (s *splitter) abort() {
	if s.current != nil {
		s.current.abort()
	}
}

// changes are the rows of the merge log of a keyspace in key order, the merge log has one row per key
type changes struct {
	db   *sql.DB
	rows *sql.Rows

	exhausted bool

	key       string
	isDeleted bool

	// the value of rec is valid only until next is called
	rec   record
	value sql.RawBytes
}

func openMergeLog(filePath string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).ReadOnly().Build())
	if err != nil {
		return nil, fmt.Errorf("opening merge log %s: %w", filePath, err)
	}
	return db, nil
}

func openChanges(ctx context.Context, filePath string, keyspace string) (*changes, error) {
	db, err := openMergeLog(filePath)
	if err != nil {
		return nil, err
	}

	rows, err := db.QueryContext(ctx, //nolint:rowserrcheck // checked in next
		"SELECT key, is_deleted, value, version, compression, expires_at FROM kvs WHERE keyspace = ? ORDER BY key", keyspace)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("querying merge log: %w", err), db.Close())
	}
	return &changes{
		db:   db,
		rows: rows,
	}, nil
}

func (c *changes) next() error {
	if !c.rows.Next() {
		c.exhausted = true
		// Next also returns false on an error, without checking Err the changes left would be lost
		if err := c.rows.Err(); err != nil {
			return fmt.Errorf("iterating merge log: %w", err)
		}
		return nil
	}

	var expiresAt sql.NullString
	c.rec = record{}
	if err := c.rows.Scan(&c.key, &c.isDeleted, &c.value, &c.rec.version, &c.rec.compression, &expiresAt); err != nil {
		return fmt.Errorf("scanning merge log: %w", err)
	}
	c.rec.value = c.value

	if expiresAt.Valid {
		// the merge log has every expiration resolved to unix seconds
		seconds, err := strconv.ParseInt(expiresAt.String, 10, 64)
		if err != nil {
			return fmt.Errorf("parsing expiration of key %s: %w", c.key, err)
		}
		c.rec.hasExpiration = true
		c.rec.expiresAt = seconds
	}
	return nil
}

func (c *changes) close(ctx context.Context) {
	if err := errors.Join(c.rows.Close(), c.db.Close()); err != nil {
		// not fatal as the merge log is only read
		slog.ErrorContext(ctx, "err closing merge log",
			"err", err)
	}
}
