package block

import (
	"fmt"
	"log"

	"github.com/cespare/xxhash/v2"
	"github.com/elastic/go-freelru"
	"golang.org/x/sync/singleflight"
)

type onDemandLoader struct {
	cache *freelru.ShardedLRU[string, *dbHandle]

	group singleflight.Group
}

func hashKey(s string) uint32 {
	return uint32(xxhash.Sum64String(s))
}

func newOnDemandLoader(capacity uint32) *onDemandLoader {
	size := uint32(float64(capacity) * 1.25) // 25% extra space for fewer collisions

	const shards = 8
	lru, err := freelru.NewShardedWithSize[string, *dbHandle](shards, capacity, size, hashKey)
	if err != nil {
		// not reachable as capacity comes from the outside and is already checked
		log.Panicf("BUG: creating block loader lru: %v", err)
	}

	lru.SetOnEvict(func(_ string, db *dbHandle) {
		db.evict()
	})

	return &onDemandLoader{
		cache: lru,
	}
}

func (l *onDemandLoader) Get(filepath string, loadDB func() (*dbHandle, error)) (*dbHandle, error) {
	// an evicted handle returned here is harmless, its tryOpen fails and openDB loads the block again
	if val, ok := l.cache.Get(filepath); ok {
		return val, nil
	}

	val, err, _ := l.group.Do(filepath, func() (any, error) {
		// Double-check in case another goroutine populated it while we waited
		// to acquire the singleflight slot.
		if val, ok := l.cache.Get(filepath); ok && !val.isEvicted() {
			return val, nil
		}

		db, err := loadDB()
		if err != nil {
			return nil, fmt.Errorf("loading db: %w", err)
		}
		l.cache.Add(filepath, db)
		return db, nil
	})
	if err != nil {
		return nil, err
	}
	return val.(*dbHandle), nil
}

// Remove closes the database of the file, a handle in use is closed by its last reader
func (l *onDemandLoader) Remove(filepath string) {
	l.cache.Remove(filepath)
}

func (l *onDemandLoader) Purge() {
	l.cache.Purge()
}
