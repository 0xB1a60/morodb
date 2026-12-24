package changewatcher

import (
	"container/heap"
	"time"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// Expiry is when the version of a key expires
type Expiry struct {
	Version uint64
	// At is in unix seconds, the precision of the expire times
	At int64
}

func (e Expiry) isExpired(now time.Time) bool {
	return now.After(time.Unix(e.At, 0))
}

// keyIndex finds the subscriptions of a key, and the watched keys that have expired.
// Every key is held once, no matter how many subscriptions watch it, and only the ones that expire have an expiry.
// It is not safe for concurrent use
type keyIndex struct {
	keys map[types.KVGet]*watchedKey

	expiries expiryHeap
}

type watchedKey struct {
	// contentId is the only subscription of the key, used while contentIds is nil:
	// most keys have a single one, which does not need a map
	contentId  uint64
	contentIds map[uint64]struct{}

	// expiry is nil when the key does not expire
	expiry *keyExpiry
}

type keyExpiry struct {
	Expiry

	key types.KVGet

	// index is the position in the heap
	index int
}

func newKeyIndex() *keyIndex {
	return &keyIndex{
		keys: make(map[types.KVGet]*watchedKey),
	}
}

func (ki *keyIndex) add(contentId uint64, keys []types.KVGet) {
	for _, key := range keys {
		wk, ok := ki.keys[key]
		if !ok {
			ki.keys[key] = &watchedKey{contentId: contentId}
			continue
		}

		if wk.contentIds == nil {
			if wk.contentId == contentId {
				continue
			}
			wk.contentIds = map[uint64]struct{}{wk.contentId: {}}
		}
		wk.contentIds[contentId] = struct{}{}
	}
}

func (ki *keyIndex) remove(contentId uint64, keys []types.KVGet) {
	for _, key := range keys {
		wk, ok := ki.keys[key]
		if !ok {
			continue
		}

		if wk.contentIds != nil {
			delete(wk.contentIds, contentId)
			if len(wk.contentIds) != 0 {
				continue
			}
		} else if wk.contentId != contentId {
			continue
		}

		ki.clearExpiry(wk)
		delete(ki.keys, key)
	}

	// a map never shrinks, so its memory is released by replacing it
	if len(ki.keys) == 0 {
		ki.keys = make(map[types.KVGet]*watchedKey)
	}
}

func (ki *keyIndex) has(key types.KVGet) bool {
	_, ok := ki.keys[key]
	return ok
}

func (ki *keyIndex) forEachSubscription(key types.KVGet, fn func(contentId uint64)) {
	wk, ok := ki.keys[key]
	if !ok {
		return
	}

	if wk.contentIds == nil {
		fn(wk.contentId)
		return
	}
	for contentId := range wk.contentIds {
		fn(contentId)
	}
}

// setExpiry sets when the version of the key expires, nil when it does not (or it is deleted).
// It is ignored when a newer version is already known
func (ki *keyIndex) setExpiry(key types.KVGet, version uint64, at *int64) {
	wk, ok := ki.keys[key]
	if !ok {
		return
	}

	if wk.expiry != nil && wk.expiry.Version > version {
		return
	}

	if at == nil {
		ki.clearExpiry(wk)
		return
	}

	if wk.expiry == nil {
		wk.expiry = &keyExpiry{key: key, Version: version, At: *at}
		heap.Push(&ki.expiries, wk.expiry)
		return
	}
	wk.expiry.Expiry = Expiry{Version: version, At: *at}
	heap.Fix(&ki.expiries, wk.expiry.index)
}

func (ki *keyIndex) clearExpiry(wk *watchedKey) {
	if wk.expiry == nil {
		return
	}
	heap.Remove(&ki.expiries, wk.expiry.index)
	wk.expiry = nil
}

// popExpired removes and returns the expiry of a key that has expired, false when there are none left
func (ki *keyIndex) popExpired(now time.Time) (types.KVGet, Expiry, bool) {
	if len(ki.expiries) == 0 || !ki.expiries[0].isExpired(now) {
		return types.KVGet{}, Expiry{}, false
	}

	expired := ki.expiries[0]
	ki.clearExpiry(ki.keys[expired.key])
	return expired.key, expired.Expiry, true
}

// expiryHeap has the key that expires first at the top
type expiryHeap []*keyExpiry

func (h *expiryHeap) Len() int {
	return len(*h)
}

func (h *expiryHeap) Less(i, j int) bool {
	return (*h)[i].At < (*h)[j].At
}

func (h *expiryHeap) Swap(i, j int) {
	expiries := *h
	expiries[i], expiries[j] = expiries[j], expiries[i]
	expiries[i].index = i
	expiries[j].index = j
}

func (h *expiryHeap) Push(x any) {
	expiry := x.(*keyExpiry)
	expiry.index = len(*h)
	*h = append(*h, expiry)
}

func (h *expiryHeap) Pop() any {
	const minShrinkCapacity = 1_024

	old := *h
	last := len(old) - 1
	expiry := old[last]
	old[last] = nil
	*h = old[:last]

	// release the memory after many keys have expired
	if cap(old) > minShrinkCapacity && last < cap(old)/4 {
		*h = append(make(expiryHeap, 0, cap(old)/2), old[:last]...)
	}
	return expiry
}
