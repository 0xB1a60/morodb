package vtracker

import (
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/0xB1a60/morodb/internal/primitive"
)

type Client struct {
	// version -> occurrences
	versions primitive.SyncMap[uint64, *atomic.Int64]

	// mu does NOT protect access to the sync.Map itself (sync.Map is already
	// safe for concurrent use). It protects a different invariant: that
	// GetAll' "load count, then delete if zero" sequence in GetAll
	// can't race with a concurrent Add/release call incrementing that
	// same entry from zero.
	//
	// Counter-intuitively, Add and the release closure take RLock,
	// while GetAll takes the exclusive Lock. This is deliberate, not a
	// mistake: RWMutex's write lock excludes all RLock holders, so taking
	// Lock in GetAll guarantees no Add/release call is in flight while
	// we scan and delete zeroed entries. If GetAll is ever changed to
	// use RLock instead of Lock, this guarantee is lost and the delete
	// becomes racy again (Delete is unsafe on its own — see below).
	mu sync.RWMutex

	stopCh chan struct{}
	done   chan struct{}
}

func New() *Client {
	c := &Client{
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
	}

	go c.cleanup()

	return c
}

func (c *Client) Add(key uint64) func() {
	c.mu.RLock()
	defer c.mu.RUnlock()

	actual, ok := c.versions.Load(key)
	if !ok {
		actual, _ = c.versions.LoadOrStore(key, &atomic.Int64{})
	}
	actual.Add(1)
	return func() {
		c.mu.RLock()
		defer c.mu.RUnlock()

		if actual.Add(-1) < 0 {
			log.Panic("BUG: vtracker: release called more than once")
		}
	}
}

func (c *Client) GetAll() []uint64 {
	keys := make([]uint64, 0)
	c.versions.Range(func(key uint64, value *atomic.Int64) bool {
		if value.Load() != 0 {
			keys = append(keys, key)
		}
		return true
	})

	return keys
}

func (c *Client) Close() {
	close(c.stopCh)
	<-c.done
}

func (c *Client) cleanup() {
	defer close(c.done)

	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.mu.Lock()

			c.versions.Range(func(key uint64, value *atomic.Int64) bool {
				if value.Load() == 0 {
					c.versions.Delete(key)
				}
				return true
			})

			c.mu.Unlock()
		}
	}
}
