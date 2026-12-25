package changewatcher

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// maxSoughtKeys is the most keys whose changes are read by seeking each of them. With more watched keys the keys that
// changed are listed first, as most of the watched ones have not. It is the limit of keys in a single watch
const maxSoughtKeys = 10_240

// keyChange is a change of a watched key
type keyChange struct {
	kv types.WatchedKV

	// expiresAt is in unix seconds, nil when the key does not expire or has already expired
	expiresAt *int64

	err error
}

func (c *keyChange) key() types.KVGet {
	return types.KVGet{Keyspace: c.kv.Keyspace, Key: c.kv.Key}
}

// pollKeys reads the changes of all the watched keys once, no matter how many subscriptions there are,
// and sends each subscription the ones of its keys, together with the keys that have expired.
// The consumers that were sent nothing for a while are sent a snapshot.
// watchedKeys is nil when there are more than maxSoughtKeys
func (c *Client) pollKeys(ctx context.Context, lowVersion uint64, highVersion uint64, watchedKeys []types.KVGet, now time.Time) {
	var changes []keyChange
	if lowVersion < highVersion {
		read, err := c.readWatchedKeyChanges(ctx, lowVersion, highVersion, watchedKeys, now)
		if err != nil {
			// the expiries are not known without the changes, so the watches cannot go on
			c.dropSubscriptions(c.keySubscriptions(), err)
			return
		}
		changes = read
	}

	pending, failed := c.collectKeyChanges(changes, lowVersion, highVersion, now)
	for contentId, err := range failed {
		c.dropSubscriptions([]uint64{contentId}, err)
	}
	for contentId, ch := range pending {
		c.sendToConsumers(contentId, *ch)
	}
	c.sendIdleSnapshots(highVersion)
}

func (c *Client) readWatchedKeyChanges(ctx context.Context, lowVersion uint64, highVersion uint64, watchedKeys []types.KVGet, now time.Time) ([]keyChange, error) {
	release := c.vtrackerClient.Add(lowVersion)
	defer release()

	if watchedKeys == nil {
		changed := make(map[types.KVGet]struct{})
		err := c.changelogClient.ForEachChangedKey(ctx, lowVersion, highVersion, func(key types.KVGet) {
			c.mu.RLock()
			isWatched := c.keyIndex.has(key)
			c.mu.RUnlock()

			if isWatched {
				changed[key] = struct{}{}
			}
		})
		if err != nil {
			return nil, fmt.Errorf("listing changed keys: %w", err)
		}
		watchedKeys = slices.Collect(maps.Keys(changed))
	}
	return c.readKeyChanges(ctx, lowVersion, highVersion, watchedKeys, now)
}

// readKeyChanges returns the changes of the keys, oldest first
func (c *Client) readKeyChanges(ctx context.Context, lowVersion uint64, highVersion uint64, keys []types.KVGet, now time.Time) ([]keyChange, error) {
	var changes []keyChange
	for chunk := range slices.Chunk(keys, maxSoughtKeys) {
		logChanges, err := c.changelogClient.GetBetweenVersions(ctx, lowVersion, highVersion, nil, chunk)
		if err != nil {
			return nil, err
		}

		changes = slices.Grow(changes, len(logChanges))
		for _, change := range logChanges {
			changes = append(changes, c.resolveKeyChange(ctx, change, now))
		}
	}

	if len(keys) > maxSoughtKeys {
		slices.SortStableFunc(changes, func(a, b keyChange) int {
			return cmp.Compare(a.kv.Version, b.kv.Version)
		})
	}
	return changes, nil
}

// resolveKeyChange turns a change that has already expired into a delete: a consumer that knows an older value
// of the key would otherwise never be told that it is gone
func (c *Client) resolveKeyChange(ctx context.Context, change storage.Change, now time.Time) keyChange {
	kc := keyChange{
		kv: types.WatchedKV{
			Keyspace:  change.Keyspace,
			Key:       change.Key,
			Version:   change.Version,
			IsDeleted: change.IsDeleted,
		},
	}

	if change.ExpiresAt != nil {
		expiresAt, isExpired, err := expiremarker.IsExpired(*change.ExpiresAt, func() (*time.Time, error) {
			return c.changelogClient.GetWriteTimestampByVersion(ctx, change.Version)
		}, now)
		if err != nil {
			kc.err = fmt.Errorf("resolving expires at of %s/%s: %w", change.Keyspace, change.Key, err)
			return kc
		}

		if isExpired {
			kc.kv.IsDeleted = true
			return kc
		}
		kc.kv.ExpiresAt = expiresAt
		kc.expiresAt = new(expiresAt.Unix())
	}

	value, err := c.changelogClient.ApplyWriteTimestamps(ctx, change)
	if err != nil {
		kc.err = fmt.Errorf("applying server timestamps: %w", err)
		return kc
	}
	kc.kv.Value = value
	return kc
}

// collectKeyChanges updates the expiries of the changed keys and groups the changes and the expired keys
// by the content-id of their subscriptions. The subscriptions in the second result have a change that could not be read
func (c *Client) collectKeyChanges(changes []keyChange, lowVersion uint64, highVersion uint64, now time.Time) (map[uint64]*change, map[uint64]error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	postponeExpiries := c.latestFromVersion > highVersion
	if !postponeExpiries {
		c.sentExpiries = sentExpiries{until: now, lastConsumerId: c.lastConsumerId.Load()}
	}

	pending := make(map[uint64]*change)
	pendingOf := func(contentId uint64) *change {
		ch, ok := pending[contentId]
		if !ok {
			ch = &change{lowVersion: lowVersion, highVersion: highVersion, sentExpiries: c.sentExpiries}
			pending[contentId] = ch
		}
		return ch
	}

	failed := make(map[uint64]error)
	for _, kc := range changes {
		if kc.err != nil {
			c.keyIndex.forEachSubscription(kc.key(), func(contentId uint64) {
				failed[contentId] = kc.err
			})
			continue
		}

		c.keyIndex.setExpiry(kc.key(), kc.kv.Version, kc.expiresAt)
		c.keyIndex.forEachSubscription(kc.key(), func(contentId uint64) {
			ch := pendingOf(contentId)
			ch.values = append(ch.values, kc.kv)
		})
	}

	if postponeExpiries {
		// a consumer started from a version that is not read yet, in which an expired key could be set again
		c.requestPoll()
	} else {
		for {
			key, expiry, ok := c.keyIndex.popExpired(now)
			if !ok {
				break
			}

			c.keyIndex.forEachSubscription(key, func(contentId uint64) {
				ch := pendingOf(contentId)
				ch.values = append(ch.values, expiredKV(key, expiry))
				ch.expiredAt = append(ch.expiredAt, expiry.At)
			})
		}
	}

	for contentId := range failed {
		delete(pending, contentId)
	}
	return pending, failed
}

// expiredKV is the delete that is sent for a key that has expired
func expiredKV(key types.KVGet, expiry Expiry) types.WatchedKV {
	return types.WatchedKV{
		Keyspace:  key.Keyspace,
		Key:       key.Key,
		Version:   expiry.Version,
		IsDeleted: true,
	}
}

func (c *Client) keySubscriptions() []uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()

	contentIds := make([]uint64, 0, len(c.subscriptions)-len(c.rangeSubscriptions))
	for contentId, sub := range c.subscriptions {
		if sub.isOfKeys() {
			contentIds = append(contentIds, contentId)
		}
	}
	return contentIds
}

// dropSubscriptions sends the error to all the consumers of the subscriptions and closes them
func (c *Client) dropSubscriptions(contentIds []uint64, err error) {
	for _, contentId := range contentIds {
		c.mu.RLock()
		consumers := slices.Collect(maps.Values(c.subscriptions[contentId].consumers))
		c.mu.RUnlock()

		for _, cons := range consumers {
			c.closeConsumer(cons, err)
		}
	}
}
