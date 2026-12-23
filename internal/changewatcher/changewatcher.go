package changewatcher

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/vtracker"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/stopchctx"
)

type Client struct {
	objectStorageClient objectstorage.Client
	vtrackerClient      *vtracker.Client
	changelogClient     *changelog.Client
	lockerClient        *locker.Client

	pullInterval time.Duration

	lastConsumerId atomic.Uint64

	mu sync.RWMutex

	// key is content-id
	subscriptions map[uint64]subscription
	// subscriptionCount mirrors len(subscriptions)
	subscriptionCount atomic.Int64

	// holds at most one pending poll request
	invokeCh chan struct{}

	stopCh chan struct{}
	done   chan struct{}
}

type consumer struct {
	// buffered with a capacity of 1, the sends to it never wait:
	// when the previous change is still in it, the consumer cannot keep up and is dropped
	ch chan Change

	// fromVersion is the latest known version when the consumer subscribed,
	// it receives only the changes after it, even when the subscription is read from an earlier version
	// (shared with the other consumers, or kept from before all of them left)
	fromVersion uint64
}

type subscription struct {
	wf types.WatchFilter

	compiledValueFilter *jqf.CompiledFilter

	// key is the consumer id
	consumers map[uint64]consumer
}

var ErrCannotKeepUp = fmt.Errorf("watcher cannot keep up with updates")

type Change struct {
	Values      []types.WatchedKV
	LowVersion  uint64
	HighVersion uint64

	Err error
}

func New(objectStorageClient objectstorage.Client, changelogClient *changelog.Client, lockerClient *locker.Client, vtrackerClient *vtracker.Client, pullInterval time.Duration) *Client {
	c := &Client{
		objectStorageClient: objectStorageClient,
		vtrackerClient:      vtrackerClient,
		changelogClient:     changelogClient,
		lockerClient:        lockerClient,
		pullInterval:        pullInterval,
		subscriptions:       make(map[uint64]subscription),
		invokeCh:            make(chan struct{}, 1),
		stopCh:              make(chan struct{}),
		done:                make(chan struct{}),
	}
	c.schedule()
	return c
}

func (c *Client) schedule() {
	ticker := time.NewTicker(c.pullInterval)

	// lastPolledVersion is the version the subscriptions were last read up to,
	// nil while there are no subscriptions: the next poll starts from the lowest version of their consumers
	var lastPolledVersion *uint64

	actionFunc := func() {
		c.mu.RLock()
		if c.subscriptionCount.Load() == 0 {
			c.mu.RUnlock()
			lastPolledVersion = nil
			c.lockerClient.RemoveWatcher()
			return
		}

		// shallow: the consumers maps stay shared, sendToConsumers reads them again under the lock
		subscriptions := maps.Clone(c.subscriptions)

		if lastPolledVersion == nil {
			lastPolledVersion = new(lowestFromVersion(subscriptions))
		}
		c.mu.RUnlock()

		ctx, cancelFunc := stopchctx.For(c.stopCh)
		defer cancelFunc()

		sm, err := c.changelogClient.Sync()
		if err != nil {
			slog.ErrorContext(ctx, "err syncing",
				"err", err)
			return
		}

		if *lastPolledVersion == sm.Version {
			return
		}

		var wg sync.WaitGroup

		for contentId, sub := range subscriptions {
			wg.Go(func() {
				kvs, err := c.readChanges(ctx, *lastPolledVersion, sm.Version, sub)
				if err != nil {
					c.sendToConsumers(contentId, Change{
						Err: err,
					})
					return
				}

				// no changes, no need to update
				if len(kvs) == 0 {
					return
				}

				c.sendToConsumers(contentId, Change{
					Values:      kvs,
					LowVersion:  *lastPolledVersion,
					HighVersion: sm.Version,
				})
			})
		}

		wg.Wait()

		lastPolledVersion = &sm.Version
		c.lockerClient.SetWatcher(sm.Version)
	}

	go func() {
		defer close(c.done)
		defer ticker.Stop()

		for {
			select {
			case <-c.stopCh:
				c.closeAllConsumers()
				return
			case <-ticker.C:
				actionFunc()
			case <-c.invokeCh:
				ticker.Reset(c.pullInterval)
				actionFunc()
			}
		}
	}()
}

func (c *Client) closeAllConsumers() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, sub := range c.subscriptions {
		for _, cons := range sub.consumers {
			close(cons.ch)
		}
	}
}

// lowestFromVersion returns the lowest version the consumers of the subscriptions start from
func lowestFromVersion(subscriptions map[uint64]subscription) uint64 {
	lowest := uint64(math.MaxUint64)
	for _, sub := range subscriptions {
		for _, cons := range sub.consumers {
			lowest = min(lowest, cons.fromVersion)
		}
	}
	return lowest
}

func (c *Client) Add(wf types.WatchFilter, version uint64) (<-chan Change, func()) {
	ch := make(chan Change, 1)

	contentId := wf.ContentId()
	consumerId := c.lastConsumerId.Add(1)

	c.mu.Lock()

	// the polling goroutine closes the consumers under the lock after stopCh is closed,
	// so one added after that would never be closed
	select {
	case <-c.stopCh:
		c.mu.Unlock()
		close(ch)
		return ch, func() {}
	default:
	}

	if _, ok := c.subscriptions[contentId]; !ok {
		var compiledValueFilter *jqf.CompiledFilter
		if wf.ValueFilter != nil {
			compiledValueFilter = new(jqf.Compile(*wf.ValueFilter))
		}

		c.subscriptions[contentId] = subscription{
			wf:                  wf,
			compiledValueFilter: compiledValueFilter,
			consumers:           make(map[uint64]consumer),
		}
		c.subscriptionCount.Store(int64(len(c.subscriptions)))
	}
	c.subscriptions[contentId].consumers[consumerId] = consumer{
		ch:          ch,
		fromVersion: version,
	}

	c.mu.Unlock()

	c.requestPoll()

	closeFunc := func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		// a dropped consumer is already removed, and its subscription could be a new one of other consumers since
		c.removeConsumerLocked(contentId, consumerId)
	}

	return ch, closeFunc
}

func (c *Client) NotifyChange() {
	if c.subscriptionCount.Load() == 0 {
		return
	}

	c.requestPoll()
}

// requestPoll asks the polling goroutine to poll now. It never blocks, when a request is already pending
// the next poll covers this one too.
func (c *Client) requestPoll() {
	select {
	case c.invokeCh <- struct{}{}:
	default:
	}
}

func (c *Client) Close() {
	close(c.stopCh)
	<-c.done
}

func (c *Client) readChanges(ctx context.Context, lowVersion uint64, highVersion uint64, sb subscription) ([]types.WatchedKV, error) {
	release := c.vtrackerClient.Add(lowVersion)
	defer release()

	logChanges, err := c.changelogClient.GetBetweenVersions(ctx, lowVersion, highVersion, sb.wf.Keyspace, sb.wf.Keys)
	if err != nil {
		return nil, err
	}

	currentServerTime := c.objectStorageClient.ServerTime()

	evalCtx := jqf.EvalContext{
		Now: currentServerTime,
	}

	kvs := make([]types.WatchedKV, 0, len(logChanges))
	for _, change := range logChanges {
		value, err := c.changelogClient.ApplyWriteTimestamps(ctx, change)
		if err != nil {
			return nil, fmt.Errorf("applying server timestamps: %w", err)
		}

		var expiresAt *time.Time
		if change.ExpiresAt != nil {
			resolvedExpiresAt, isExpired, err := expiremarker.IsExpired(*change.ExpiresAt, func() (*time.Time, error) {
				return c.changelogClient.GetWriteTimestampByVersion(ctx, change.Version)
			}, currentServerTime)
			if err != nil {
				return nil, fmt.Errorf("resolving expires at of %s/%s: %w", change.Keyspace, change.Key, err)
			}

			if isExpired {
				continue
			}
			expiresAt = resolvedExpiresAt
		}

		if sb.compiledValueFilter != nil {
			root := gjson.Parse(primitive.BytesToString(value))
			if !sb.compiledValueFilter.Apply(root, evalCtx) {
				compression.Reuse(value)
				continue
			}
		}

		kvs = append(kvs, types.WatchedKV{
			Keyspace:  change.Keyspace,
			Key:       change.Key,
			Value:     value,
			Version:   change.Version,
			IsDeleted: change.IsDeleted,
			ExpiresAt: expiresAt,
		})
	}
	return kvs, nil
}

// sendToConsumers sends the change to the consumers of the subscription without waiting for them,
// so a slow consumer never delays the others (or the next changes).
// A consumer whose previous change is still not taken cannot keep up and is dropped.
func (c *Client) sendToConsumers(contentId uint64, change Change) {
	var lagging []uint64

	// sent under the lock, so a consumer is not closed in the middle of a send
	c.mu.RLock()
	if sb, ok := c.subscriptions[contentId]; ok {
		for consumerId, cnsmr := range sb.consumers {
			consumerChange, ok := changeFrom(change, cnsmr.fromVersion)
			if !ok {
				continue
			}

			select {
			case cnsmr.ch <- consumerChange:
			default:
				lagging = append(lagging, consumerId)
			}
		}
	}
	c.mu.RUnlock()

	for _, consumerId := range lagging {
		c.dropConsumer(contentId, consumerId)
	}
}

// changeFrom returns the part of the change after fromVersion, false when nothing of it is
func changeFrom(change Change, fromVersion uint64) (Change, bool) {
	// errors are for every consumer
	if change.Err != nil || change.LowVersion >= fromVersion {
		return change, true
	}

	values := make([]types.WatchedKV, 0, len(change.Values))
	for _, v := range change.Values {
		if v.Version > fromVersion {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return Change{}, false
	}

	return Change{
		Values:      values,
		LowVersion:  fromVersion,
		HighVersion: change.HighVersion,
	}, true
}

// removeConsumerLocked removes the consumer and its subscription once it has no consumers left,
// false when the consumer is not there. The caller holds mu.
func (c *Client) removeConsumerLocked(contentId uint64, consumerId uint64) (consumer, bool) {
	sub, ok := c.subscriptions[contentId]
	if !ok {
		return consumer{}, false
	}

	cons, ok := sub.consumers[consumerId]
	if !ok {
		return consumer{}, false
	}

	delete(sub.consumers, consumerId)
	if len(sub.consumers) == 0 {
		delete(c.subscriptions, contentId)
		c.subscriptionCount.Store(int64(len(c.subscriptions)))
	}
	return cons, true
}

// dropConsumer replaces the pending change of the consumer with ErrCannotKeepUp and closes it
func (c *Client) dropConsumer(contentId uint64, consumerId uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// it could have left after the failed send
	cnsmr, ok := c.removeConsumerLocked(contentId, consumerId)
	if !ok {
		return
	}

	// nobody else sends while the lock is held, so after the pending change is taken out there is room for the error
	select {
	case <-cnsmr.ch:
	default:
	}
	cnsmr.ch <- Change{
		Err: ErrCannotKeepUp,
	}
	close(cnsmr.ch)
}
