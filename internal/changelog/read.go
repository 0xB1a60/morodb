package changelog

import (
	"context"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func (c *Client) Get(ctx context.Context, lowVersion uint64, highVersion uint64, keys []types.KVGet) ([]storage.Change, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.Get(ctx, lowVersion, highVersion, keys)
}

func (c *Client) GetKeys(ctx context.Context, lowVersion uint64, highVersion uint64, keys []types.KVGet) ([]storage.KeyChange, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.GetKeys(ctx, lowVersion, highVersion, keys)
}

func (c *Client) GetBetweenVersions(ctx context.Context, lowVersion uint64, highVersion uint64, keyspace *string, keys []types.KVGet) ([]storage.Change, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.GetBetweenVersions(ctx, lowVersion, highVersion, keyspace, keys)
}

// GetVectors returns the vectors of a document at the version it was written
func (c *Client) GetVectors(ctx context.Context, key types.KVGet, version uint64) (vector.ByPath, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.GetVectors(ctx, key, version)
}

// ForEachChangedKey calls fn with the keys changed between the versions, a key changed more than once is repeated
func (c *Client) ForEachChangedKey(ctx context.Context, lowVersion uint64, highVersion uint64, fn func(key types.KVGet)) error {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.ForEachChangedKey(ctx, lowVersion, highVersion, fn)
}

func (c *Client) GetEstimateContentSize(ctx context.Context, lowVersion uint64, highVersion uint64) (int64, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.GetEstimateContentSize(ctx, lowVersion, highVersion)
}
