package batcher

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"
)

// ErrClosed is returned by Submit after Shutdown.
var ErrClosed = fmt.Errorf("batcher is closed")

// T is the item type, R the shared response type, S the user-defined state
// struct that lives alongside every batch.
type Config[T, R, S any] struct {
	// MaxWait is how long a batch waits, counted from its first submission,
	// before it is flushed.
	MaxWait time.Duration

	// Flush is the single downstream call. It receives all items of the
	// batch (flattened, in arrival order) and the batch's final state.
	// The returned result/error is shared by every caller of the batch.
	// It is required: New panics if it is nil.
	//
	// The items slice is private to this call: it is not shared with any
	// caller, and the batcher never touches it again, so Flush may modify
	// or retain it.
	//
	// A panic in Flush is not recovered: it crashes the process.
	Flush func(ctx context.Context, items []T, state S) (R, error)

	// NewState (optional) creates the initial state of every new batch.
	// If nil, the zero value of S is used.
	NewState func() S

	// ShouldSplit is called for every submission, with the state
	// of the batch the submission is about to join and the incoming items.
	// It is required: New panics if it is nil.
	//
	//   - Return true to close the current batch (it is flushed right away,
	//     without the incoming items) and start the next one with them.
	//   - Return false to keep the incoming items in the current batch.
	//
	// The callback may read and modify *state. Modifications made on a call
	// that returns true apply to the batch being closed. After a split, the
	// callback is called once more against the fresh state of the new batch
	// so it can account for the incoming items; that return value is
	// ignored, because an empty batch cannot be split. The same happens when
	// a submission opens a batch from idle.
	//
	// If the callback (or NewState) panics, the panic propagates out of
	// Submit and the batcher is left as it was before that call, except for
	// modifications the callback already made to the current batch's state.
	//
	// State is never rolled back: if a caller's context is canceled and its
	// items are removed from the pending batch, whatever the callback
	// recorded for that submission stays in the state.
	//
	// The callback runs while the batcher's lock is held: keep it fast and
	// never call back into the Batcher from it.
	ShouldSplit func(state *S, incoming []T) bool
}

type entry[T any] struct {
	id    uint64
	items []T
}

// batch is the shared object all callers of one window wait on.
// result and err are written once, before done is closed.
type batch[T, R, S any] struct {
	entries []entry[T]
	state   S
	timer   *time.Timer
	done    chan struct{}
	result  R
	err     error
}

// Batcher combines many Submit calls into one downstream call.
type Batcher[T, R, S any] struct {
	cfg Config[T, R, S]

	mu     sync.Mutex
	cur    *batch[T, R, S] // pending batch, nil when idle
	closed bool
	nextID uint64
	wg     sync.WaitGroup // in-flight flushes

	// flushCtx is passed to every Flush, Shutdown cancels it when its own ctx expires
	flushCtx    context.Context
	cancelFlush context.CancelFunc
}

// New creates a Batcher from cfg. Flush and ShouldSplit are required.
func New[T, R, S any](cfg Config[T, R, S]) *Batcher[T, R, S] {
	if cfg.MaxWait <= 0 {
		log.Panic("BUG: MaxWait must be positive")
	}
	if cfg.Flush == nil || cfg.ShouldSplit == nil {
		log.Panic("BUG: Flush and ShouldSplit are required")
	}
	flushCtx, cancelFlush := context.WithCancel(context.Background())
	return &Batcher[T, R, S]{cfg: cfg, flushCtx: flushCtx, cancelFlush: cancelFlush}
}

// Submit adds items to a batch and blocks until that batch has been flushed
// (returning the shared result/error) or ctx is cancelled.
//
// The slice is copied, so the caller may reuse it after Submit returns (or
// even while it blocks). All items of one Submit always travel together in
// the same batch.
//
// If ctx is cancelled while the batch is still pending, all of this call's
// items are removed and will not be sent downstream. If the batch has already
// been taken for flushing, the items are already on their way and cannot be
// recalled; the caller still returns ctx.Err() immediately.
//
// After Shutdown, Submit returns ErrClosed: a caller that checked its own
// closed state before Shutdown can still reach Submit.
func (b *Batcher[T, R, S]) Submit(ctx context.Context, items []T) (R, error) {
	if len(items) == 0 {
		log.Panic("BUG: no items submitted")
	}

	var zero R
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	items = slices.Clone(items)

	joined, id, toRun, err := b.enqueue(items)
	if err != nil {
		return zero, err
	}
	if toRun != nil {
		go b.execute(toRun)
	}

	select {
	case <-joined.done:
		return joined.result, joined.err
	case <-ctx.Done():
		b.remove(joined, id)
		return zero, ctx.Err()
	}
}

// enqueue places the items into a batch. It returns the batch the caller must
// wait on, the entry id, and a batch that must be flushed now (or nil), or
// ErrClosed after Shutdown.
//
// User callbacks run here, so every step that can panic happens before the
// batcher's own fields are changed: a panic then leaves no half-built batch
// (an empty one would be flushed by its timer) and strands no closed batch
// (whose waiters would block forever and whose WaitGroup slot would never be
// released).
func (b *Batcher[T, R, S]) enqueue(items []T) (*batch[T, R, S], uint64, *batch[T, R, S], error) {
	b.mu.Lock()
	defer b.mu.Unlock() // also released if a user callback panics

	if b.closed {
		return nil, 0, nil, ErrClosed
	}

	cur := b.cur
	var toRun *batch[T, R, S]

	// Ask the user whether the current batch must be closed first.
	split := cur != nil && b.cfg.ShouldSplit(&cur.state, items)

	// Idle, or splitting: build the new batch. The first submission starts
	// the clock.
	if cur == nil || split {
		nb := &batch[T, R, S]{done: make(chan struct{})}
		if b.cfg.NewState != nil {
			nb.state = b.cfg.NewState()
		}
		_ = b.cfg.ShouldSplit(&nb.state, items) // result ignored: batch is empty

		// Nothing below can panic: commit.
		if split {
			toRun = b.takeLocked()
		}
		nb.timer = time.AfterFunc(b.cfg.MaxWait, func() { b.flushIfCurrent(nb) })
		b.cur = nb
		cur = nb
	}

	b.nextID++
	id := b.nextID
	cur.entries = append(cur.entries, entry[T]{id: id, items: items})
	return cur, id, toRun, nil
}

// remove deletes the entry from its batch if the batch is still pending.
func (b *Batcher[T, R, S]) remove(bt *batch[T, R, S], id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.cur != bt {
		return // already taken for flushing
	}
	// slices.Delete zeroes the vacated tail slot, so the removed items do
	// not stay reachable through the backing array.
	if i := slices.IndexFunc(bt.entries, func(e entry[T]) bool { return e.id == id }); i >= 0 {
		bt.entries = slices.Delete(bt.entries, i, i+1)
	}
	// Nothing left: drop the batch so the next request starts a fresh window.
	if len(bt.entries) == 0 {
		bt.timer.Stop()
		b.cur = nil
	}
}

// flushIfCurrent is the timer callback.
func (b *Batcher[T, R, S]) flushIfCurrent(bt *batch[T, R, S]) {
	b.mu.Lock()
	if b.cur != bt {
		b.mu.Unlock()
		return // already flushed by split, shutdown, or emptied
	}
	taken := b.takeLocked()
	b.mu.Unlock()

	b.execute(taken)
}

// takeLocked detaches the pending batch. Caller must hold b.mu.
func (b *Batcher[T, R, S]) takeLocked() *batch[T, R, S] {
	bt := b.cur
	if bt == nil {
		return nil
	}
	bt.timer.Stop()
	b.cur = nil
	b.wg.Add(1) // registered under the lock so Shutdown can't miss it
	return bt
}

// execute runs the downstream call and wakes every waiter at once.
func (b *Batcher[T, R, S]) execute(bt *batch[T, R, S]) {
	defer b.wg.Done()
	defer close(bt.done)

	var flat []T
	if len(bt.entries) == 1 {
		flat = bt.entries[0].items // already a private copy: no need to copy again
	} else {
		total := 0
		for _, e := range bt.entries {
			total += len(e.items)
		}
		flat = make([]T, 0, total)
		for _, e := range bt.entries {
			flat = append(flat, e.items...)
		}
	}

	// The downstream call is deliberately not tied to any single caller's
	// context: one caller cancelling must not break the batch for the rest.
	bt.result, bt.err = b.cfg.Flush(b.flushCtx, flat, bt.state)
}

// Shutdown stops accepting new requests, immediately flushes the pending
// batch (instead of waiting for its timer), and waits for in-flight flushes
// to finish. When ctx expires first, it cancels the context of the in-flight
// flushes and returns ctx.Err() once they have returned: no flush outlives
// Shutdown.
func (b *Batcher[T, R, S]) Shutdown(ctx context.Context) error {
	b.mu.Lock()
	b.closed = true
	pending := b.takeLocked()
	b.mu.Unlock()

	if pending != nil {
		go b.execute(pending)
	}

	waited := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(waited)
	}()

	select {
	case <-waited:
		return nil
	case <-ctx.Done():
		b.cancelFlush()
		<-waited
		return ctx.Err()
	}
}
