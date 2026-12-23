package changelog

import (
	"context"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// ListActiveKeyspaces returns the keyspaces that have at least one non-deleted key in the log,
// HasExpiring tells whether any of its non-deleted keys has an expiration set.
func (c *Client) ListActiveKeyspaces(ctx context.Context, lowVersion uint64, highVersion uint64) ([]types.ActiveKeyspace, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.ListActiveKeyspaces(ctx, lowVersion, highVersion)
}

// ListKeyspaces returns every keyspace that has a change in the log, including keyspaces with only deleted keys.
// HasDeleted, DeletedCount and HasExpiring cover all changes in the range, not only the latest one of each key,
// so a key that was deleted and then set again is still counted.
func (c *Client) ListKeyspaces(ctx context.Context, lowVersion uint64, highVersion uint64) ([]types.KeyspaceStatus, error) {
	c.syncMu.RLock()
	defer c.syncMu.RUnlock()

	return c.storage.ListKeyspaces(ctx, lowVersion, highVersion)
}
