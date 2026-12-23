package presenceiter

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog"
)

// PresenceIter reports whether a keyspace still has a live key:
// a block key that has not expired and whose latest log change is neither a delete nor expired.
//
// Walks the keys of every block in order and stops at the first live one.
type PresenceIter struct {
	serverTime time.Time

	logChecker *logChecker

	blocks []*block.ReadBlock
}

func New(ctx context.Context, serverTime time.Time, md changelog.StorageMetadata, keyspace string, changelogClient *changelog.Client, blocks []*block.ReadBlock) (*PresenceIter, error) {
	checker, err := openLogChecker(ctx, md.LowVersion, md.Version, keyspace, changelogClient)
	if err != nil {
		return nil, fmt.Errorf("opening log checker: %w", err)
	}

	return &PresenceIter{
		serverTime: serverTime,
		logChecker: checker,
		blocks:     blocks,
	}, nil
}

func (it *PresenceIter) IsEmpty(ctx context.Context) (bool, error) {
	for _, readBlock := range it.blocks {
		cursor, err := openBlockCursor(ctx, readBlock)
		if err != nil {
			return false, fmt.Errorf("opening block cursor: %w", err)
		}

		hasLiveKey, err := it.hasLiveKey(ctx, cursor)
		if closeErr := cursor.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("closing block cursor: %w", closeErr))
		}
		if err != nil {
			return false, err
		}

		if hasLiveKey {
			return false, nil
		}
	}
	return true, nil
}

// hasLiveKey reports whether the block has a key that has not expired and that the log has not deleted or expired.
func (it *PresenceIter) hasLiveKey(ctx context.Context, cursor *blockCursor) (bool, error) {
	for {
		key, ok, err := cursor.next(it.serverTime)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}

		isDeletedOrExpired, err := it.logChecker.isDeletedOrExpired(ctx, it.serverTime, key)
		if err != nil {
			return false, err
		}
		if !isDeletedOrExpired {
			return true, nil
		}
	}
}

func (it *PresenceIter) Close() error {
	if err := it.logChecker.Close(); err != nil {
		return fmt.Errorf("closing log checker: %w", err)
	}
	return nil
}
