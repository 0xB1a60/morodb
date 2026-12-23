package debouncer

import (
	"log"
	"sync"
	"time"
)

type Debouncer struct {
	mu      sync.Mutex
	timer   *time.Timer
	fn      func()
	wait    time.Duration
	maxWait time.Duration

	pending bool
	first   time.Time // time of the first Do() in the current window
	gen     uint64    // invalidates stale timer callbacks

	closed bool
	// timer callbacks that passed the generation check and run fn, Close waits for them
	running sync.WaitGroup
}

func New(wait, maxWait time.Duration, fn func()) Debouncer {
	if maxWait == 0 {
		log.Panic("BUG: maxWait must not be zero")
	}

	if wait < 0 {
		log.Panic("BUG: wait must not be negative")
	}

	if wait > maxWait {
		log.Panic("BUG: wait must not be greater than maxWait")
	}

	if fn == nil {
		log.Panic("BUG: fn must not be nil")
	}

	return Debouncer{fn: fn, wait: wait, maxWait: maxWait}
}

// Do schedules fn to run after wait, resetting any pending call,
// but never later than maxWait after the first pending call.
func (d *Debouncer) Do() {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return
	}

	now := time.Now()
	if !d.pending {
		d.pending = true
		d.first = now
	}

	delay := d.wait
	if d.maxWait > 0 {
		if remaining := d.maxWait - now.Sub(d.first); remaining < delay {
			delay = remaining
		}
	}
	if delay < 0 {
		delay = 0
	}

	if d.timer != nil {
		d.timer.Stop()
	}
	d.gen++
	gen := d.gen
	d.timer = time.AfterFunc(delay, func() { d.fire(gen) })
}

func (d *Debouncer) fire(gen uint64) {
	d.mu.Lock()
	if d.closed || gen != d.gen || !d.pending { // superseded by a newer Do/Flush/Close
		d.mu.Unlock()
		return
	}
	d.pending = false
	d.timer = nil
	d.running.Add(1)
	d.mu.Unlock()

	defer d.running.Done()
	d.fn() // run outside the lock so fn can safely call Do()
}

// Flush runs fn immediately, even if no call is pending, and cancels the timer.
func (d *Debouncer) Flush() {
	d.mu.Lock()
	if !d.pending {
		d.mu.Unlock()
		d.fn() // run outside the lock so fn can safely call Do()
		return
	}
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.gen++
	d.pending = false
	d.mu.Unlock()

	d.fn()
}

// Close cancels the timer, waits for a call the timer already started, then runs fn one last time,
// so no call of fn outlives it. Do does nothing after Close, and fn must not call Close.
func (d *Debouncer) Close() {
	d.mu.Lock()
	d.closed = true
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.gen++
	d.pending = false
	d.mu.Unlock()

	d.running.Wait()
	d.fn()
}
