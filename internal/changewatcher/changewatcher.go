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
	"github.com/0xB1a60/morodb/internal/periodicsync"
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

	// periodicSyncer is nil when it is disabled
	periodicSyncer *periodicsync.Client

	pullInterval time.Duration
	sendTimeout  time.Duration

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

	// contextFuncs has one for every consumer, until its context function has returned or will never run
	contextFuncs sync.WaitGroup

	awaitingMu sync.Mutex
	// awaiting has the consumers with results that are not taken yet, ordered by deadline.
	// A consumer is in it once, no matter how many results are pending
	awaiting []awaitingConsumer

	// startedAt is what the deadlines are relative to
	startedAt time.Time

	// holds at most one pending poll request
	invokeCh chan struct{}

	// holds at most one signal that awaiting is not empty anymore
	awaitCh chan struct{}

	stopCh           chan struct{}
	done             chan struct{}
	sendTimeoutsDone chan struct{}
}

type subscription struct {
	wf types.WatchFilter

	compiledValueFilter *jqf.CompiledFilter

	// key is the consumer id
	consumers map[uint64]*consumer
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

	// Initial is sent before any change, optional
	Initial *types.WatchResult
}

var ErrCannotKeepUp = fmt.Errorf("watcher cannot keep up with updates")

// change is what the consumers of a subscription are sent
type change struct {
	types.WatchResult

	// expiredAt has the times, in unix seconds, at which the last len(expiredAt) values expired.
	// They are not changes, their versions are of when the keys were written
	expiredAt []int64
}

func New(objectStorageClient objectstorage.Client, changelogClient *changelog.Client, lockerClient *locker.Client, vtrackerClient *vtracker.Client,
	periodicSyncer *periodicsync.Client, pullInterval time.Duration, sendTimeout time.Duration) *Client {
	c := &Client{
		objectStorageClient: objectStorageClient,
		vtrackerClient:      vtrackerClient,
		changelogClient:     changelogClient,
		lockerClient:        lockerClient,
		periodicSyncer:      periodicSyncer,
		pullInterval:        pullInterval,
		sendTimeout:         sendTimeout,
		startedAt:           time.Now(),
		subscriptions:       make(map[uint64]subscription),
		rangeSubscriptions:  make(map[uint64]struct{}),
		keyIndex:            newKeyIndex(),
		invokeCh:            make(chan struct{}, 1),
		stopCh:              make(chan struct{}),
		done:                make(chan struct{}),
		awaitCh:             make(chan struct{}, 1),
		sendTimeoutsDone:    make(chan struct{}),
	}
	c.schedule()
	c.scheduleSendTimeouts()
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
				c.sendToConsumers(contentId, change{
					Err: err,
				})
				return
			}

			// no changes, no need to update
			if len(kvs) == 0 {
				return
			}

			c.sendToConsumers(contentId, change{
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
			c.closeConsumerLocked(cons, nil)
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

// Add subscribes to the changes after start, until the context is done. The first results in the channel are the initial
// values, and the changes that a poll has already read past
func (c *Client) Add(ctx context.Context, wf types.WatchFilter, start Start) (<-chan types.WatchResult, error) {
	sub := subscription{
		wf: wf,
	}
	if wf.ValueFilter != nil {
		sub.compiledValueFilter = new(jqf.Compile(*wf.ValueFilter))
	}
	contentId := wf.ContentId()

	missed := types.WatchResult{LowVersion: start.Version}
	for {
		first := make([]types.WatchResult, 0, 2)
		if start.Initial != nil {
			first = append(first, *start.Initial)
		}
		if len(missed.Values) != 0 {
			first = append(first, missed)
		}

		ch, polledVersion := c.tryAdd(ctx, contentId, sub, start, first)
		if ch != nil {
			c.requestPoll()
			return ch, nil
		}

		values, err := c.catchUp(ctx, sub, &start, polledVersion)
		if err != nil {
			return nil, fmt.Errorf("catching up: %w", err)
		}
		missed.Values = append(missed.Values, values...)
		missed.HighVersion = polledVersion
	}
}

// tryAdd adds a consumer that is first sent the given results. It is not added, and the channel is nil,
// when the subscriptions are already read up to a version after its start, which is returned:
// it would miss the changes in between
func (c *Client) tryAdd(ctx context.Context, contentId uint64, sub subscription, start Start, first []types.WatchResult) (<-chan types.WatchResult, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// the polling goroutine closes the consumers under the lock after stopCh is closed,
	// so one added after that would never be closed
	select {
	case <-c.stopCh:
		ch := make(chan types.WatchResult)
		close(ch)
		return ch, 0
	default:
	}

	if c.polledVersion != nil && *c.polledVersion > start.Version {
		return nil, *c.polledVersion
	}

	if _, ok := c.subscriptions[contentId]; !ok {
		sub.consumers = make(map[uint64]*consumer)
		c.subscriptions[contentId] = sub
		c.subscriptionCount.Store(int64(len(c.subscriptions)))

		if sub.isOfKeys() {
			c.keyIndex.add(contentId, sub.wf.Keys)
		} else {
			c.rangeSubscriptions[contentId] = struct{}{}
		}
	}

	cons := &consumer{
		id:           c.lastConsumerId.Add(1),
		contentId:    contentId,
		ch:           make(chan types.WatchResult, maxPendingChanges+len(first)),
		fromVersion:  start.Version,
		subscribedAt: start.Time.Unix(),
	}
	// waits without a goroutine. When the context is already done it runs once the lock is released
	c.contextFuncs.Add(1)
	cons.releaseCtx = context.AfterFunc(ctx, func() {
		defer c.contextFuncs.Done()
		c.closeConsumer(cons, nil)
	})
	c.subscriptions[contentId].consumers[cons.id] = cons
	for _, result := range first {
		c.send(cons, result)
	}
	c.latestFromVersion = max(c.latestFromVersion, start.Version)

	for key, expiry := range start.Expiries {
		c.keyIndex.setExpiry(key, expiry.Version, &expiry.At)
	}
	return cons.ch, 0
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
	<-c.sendTimeoutsDone
	c.contextFuncs.Wait()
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
// A consumer with too many changes that are still not taken cannot keep up and is dropped.
func (c *Client) sendToConsumers(contentId uint64, ch change) {
	var lagging []*consumer

	// sent under the lock, so a consumer is not closed in the middle of a send
	c.mu.RLock()
	for _, cons := range c.subscriptions[contentId].consumers {
		result, ok := resultFor(ch, cons)
		if !ok {
			continue
		}

		if !c.send(cons, result) {
			lagging = append(lagging, cons)
		}
	}
	c.mu.RUnlock()

	if c.periodicSyncer != nil {
		c.periodicSyncer.SkipNextSync()
	}

	for _, cons := range lagging {
		c.closeConsumer(cons, ErrCannotKeepUp)
	}
}

// resultFor returns the part of the change that the consumer does not know yet, false when nothing of it is:
// the changes after its fromVersion, and the keys that expired after it has subscribed
func resultFor(ch change, cons *consumer) (types.WatchResult, bool) {
	// errors are for every consumer
	if ch.Err != nil {
		return ch.WatchResult, true
	}

	isKnownExpiry := func(expiredAt int64) bool {
		return expiredAt < cons.subscribedAt
	}
	if ch.LowVersion >= cons.fromVersion && !slices.ContainsFunc(ch.expiredAt, isKnownExpiry) {
		return ch.WatchResult, true
	}

	firstExpired := len(ch.Values) - len(ch.expiredAt)
	values := make([]types.WatchedKV, 0, len(ch.Values))
	for _, v := range ch.Values[:firstExpired] {
		if v.Version > cons.fromVersion {
			values = append(values, v)
		}
	}
	for i, v := range ch.Values[firstExpired:] {
		if !isKnownExpiry(ch.expiredAt[i]) {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return types.WatchResult{}, false
	}

	return types.WatchResult{
		Values:      values,
		LowVersion:  min(max(ch.LowVersion, cons.fromVersion), ch.HighVersion),
		HighVersion: ch.HighVersion,
	}, true
}

// removeConsumerLocked removes the consumer and its subscription once it has no consumers left. The caller holds mu.
func (c *Client) removeConsumerLocked(cons *consumer) {
	sub := c.subscriptions[cons.contentId]

	delete(sub.consumers, cons.id)
	if len(sub.consumers) != 0 {
		return
	}

	delete(c.subscriptions, cons.contentId)
	if sub.isOfKeys() {
		c.keyIndex.remove(cons.contentId, sub.wf.Keys)
	} else {
		delete(c.rangeSubscriptions, cons.contentId)
	}

	// a map never shrinks, so its memory is released by replacing it
	if len(c.subscriptions) == 0 {
		c.subscriptions = make(map[uint64]subscription)
	}
	c.subscriptionCount.Store(int64(len(c.subscriptions)))
}
