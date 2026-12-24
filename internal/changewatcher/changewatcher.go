package changewatcher

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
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

	// rangeSubscriptions has the content-ids of the subscriptions that are not of specific keys,
	// each of them is read on its own
	rangeSubscriptions map[uint64]struct{}

	// keyIndex has the keys of the other subscriptions, which are all read together
	keyIndex *keyIndex

	// polledVersion is the version up to which the subscriptions are read, set before the reading starts.
	// It is nil while there are no subscriptions: the next poll starts from the lowest version of their consumers
	polledVersion *uint64

	// latestFromVersion is the highest version a consumer has started from
	latestFromVersion uint64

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

	// subscribedAt is in unix seconds, the keys that had expired before it were already missing for the consumer
	subscribedAt int64
}

type subscription struct {
	wf types.WatchFilter

	compiledValueFilter *jqf.CompiledFilter

	// key is the consumer id
	consumers map[uint64]consumer
}

func (s *subscription) isOfKeys() bool {
	return len(s.wf.Keys) != 0
}

// Start is the state a consumer already knows
type Start struct {
	Version uint64

	// Time is the server time from before Expiries were read
	Time time.Time

	// Expiries of the watched keys at Version, only for a filter of specific keys.
	// The keys that do not expire are left out
	Expiries map[types.KVGet]Expiry
}

var ErrCannotKeepUp = fmt.Errorf("watcher cannot keep up with updates")

type Change struct {
	Values      []types.WatchedKV
	LowVersion  uint64
	HighVersion uint64

	Err error

	// expiredAt has the times, in unix seconds, at which the last len(expiredAt) values expired.
	// They are not changes, their versions are of when the keys were written
	expiredAt []int64
}

func New(objectStorageClient objectstorage.Client, changelogClient *changelog.Client, lockerClient *locker.Client, vtrackerClient *vtracker.Client, pullInterval time.Duration) *Client {
	c := &Client{
		objectStorageClient: objectStorageClient,
		vtrackerClient:      vtrackerClient,
		changelogClient:     changelogClient,
		lockerClient:        lockerClient,
		pullInterval:        pullInterval,
		subscriptions:       make(map[uint64]subscription),
		rangeSubscriptions:  make(map[uint64]struct{}),
		keyIndex:            newKeyIndex(),
		invokeCh:            make(chan struct{}, 1),
		stopCh:              make(chan struct{}),
		done:                make(chan struct{}),
	}
	c.schedule()
	return c
}

func (c *Client) schedule() {
	ticker := time.NewTicker(c.pullInterval)

	go func() {
		defer close(c.done)
		defer ticker.Stop()

		for {
			select {
			case <-c.stopCh:
				c.closeAllConsumers()
				return
			case <-ticker.C:
				c.poll()
			case <-c.invokeCh:
				ticker.Reset(c.pullInterval)
				c.poll()
			}
		}
	}()
}

func (c *Client) poll() {
	c.mu.Lock()
	if len(c.subscriptions) == 0 {
		c.polledVersion = nil
		c.mu.Unlock()
		c.lockerClient.RemoveWatcher()
		return
	}
	c.mu.Unlock()

	ctx, cancelFunc := stopchctx.For(c.stopCh)
	defer cancelFunc()

	sm, err := c.changelogClient.Sync()
	if err != nil {
		slog.ErrorContext(ctx, "err syncing",
			"err", err)
		return
	}
	highVersion := sm.Version
	now := c.objectStorageClient.ServerTime()

	var rangeSubscriptions map[uint64]subscription
	var watchedKeys []types.KVGet

	c.mu.Lock()
	if c.polledVersion == nil {
		c.polledVersion = new(min(c.lowestFromVersionLocked(), highVersion))
	}
	lowVersion := *c.polledVersion
	hasChanges := lowVersion < highVersion
	if hasChanges {
		// a consumer added from now on catches up to this version on its own
		c.polledVersion = &highVersion

		// the consumers maps stay shared, sendToConsumers reads them again under the lock
		rangeSubscriptions = make(map[uint64]subscription, len(c.rangeSubscriptions))
		for contentId := range c.rangeSubscriptions {
			rangeSubscriptions[contentId] = c.subscriptions[contentId]
		}

		if len(c.keyIndex.keys) <= maxSoughtKeys {
			watchedKeys = slices.AppendSeq(make([]types.KVGet, 0, len(c.keyIndex.keys)), maps.Keys(c.keyIndex.keys))
		}
	}
	hasKeys := len(c.keyIndex.keys) != 0
	c.mu.Unlock()

	var wg sync.WaitGroup

	if hasKeys {
		wg.Go(func() {
			c.pollKeys(ctx, lowVersion, highVersion, watchedKeys, now)
		})
	}

	for contentId, sub := range rangeSubscriptions {
		wg.Go(func() {
			kvs, err := c.readChanges(ctx, lowVersion, highVersion, sub)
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
				LowVersion:  lowVersion,
				HighVersion: highVersion,
			})
		})
	}

	wg.Wait()

	if hasChanges {
		c.lockerClient.SetWatcher(highVersion)
	}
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

// lowestFromVersionLocked returns the lowest version the consumers start from. The caller holds mu.
func (c *Client) lowestFromVersionLocked() uint64 {
	lowest := uint64(math.MaxUint64)
	for _, sub := range c.subscriptions {
		for _, cons := range sub.consumers {
			lowest = min(lowest, cons.fromVersion)
		}
	}
	return lowest
}

// Add subscribes to the changes after start. When a poll has already read past it, the changes in between
// are returned (nil when there are none), they come before the ones in the channel
func (c *Client) Add(ctx context.Context, wf types.WatchFilter, start Start) (<-chan Change, *Change, func(), error) {
	sub := subscription{
		wf: wf,
	}
	if wf.ValueFilter != nil {
		sub.compiledValueFilter = new(jqf.Compile(*wf.ValueFilter))
	}

	contentId := wf.ContentId()
	consumerId := c.lastConsumerId.Add(1)
	ch := make(chan Change, 1)

	missed := Change{LowVersion: start.Version}
	for {
		polledVersion, ok := c.tryAdd(contentId, consumerId, ch, sub, start)
		if ok {
			break
		}

		values, err := c.catchUp(ctx, sub, &start, polledVersion)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("catching up: %w", err)
		}
		missed.Values = append(missed.Values, values...)
		missed.HighVersion = polledVersion
	}

	c.requestPoll()

	closeFunc := func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		// a dropped consumer is already removed, and its subscription could be a new one of other consumers since
		c.removeConsumerLocked(contentId, consumerId)
	}

	if len(missed.Values) == 0 {
		return ch, nil, closeFunc, nil
	}
	return ch, &missed, closeFunc, nil
}

// tryAdd adds the consumer, false when the subscriptions are already read up to a version after its start,
// which is returned: it would miss the changes in between
func (c *Client) tryAdd(contentId uint64, consumerId uint64, ch chan Change, sub subscription, start Start) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// the polling goroutine closes the consumers under the lock after stopCh is closed,
	// so one added after that would never be closed
	select {
	case <-c.stopCh:
		close(ch)
		return 0, true
	default:
	}

	if c.polledVersion != nil && *c.polledVersion > start.Version {
		return *c.polledVersion, false
	}

	if _, ok := c.subscriptions[contentId]; !ok {
		sub.consumers = make(map[uint64]consumer)
		c.subscriptions[contentId] = sub
		c.subscriptionCount.Store(int64(len(c.subscriptions)))

		if sub.isOfKeys() {
			c.keyIndex.add(contentId, sub.wf.Keys)
		} else {
			c.rangeSubscriptions[contentId] = struct{}{}
		}
	}
	c.subscriptions[contentId].consumers[consumerId] = consumer{
		ch:           ch,
		fromVersion:  start.Version,
		subscribedAt: start.Time.Unix(),
	}
	c.latestFromVersion = max(c.latestFromVersion, start.Version)

	for key, expiry := range start.Expiries {
		c.keyIndex.setExpiry(key, expiry.Version, &expiry.At)
	}
	return 0, true
}

// catchUp reads the changes after start up to the version, and moves start to it
func (c *Client) catchUp(ctx context.Context, sub subscription, start *Start, version uint64) ([]types.WatchedKV, error) {
	if !sub.isOfKeys() {
		values, err := c.readChanges(ctx, start.Version, version, sub)
		if err != nil {
			return nil, err
		}
		start.Version = version
		return values, nil
	}

	release := c.vtrackerClient.Add(start.Version)
	defer release()

	changes, err := c.readKeyChanges(ctx, start.Version, version, sub.wf.Keys, c.objectStorageClient.ServerTime())
	if err != nil {
		return nil, err
	}

	values := make([]types.WatchedKV, 0, len(changes))
	for _, kc := range changes {
		if kc.err != nil {
			return nil, kc.err
		}
		values = append(values, kc.kv)

		if kc.expiresAt == nil {
			delete(start.Expiries, kc.key())
			continue
		}
		if start.Expiries == nil {
			start.Expiries = make(map[types.KVGet]Expiry)
		}
		start.Expiries[kc.key()] = Expiry{Version: kc.kv.Version, At: *kc.expiresAt}
	}
	start.Version = version
	return values, nil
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

// readChanges reads the changes of a subscription that is not of specific keys
func (c *Client) readChanges(ctx context.Context, lowVersion uint64, highVersion uint64, sb subscription) ([]types.WatchedKV, error) {
	release := c.vtrackerClient.Add(lowVersion)
	defer release()

	logChanges, err := c.changelogClient.GetBetweenVersions(ctx, lowVersion, highVersion, sb.wf.Keyspace, nil)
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
			consumerChange, ok := changeFrom(change, cnsmr)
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
		c.dropConsumer(contentId, consumerId, ErrCannotKeepUp)
	}
}

// changeFrom returns the part of the change that the consumer does not know yet, false when nothing of it is:
// the changes after its fromVersion, and the keys that expired after it has subscribed
func changeFrom(change Change, cnsmr consumer) (Change, bool) {
	// errors are for every consumer
	if change.Err != nil {
		return change, true
	}

	isKnownExpiry := func(expiredAt int64) bool {
		return expiredAt < cnsmr.subscribedAt
	}
	if change.LowVersion >= cnsmr.fromVersion && !slices.ContainsFunc(change.expiredAt, isKnownExpiry) {
		return change, true
	}

	firstExpired := len(change.Values) - len(change.expiredAt)
	values := make([]types.WatchedKV, 0, len(change.Values))
	for _, v := range change.Values[:firstExpired] {
		if v.Version > cnsmr.fromVersion {
			values = append(values, v)
		}
	}
	for i, v := range change.Values[firstExpired:] {
		if !isKnownExpiry(change.expiredAt[i]) {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return Change{}, false
	}

	return Change{
		Values:      values,
		LowVersion:  min(max(change.LowVersion, cnsmr.fromVersion), change.HighVersion),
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
		if sub.isOfKeys() {
			c.keyIndex.remove(contentId, sub.wf.Keys)
		} else {
			delete(c.rangeSubscriptions, contentId)
		}

		// a map never shrinks, so its memory is released by replacing it
		if len(c.subscriptions) == 0 {
			c.subscriptions = make(map[uint64]subscription)
		}
		c.subscriptionCount.Store(int64(len(c.subscriptions)))
	}
	return cons, true
}

// dropConsumer replaces the pending change of the consumer with the error and closes it
func (c *Client) dropConsumer(contentId uint64, consumerId uint64, err error) {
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
		Err: err,
	}
	close(cnsmr.ch)
}
