package mergeiter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/vectorsearch"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type Options struct {
	Keyspace string

	// StartKey is exclusive, the iteration starts after it
	StartKey *string

	// MaxVersion is inclusive, newer changelog versions are not seen
	MaxVersion *uint64

	// ServerTime decides which keys are expired
	ServerTime time.Time

	// ValueFilter reports whether a value is returned, nil returns all of them.
	// The value and the vectors are valid only during the call
	ValueFilter func(value []byte, vectors vectorsearch.Document) bool

	// VectorPaths are the vectors that the filter gets, each of them once
	VectorPaths []string

	// RequiredVectors are conditions of which a document has to fulfill at least one to pass the filter.
	// Without them, every document is read
	RequiredVectors []jqf.VectorCondition
}

type MergeIter struct {
	changelogClient *changelog.Client

	readBlocks []*block.ReadBlock

	// blockIdx is the position of currentBlockCursor in readBlocks,
	// the next block is found by it and not by the keys, as an exhausted cursor has no reliable key
	blockIdx           int
	currentBlockCursor *blockCursor

	logCursor *logCursor

	opts Options
}

func New(ctx context.Context, md changelog.StorageMetadata, changelogClient *changelog.Client, readBlocks []*block.ReadBlock, opts Options) (*MergeIter, error) {
	it := &MergeIter{
		changelogClient: changelogClient,
		readBlocks:      readBlocks,
		opts:            opts,
	}

	// blocks are already sorted, skip the ones before the start key
	startIdx := 0
	if opts.StartKey != nil {
		startIdx = sort.Search(len(readBlocks), func(i int) bool {
			return *opts.StartKey <= readBlocks[i].High
		})
	}

	if err := it.openBlockFrom(ctx, startIdx); err != nil {
		return nil, err
	}

	cursor, err := openLogCursor(ctx, md.LowVersion, changelogClient.Storage(), opts)
	if err != nil {
		formattedErr := fmt.Errorf("opening log cursor: %w", err)
		if it.currentBlockCursor != nil {
			if blockErr := it.currentBlockCursor.Close(); blockErr != nil {
				return nil, errors.Join(formattedErr, blockErr)
			}
		}
		return nil, formattedErr
	}
	it.logCursor = cursor

	return it, nil
}

// openBlockFrom opens the first block from idx with rows, closing the ones without,
// e.g. a block whose last key is the start key.
// When none is left, currentBlockCursor is nil.
func (it *MergeIter) openBlockFrom(ctx context.Context, idx int) error {
	it.currentBlockCursor = nil

	for ; idx < len(it.readBlocks); idx++ {
		cursor, err := openBlockCursor(ctx, it.readBlocks[idx], it.opts)
		if err != nil {
			return fmt.Errorf("opening block cursor: %w", err)
		}

		if !cursor.exhausted {
			it.blockIdx = idx
			it.currentBlockCursor = cursor
			return nil
		}

		if err = cursor.Close(); err != nil {
			return err
		}
	}

	it.blockIdx = len(it.readBlocks)
	return nil
}

// Next returns the next KV, skipping deleted rows silently.
func (it *MergeIter) Next(ctx context.Context) (*types.KV, error) {
	for {
		// the current block is exhausted, move to the next one with rows
		if it.currentBlockCursor != nil && it.currentBlockCursor.exhausted {
			if err := it.currentBlockCursor.Close(); err != nil {
				return nil, err
			}
			if err := it.openBlockFrom(ctx, it.blockIdx+1); err != nil {
				return nil, err
			}
		}

		// Check if all cursors are exhausted
		if it.currentBlockCursor == nil && it.logCursor.exhausted {
			return nil, nil
		}

		var item *types.KV
		var err error
		if it.logIsNext() {
			item, err = it.nextFromLog(ctx)
		} else {
			item, err = it.nextFromBlock()
		}
		if err != nil {
			return nil, err
		}
		if item != nil {
			return item, nil
		}
	}
}

// nextFromLog returns the log cursor row and moves past it, or nil when the row is deleted, expired or filtered out.
func (it *MergeIter) nextFromLog(ctx context.Context) (*types.KV, error) {
	key := it.logCursor.key
	version := it.logCursor.version
	marker := it.logCursor.expiresAt

	if it.logCursor.deleted {
		return nil, it.advanceLog(key)
	}

	var expiresAt *time.Time
	if marker != nil {
		resolved, isExpired, err := expiremarker.IsExpired(*marker, func() (*time.Time, error) {
			return it.changelogClient.GetWriteTimestampByVersion(ctx, version)
		}, it.opts.ServerTime)
		if err != nil {
			return nil, err
		}

		if isExpired {
			return nil, it.advanceLog(key)
		}
		expiresAt = resolved
	}

	// loaded before advancing, the raw value of the cursor is valid only until then
	value, matches, err := it.loadValue(key, it.logCursor.value, it.logCursor.vectors, func(value []byte) ([]byte, error) {
		return it.changelogClient.ApplyWriteTimestamps(ctx, storage.Change{
			Keyspace: it.opts.Keyspace,
			Key:      key,
			Value:    value,
			Version:  version,
			Metadata: it.logCursor.metadata,
		})
	})
	if err != nil {
		return nil, err
	}
	if !matches {
		return nil, it.advanceLog(key)
	}

	item := &types.KV{
		Keyspace:  it.opts.Keyspace,
		Key:       key,
		Version:   version,
		Value:     value,
		ExpiresAt: expiresAt,
	}

	if err = it.advanceLog(key); err != nil {
		return nil, err
	}
	return item, nil
}

// nextFromBlock returns the block cursor row and moves past it, or nil when the row is expired or filtered out.
func (it *MergeIter) nextFromBlock() (*types.KV, error) {
	key := it.currentBlockCursor.key
	version := it.currentBlockCursor.version
	marker := it.currentBlockCursor.expiresAt

	var expiresAt *time.Time
	if marker != nil {
		expiresAt = new(expiremarker.ResolveTime(*marker))
		if it.opts.ServerTime.After(*expiresAt) {
			return nil, it.currentBlockCursor.advance()
		}
	}

	// loaded before advancing, the raw value of the cursor is valid only until then
	value, matches, err := it.loadValue(key, it.currentBlockCursor.value, it.currentBlockCursor.vectors, nil)
	if err != nil {
		return nil, err
	}
	if !matches {
		return nil, it.currentBlockCursor.advance()
	}

	item := &types.KV{
		Keyspace:  it.opts.Keyspace,
		Key:       key,
		Version:   version,
		Value:     value,
		ExpiresAt: expiresAt,
	}

	if err = it.currentBlockCursor.advance(); err != nil {
		return nil, err
	}
	return item, nil
}

// loadValue returns a decompressed copy of a raw value, that stays valid after the cursor moves,
// and whether it matches the filter. A value which does not match is not copied.
// A not nil transform is applied before the filter, it must not modify the value it gets.
func (it *MergeIter) loadValue(key string, raw sql.RawBytes, vectors rowVectors, transform func(value []byte) ([]byte, error)) ([]byte, bool, error) {
	value := []byte(raw)

	var decompressed *compression.ReusableBytes
	if compression.IsCompressed(raw) {
		val, err := compression.Decompress(raw)
		if err != nil {
			return nil, false, fmt.Errorf("decompressing value of key %s: %w", key, err)
		}
		decompressed = val
		value = val.B
	}

	if transform != nil {
		transformed, err := transform(value)
		if err != nil {
			return nil, false, fmt.Errorf("applying server timestamps: %w", err)
		}
		value = transformed
	}

	if it.opts.ValueFilter != nil && !it.opts.ValueFilter(value, vectors.document()) {
		if decompressed != nil {
			decompressed.Reuse()
		}
		return nil, false, nil
	}

	// the value can still be the raw one of the cursor
	if decompressed == nil {
		value = append([]byte(nil), value...)
	}
	return value, true, nil
}

// logIsNext reports whether the log cursor holds the smallest key, deleted log rows included:
// a delete must stay in the order until the block cursor reaches its key,
// otherwise the deleted key is returned from the block.
// On the same key the log wins, as its row is newer than the block one.
func (it *MergeIter) logIsNext() bool {
	if it.logCursor.exhausted {
		return false
	}
	return it.currentBlockCursor == nil || it.logCursor.key <= it.currentBlockCursor.key
}

// advanceLog moves the log cursor past key, and the block cursor too when it is on the same key,
// as the log row replaces the block row.
func (it *MergeIter) advanceLog(key string) error {
	logErr := it.logCursor.advance()

	var blockErr error
	if it.currentBlockCursor != nil && it.currentBlockCursor.key == key {
		blockErr = it.currentBlockCursor.advance()
	}
	return errors.Join(logErr, blockErr)
}

// Close releases both cursors. It must be called even when the iteration is stopped early.
func (it *MergeIter) Close() error {
	errs := make([]error, 0, 2)
	if it.currentBlockCursor != nil {
		if err := it.currentBlockCursor.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := it.logCursor.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
