package batcher

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

const waitTimeout = 5 * time.Second

type state struct {
	n      int
	reason string
}

type (
	B      = Batcher[int, int, state]
	cfgT   = Config[int, int, state]
	result struct {
		val int
		err error
	}
)

// call is one recorded Flush invocation.
type call struct {
	items       []int
	st          state
	res         int
	ctxErr      error
	hasDeadline bool
}

type recorder struct {
	mu    sync.Mutex
	calls []call
}

func (r *recorder) add(c call) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
}

func (r *recorder) snapshot() []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]call(nil), r.calls...)
}

// recordingFlush records the call and returns len(items) as the result.
func recordingFlush(rec *recorder) func(context.Context, []int, state) (int, error) {
	return func(ctx context.Context, items []int, st state) (int, error) {
		res := len(items)
		_, hasDeadline := ctx.Deadline()
		rec.add(call{
			items:       append([]int(nil), items...),
			st:          st,
			res:         res,
			ctxErr:      ctx.Err(),
			hasDeadline: hasDeadline,
		})
		return res, nil
	}
}

func baseCfg(rec *recorder) cfgT {
	return cfgT{
		MaxWait:     time.Hour, // tests flush via split, Shutdown or a short override
		Flush:       recordingFlush(rec),
		ShouldSplit: func(*state, []int) bool { return false },
	}
}

// maxItemsSplit splits when adding the incoming items would exceed limit.
// It only records the items when it returns false, as the contract requires.
func maxItemsSplit(limit int) func(*state, []int) bool {
	return func(s *state, in []int) bool {
		if s.n > 0 && s.n+len(in) > limit {
			return true
		}
		s.n += len(in)
		return false
	}
}

func newB(t *testing.T, cfg cfgT) *B {
	t.Helper()
	b := New(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
		defer cancel()
		require.NoError(t, b.Shutdown(ctx))
	})
	return b
}

func goSubmit(ctx context.Context, b *B, items ...int) <-chan result {
	ch := make(chan result, 1)
	go func() {
		v, err := b.Submit(ctx, items)
		ch <- result{v, err}
	}()
	return ch
}

func recv(t *testing.T, ch <-chan result) result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(waitTimeout):
		require.FailNow(t, "timed out waiting for Submit to return")
		return result{}
	}
}

// pending returns the number of entries in the pending batch (0 when idle).
func pending(b *B) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil {
		return 0
	}
	return len(b.cur.entries)
}

func isIdle(b *B) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cur == nil
}

func waitPending(t *testing.T, b *B, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return pending(b) == n }, waitTimeout, time.Millisecond)
}

func shutdown(t *testing.T, b *B) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	require.NoError(t, b.Shutdown(ctx))
}

// gate blocks Flush until opened, to hold a batch "in flight".
type gate struct {
	started chan struct{}
	release chan struct{}
	o1, o2  sync.Once
}

func newGate() *gate {
	return &gate{started: make(chan struct{}), release: make(chan struct{})}
}

func (g *gate) enter() {
	g.o1.Do(func() { close(g.started) })
	<-g.release
}

func (g *gate) open() { g.o2.Do(func() { close(g.release) }) }

func (g *gate) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-g.started:
	case <-time.After(waitTimeout):
		require.FailNow(t, "Flush never started")
	}
}

func itemsOf(calls []call) [][]int {
	out := make([][]int, len(calls))
	for i, c := range calls {
		out[i] = c.items
	}
	return out
}

// uniqueItems maps every flushed item to the batch result it was flushed in,
// failing on duplicates.
func uniqueItems(t *testing.T, calls []call) map[int]int {
	t.Helper()
	m := make(map[int]int)
	for _, c := range calls {
		for _, it := range c.items {
			_, dup := m[it]
			require.Falsef(t, dup, "item %d flushed more than once", it)
			m[it] = c.res
		}
	}
	return m
}

// ---------------------------------------------------------------------------
// New
// ---------------------------------------------------------------------------

func TestNew_Validation(t *testing.T) {
	t.Parallel()

	rec := &recorder{}

	t.Run("zero MaxWait panics", func(t *testing.T) {
		cfg := baseCfg(rec)
		cfg.MaxWait = 0
		require.Panics(t, func() { New(cfg) })
	})
	t.Run("nil Flush panics", func(t *testing.T) {
		cfg := baseCfg(rec)
		cfg.Flush = nil
		require.Panics(t, func() { New(cfg) })
	})
	t.Run("nil ShouldSplit panics", func(t *testing.T) {
		cfg := baseCfg(rec)
		cfg.ShouldSplit = nil
		require.Panics(t, func() { New(cfg) })
	})
	t.Run("NewState is optional", func(t *testing.T) {
		cfg := baseCfg(rec)
		cfg.NewState = nil
		require.NotPanics(t, func() { New(cfg) })
	})
}

// ---------------------------------------------------------------------------
// Submit: input validation and basic flow
// ---------------------------------------------------------------------------

func TestSubmit_EmptyItemsPanics(t *testing.T) {
	t.Parallel()

	b := newB(t, baseCfg(&recorder{}))
	require.Panics(t, func() { _, _ = b.Submit(context.Background(), nil) })
	require.Panics(t, func() { _, _ = b.Submit(context.Background(), []int{}) })
	require.True(t, isIdle(b))
}

func TestSubmit_AlreadyCancelledContext(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	var splitCalls atomic.Int32
	cfg := baseCfg(rec)
	cfg.MaxWait = 10 * time.Millisecond
	cfg.ShouldSplit = func(*state, []int) bool { splitCalls.Add(1); return false }
	b := newB(t, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	v, err := b.Submit(ctx, []int{1})
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, v)
	require.Zero(t, splitCalls.Load(), "ShouldSplit must not run for a dead context")
	require.True(t, isIdle(b))

	time.Sleep(50 * time.Millisecond)
	require.Empty(t, rec.snapshot())
}

func TestSubmit_ExpiredDeadline(t *testing.T) {
	t.Parallel()

	b := newB(t, baseCfg(&recorder{}))
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := b.Submit(ctx, []int{1})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSubmit_SingleSubmissionFlushedAfterMaxWait(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 50 * time.Millisecond
	b := newB(t, cfg)

	start := time.Now()
	v, err := b.Submit(context.Background(), []int{7, 8})
	elapsed := time.Since(start)

	require.NoError(t, err)
	require.Equal(t, 2, v)
	require.GreaterOrEqual(t, elapsed, cfg.MaxWait)
	require.Less(t, elapsed, 2*time.Second)
	require.Equal(t, [][]int{{7, 8}}, itemsOf(rec.snapshot()))
	require.True(t, isIdle(b))
}

func TestSubmit_ConcurrentCallersShareOneFlush_InArrivalOrder(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 150 * time.Millisecond
	b := newB(t, cfg)

	subs := [][]int{{1, 2}, {3}, {4, 5, 6}}
	chs := make([]<-chan result, len(subs))
	for i, s := range subs {
		chs[i] = goSubmit(context.Background(), b, s...)
		waitPending(t, b, i+1) // deterministic arrival order
	}

	for _, ch := range chs {
		r := recv(t, ch)
		require.NoError(t, r.err)
		require.Equal(t, 6, r.val, "all callers get the shared result")
	}
	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, []int{1, 2, 3, 4, 5, 6}, calls[0].items)
}

func TestSubmit_MaxWaitCountedFromFirstSubmission(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 300 * time.Millisecond
	b := newB(t, cfg)

	start := time.Now()
	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)

	time.Sleep(150 * time.Millisecond)
	startB := time.Now()
	chB := goSubmit(context.Background(), b, 2)

	rB := recv(t, chB)
	bElapsed := time.Since(startB)
	rA := recv(t, chA)

	require.NoError(t, rA.err)
	require.NoError(t, rB.err)
	require.GreaterOrEqual(t, time.Since(start), cfg.MaxWait)
	require.Less(t, bElapsed, 280*time.Millisecond, "a later joiner must not extend the window")
	require.Equal(t, [][]int{{1, 2}}, itemsOf(rec.snapshot()))
}

func TestSubmit_ResultAndErrorSharedByAllCallers(t *testing.T) {
	t.Parallel()

	boom := fmt.Errorf("boom")
	cfg := cfgT{
		MaxWait:     50 * time.Millisecond,
		Flush:       func(context.Context, []int, state) (int, error) { return 42, boom },
		ShouldSplit: func(*state, []int) bool { return false },
	}
	b := newB(t, cfg)

	chs := []<-chan result{
		goSubmit(context.Background(), b, 1),
		goSubmit(context.Background(), b, 2),
		goSubmit(context.Background(), b, 3),
	}
	for _, ch := range chs {
		r := recv(t, ch)
		require.Equal(t, 42, r.val)
		require.ErrorIs(t, r.err, boom)
	}
}

func TestSubmit_CopiesCallerSlice(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := newB(t, baseCfg(rec))

	items := []int{1, 2, 3}
	ch := goSubmit(context.Background(), b, items...) // variadic passes the same backing array
	waitPending(t, b, 1)

	items[0], items[1], items[2] = 99, 99, 99 // mutate while Submit blocks

	shutdown(t, b)
	require.NoError(t, recv(t, ch).err)
	require.Equal(t, [][]int{{1, 2, 3}}, itemsOf(rec.snapshot()))
}

func TestSubmit_DirectSliceNotModified(t *testing.T) {
	t.Parallel()

	cfg := baseCfg(&recorder{})
	cfg.MaxWait = 10 * time.Millisecond
	b := newB(t, cfg)

	items := []int{5, 6, 7}
	_, err := b.Submit(context.Background(), items)
	require.NoError(t, err)
	require.Equal(t, []int{5, 6, 7}, items)
}

// ---------------------------------------------------------------------------
// Splitting
// ---------------------------------------------------------------------------

func TestSplit_ClosesBatchWithoutIncomingItems(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(3)
	b := newB(t, cfg)

	var chs []<-chan result
	for i := 1; i <= 3; i++ {
		chs = append(chs, goSubmit(context.Background(), b, i))
		waitPending(t, b, i)
	}
	ch4 := goSubmit(context.Background(), b, 4)

	// Batch 1 is flushed immediately (MaxWait is an hour), without item 4.
	for _, ch := range chs {
		r := recv(t, ch)
		require.NoError(t, r.err)
		require.Equal(t, 3, r.val)
	}
	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, []int{1, 2, 3}, calls[0].items)
	require.Equal(t, 3, calls[0].st.n)

	// Item 4 opened the next batch and was accounted for in its fresh state.
	waitPending(t, b, 1)
	shutdown(t, b)
	r4 := recv(t, ch4)
	require.NoError(t, r4.err)
	require.Equal(t, 1, r4.val)

	calls = rec.snapshot()
	require.Len(t, calls, 2)
	require.Equal(t, []int{4}, calls[1].items)
	require.Equal(t, 1, calls[1].st.n)
}

func TestSplit_MultiItemSubmissionStaysTogether(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(2) // smaller than the submission itself
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1, 2, 3)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 4)

	require.NoError(t, recv(t, chA).err)
	shutdown(t, b)
	require.NoError(t, recv(t, chB).err)

	require.ElementsMatch(t, [][]int{{1, 2, 3}, {4}}, itemsOf(rec.snapshot()))
}

func TestSplit_CallbackInvocationPattern(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	type seen struct{ n, in int }
	var mu sync.Mutex
	var seenCalls []seen

	cfg := baseCfg(rec)
	cfg.ShouldSplit = func(s *state, in []int) bool {
		mu.Lock()
		seenCalls = append(seenCalls, seen{s.n, in[0]})
		mu.Unlock()
		if in[0] == 3 && s.n > 0 {
			return true
		}
		s.n += len(in)
		return false
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2)
	waitPending(t, b, 2)
	chC := goSubmit(context.Background(), b, 3)

	require.NoError(t, recv(t, chA).err)
	require.NoError(t, recv(t, chB).err)
	waitPending(t, b, 1)
	shutdown(t, b)
	require.NoError(t, recv(t, chC).err)

	mu.Lock()
	defer mu.Unlock()
	// A: opened from idle  -> one call, on the fresh state
	// B: joins             -> one call
	// C: splits            -> one call (true) + one call on the fresh state
	require.Equal(t, []seen{{0, 1}, {1, 2}, {2, 3}, {0, 3}}, seenCalls)
}

func TestSplit_ReturnValueOnFreshBatchIsIgnored(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = func(*state, []int) bool { return true }
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2) // splits A; fresh-batch "true" ignored
	require.NoError(t, recv(t, chA).err)
	chC := goSubmit(context.Background(), b, 3) // splits B
	require.NoError(t, recv(t, chB).err)

	shutdown(t, b)
	require.NoError(t, recv(t, chC).err)
	require.ElementsMatch(t, [][]int{{1}, {2}, {3}}, itemsOf(rec.snapshot()))
}

func TestSplit_StateModificationOnTrueAppliesToClosedBatch(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = func(s *state, in []int) bool {
		if in[0] == 99 && s.n > 0 {
			s.reason = "closed-by-split"
			return true
		}
		s.n += len(in)
		return false
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 99)
	require.NoError(t, recv(t, chA).err)

	shutdown(t, b)
	require.NoError(t, recv(t, chB).err)

	calls := rec.snapshot()
	require.Len(t, calls, 2)
	require.Equal(t, state{n: 1, reason: "closed-by-split"}, calls[0].st)
	require.Equal(t, []int{1}, calls[0].items)
	require.Equal(t, state{n: 1}, calls[1].st, "new batch must not inherit the modification")
	require.Equal(t, []int{99}, calls[1].items)
}

func TestSplit_StaleTimerDoesNotFlushNextBatch(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 200 * time.Millisecond
	cfg.ShouldSplit = func(s *state, in []int) bool {
		if in[0] == 2 && s.n > 0 {
			return true
		}
		s.n += len(in)
		return false
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	time.Sleep(100 * time.Millisecond)

	startB := time.Now()
	chB := goSubmit(context.Background(), b, 2) // splits A; B's window starts now
	require.NoError(t, recv(t, chA).err)
	require.NoError(t, recv(t, chB).err)

	// If A's timer had survived, B would have been flushed ~100ms in.
	require.GreaterOrEqual(t, time.Since(startB), cfg.MaxWait)
	require.ElementsMatch(t, [][]int{{1}, {2}}, itemsOf(rec.snapshot()))
}

// ---------------------------------------------------------------------------
// NewState
// ---------------------------------------------------------------------------

func TestNewState_NilUsesZeroValue(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	var first atomic.Pointer[state]
	cfg := baseCfg(rec)
	cfg.NewState = nil
	cfg.ShouldSplit = func(s *state, _ []int) bool {
		first.CompareAndSwap(nil, new(*s))
		return false
	}
	b := newB(t, cfg)

	ch := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	shutdown(t, b)
	require.NoError(t, recv(t, ch).err)

	require.Equal(t, &state{}, first.Load())
}

func TestNewState_CalledOncePerBatch(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	var created atomic.Int32
	cfg := baseCfg(rec)
	cfg.NewState = func() state {
		return state{n: 1000 * int(created.Add(1))}
	}
	cfg.ShouldSplit = func(s *state, in []int) bool {
		if in[0] == 3 {
			return true
		}
		s.n++
		return false
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2)
	waitPending(t, b, 2)
	chC := goSubmit(context.Background(), b, 3) // split -> second batch
	require.NoError(t, recv(t, chA).err)
	require.NoError(t, recv(t, chB).err)

	shutdown(t, b)
	require.NoError(t, recv(t, chC).err)

	require.EqualValues(t, 2, created.Load())
	calls := rec.snapshot()
	require.Len(t, calls, 2)
	require.Equal(t, 1002, calls[0].st.n) // 1000 initial + two joiners
	require.Equal(t, 2000, calls[1].st.n) // callback returns true for item 3 without incrementing, on both calls
}

// ---------------------------------------------------------------------------
// Cancellation
// ---------------------------------------------------------------------------

func TestCancel_RemovesEntryAndDropsEmptyBatch(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 30 * time.Millisecond
	b := newB(t, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	ch := goSubmit(ctx, b, 1)
	waitPending(t, b, 1)
	cancel()

	r := recv(t, ch)
	require.ErrorIs(t, r.err, context.Canceled)
	require.Zero(t, r.val)
	require.True(t, isIdle(b))

	time.Sleep(4 * cfg.MaxWait)
	require.Empty(t, rec.snapshot(), "nothing may be flushed for a fully cancelled batch")
}

func TestCancel_DeadlineWhilePending(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := newB(t, baseCfg(rec))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := b.Submit(ctx, []int{1})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, isIdle(b))
	require.Empty(t, rec.snapshot())
}

func TestCancel_KeepsOtherEntriesAndOrder(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := newB(t, baseCfg(rec))

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	ctxB, cancelB := context.WithCancel(context.Background())
	chB := goSubmit(ctxB, b, 2)
	waitPending(t, b, 2)
	chC := goSubmit(context.Background(), b, 3)
	waitPending(t, b, 3)

	cancelB()
	require.ErrorIs(t, recv(t, chB).err, context.Canceled)
	require.Equal(t, 2, pending(b))

	shutdown(t, b)
	rA, rC := recv(t, chA), recv(t, chC)
	require.NoError(t, rA.err)
	require.NoError(t, rC.err)
	require.Equal(t, 2, rA.val)
	require.Equal(t, 2, rC.val)
	require.Equal(t, [][]int{{1, 3}}, itemsOf(rec.snapshot()))
}

func TestCancel_StateIsNotRolledBack(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(100)
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	ctxB, cancelB := context.WithCancel(context.Background())
	chB := goSubmit(ctxB, b, 2, 3)
	waitPending(t, b, 2)

	cancelB()
	require.ErrorIs(t, recv(t, chB).err, context.Canceled)

	shutdown(t, b)
	require.NoError(t, recv(t, chA).err)

	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, []int{1}, calls[0].items)
	require.Equal(t, 3, calls[0].st.n, "state still reflects the cancelled submission")
}

func TestCancel_AfterBatchTakenByTimer_ItemsStillFlushed(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	g := newGate()
	cfg := baseCfg(rec)
	cfg.MaxWait = 20 * time.Millisecond
	inner := recordingFlush(rec)
	cfg.Flush = func(ctx context.Context, items []int, st state) (int, error) {
		g.enter()
		return inner(ctx, items, st)
	}
	b := newB(t, cfg)
	t.Cleanup(g.open) // runs before the Shutdown registered by newB

	ctx, cancel := context.WithCancel(context.Background())
	ch := goSubmit(ctx, b, 1, 2)
	g.waitStarted(t) // batch is in flight and blocked
	cancel()

	r := recv(t, ch) // returns immediately although Flush is still blocked
	require.ErrorIs(t, r.err, context.Canceled)
	require.Zero(t, r.val)

	g.open()
	shutdown(t, b) // waits for the in-flight flush

	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, []int{1, 2}, calls[0].items)
	require.NoError(t, calls[0].ctxErr, "flush context is detached from the caller's")
}

func TestCancel_AfterBatchTakenBySplit_ItemsStillFlushed(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	g := newGate()
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(1)
	inner := recordingFlush(rec)
	cfg.Flush = func(ctx context.Context, items []int, st state) (int, error) {
		g.enter()
		return inner(ctx, items, st)
	}
	b := newB(t, cfg)
	t.Cleanup(g.open)

	ctxA, cancelA := context.WithCancel(context.Background())
	chA := goSubmit(ctxA, b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2) // splits A, flush of A blocks
	g.waitStarted(t)

	cancelA()
	require.ErrorIs(t, recv(t, chA).err, context.Canceled)

	g.open()
	shutdown(t, b)
	require.NoError(t, recv(t, chB).err)

	require.ElementsMatch(t, [][]int{{1}, {2}}, itemsOf(rec.snapshot()))
}

func TestCancel_EmptiedBatchStartsFreshWindow(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 200 * time.Millisecond
	b := newB(t, cfg)

	ctxA, cancelA := context.WithCancel(context.Background())
	chA := goSubmit(ctxA, b, 1)
	waitPending(t, b, 1)
	cancelA()
	require.ErrorIs(t, recv(t, chA).err, context.Canceled)

	time.Sleep(cfg.MaxWait / 2)

	startB := time.Now()
	r := recv(t, goSubmit(context.Background(), b, 2))
	require.NoError(t, r.err)
	// A leaked batch/timer from A would have flushed B after ~MaxWait/2.
	require.GreaterOrEqual(t, time.Since(startB), cfg.MaxWait)
	require.Equal(t, [][]int{{2}}, itemsOf(rec.snapshot()))
}

func TestFlush_ContextHasNoDeadline(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 10 * time.Millisecond
	b := newB(t, cfg)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := b.Submit(ctx, []int{1})
	require.NoError(t, err)

	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.False(t, calls[0].hasDeadline)
	require.NoError(t, calls[0].ctxErr)
}

// ---------------------------------------------------------------------------
// Flush panics, callback panics
// ---------------------------------------------------------------------------

func TestShouldSplitPanic_PropagatesAndReleasesLock(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = func(s *state, in []int) bool {
		if in[0] < 0 {
			panic("bad")
		}
		s.n += len(in)
		return false
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)

	require.PanicsWithValue(t, "bad", func() { _, _ = b.Submit(context.Background(), []int{-1}) })

	// Would deadlock if the lock leaked.
	chC := goSubmit(context.Background(), b, 2)
	waitPending(t, b, 2)
	shutdown(t, b)
	require.NoError(t, recv(t, chA).err)
	require.NoError(t, recv(t, chC).err)
	require.Equal(t, [][]int{{1, 2}}, itemsOf(rec.snapshot()))
}

func TestNewStatePanic_LeavesBatcherUsable(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	var fail atomic.Bool
	fail.Store(true)
	cfg := baseCfg(rec)
	cfg.MaxWait = 20 * time.Millisecond
	cfg.NewState = func() state {
		if fail.Load() {
			panic("no state")
		}
		return state{}
	}
	b := newB(t, cfg)

	require.PanicsWithValue(t, "no state", func() { _, _ = b.Submit(context.Background(), []int{1}) })
	require.True(t, isIdle(b))

	fail.Store(false)
	r := recv(t, goSubmit(context.Background(), b, 2))
	require.NoError(t, r.err)
	require.Equal(t, [][]int{{2}}, itemsOf(rec.snapshot()))
}

func TestNewStatePanic_LeavesBatcherUntouched(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	var fail atomic.Bool
	cfg := baseCfg(rec)
	cfg.MaxWait = 20 * time.Millisecond
	cfg.NewState = func() state {
		if fail.Load() {
			panic("no state")
		}
		return state{}
	}
	b := newB(t, cfg)

	fail.Store(true)
	require.PanicsWithValue(t, "no state", func() { _, _ = b.Submit(context.Background(), []int{1}) })
	require.True(t, isIdle(b))

	time.Sleep(5 * cfg.MaxWait)
	require.Empty(t, rec.snapshot())

	fail.Store(false)
	r := recv(t, goSubmit(context.Background(), b, 2))
	require.NoError(t, r.err)
	require.Equal(t, [][]int{{2}}, itemsOf(rec.snapshot()))
}

// ---------------------------------------------------------------------------
// Shutdown
// ---------------------------------------------------------------------------

func TestShutdown_IdleReturnsNil(t *testing.T) {
	t.Parallel()

	b := newB(t, baseCfg(&recorder{}))
	shutdown(t, b)
}

func TestShutdown_FlushesPendingImmediately(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := newB(t, baseCfg(rec)) // MaxWait = 1h

	ch := goSubmit(context.Background(), b, 1, 2)
	waitPending(t, b, 1)

	start := time.Now()
	shutdown(t, b)
	r := recv(t, ch)

	require.Less(t, time.Since(start), 2*time.Second)
	require.NoError(t, r.err)
	require.Equal(t, 2, r.val)
	require.Equal(t, [][]int{{1, 2}}, itemsOf(rec.snapshot()))
	require.True(t, isIdle(b))
}

func TestShutdown_IsIdempotent(t *testing.T) {
	t.Parallel()

	b := newB(t, baseCfg(&recorder{}))
	shutdown(t, b)
	shutdown(t, b)
}

func TestShutdown_CancelsInflightFlushesOnCtxExpiry(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	g := newGate()
	cfg := baseCfg(rec)
	inner := recordingFlush(rec)
	cfg.Flush = func(ctx context.Context, items []int, st state) (int, error) {
		select {
		case <-g.release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		return inner(ctx, items, st)
	}
	b := newB(t, cfg)
	t.Cleanup(g.open)

	ch := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, b.Shutdown(ctx), context.DeadlineExceeded)

	require.ErrorIs(t, recv(t, ch).err, context.Canceled)
	require.Empty(t, rec.snapshot())
}

func TestShutdown_SubmitAfterShutdownReturnsErrClosed(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := newB(t, baseCfg(rec))
	shutdown(t, b)

	_, err := b.Submit(context.Background(), []int{1})
	require.ErrorIs(t, err, ErrClosed)
	require.Empty(t, rec.snapshot())

	// The lock must not leak
	shutdown(t, b)
}

func TestShutdown_TimerDoesNotFlushAgain(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 50 * time.Millisecond
	b := newB(t, cfg)

	ch := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	shutdown(t, b)
	require.NoError(t, recv(t, ch).err)

	time.Sleep(3 * cfg.MaxWait)
	require.Len(t, rec.snapshot(), 1)
}

func TestShutdown_ConcurrentCallsWithInflightSubmits(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := New(baseCfg(rec)) // MaxWait = 1h: only Shutdown can flush

	const n = 100
	chs := make([]<-chan result, n)
	for i := range n {
		chs[i] = goSubmit(context.Background(), b, i)
	}
	// Every submission is queued before any Shutdown starts.
	require.Eventually(t, func() bool { return pending(b) == n }, waitTimeout, time.Millisecond)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
			defer cancel()
			require.NoError(t, b.Shutdown(ctx))
		})
	}
	wg.Wait()

	for _, ch := range chs {
		r := recv(t, ch)
		require.NoError(t, r.err)
		require.Equal(t, n, r.val)
	}
	require.Len(t, rec.snapshot(), 1, "concurrent Shutdowns must flush the pending batch exactly once")
	require.Len(t, uniqueItems(t, rec.snapshot()), n)
}

// ---------------------------------------------------------------------------
// Stress / race tests
// ---------------------------------------------------------------------------

func TestStress_NoLossNoDuplicatesAndSharedResults(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 32
		perG       = 50
		maxItems   = 7
	)
	rec := &recorder{}
	var seq atomic.Int64
	cfg := cfgT{
		MaxWait: 2 * time.Millisecond,
		Flush: func(_ context.Context, items []int, st state) (int, error) {
			id := int(seq.Add(1))
			rec.add(call{items: append([]int(nil), items...), st: st, res: id})
			return id, nil
		},
		ShouldSplit: maxItemsSplit(maxItems),
	}
	b := newB(t, cfg)

	var (
		mu  sync.Mutex
		got = make(map[int]int) // item -> batch id seen by the caller
		wg  sync.WaitGroup
	)
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range perG {
				item := g*1000 + i
				id, err := b.Submit(context.Background(), []int{item})
				if err != nil {
					t.Errorf("unexpected error: %v", err)
					return
				}
				mu.Lock()
				got[item] = id
				mu.Unlock()
			}
		}(g)
	}
	wg.Wait()
	shutdown(t, b)

	calls := rec.snapshot()
	flushed := uniqueItems(t, calls)
	require.Len(t, flushed, goroutines*perG)
	require.Equal(t, flushed, got, "each caller must see the result of the batch its item was flushed in")
	for _, c := range calls {
		require.LessOrEqual(t, len(c.items), maxItems)
		require.NotEmpty(t, c.items)
	}
}

func TestStress_WithRandomCancellations(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 32
		perG       = 50
	)
	rec := &recorder{}
	var seq atomic.Int64
	cfg := cfgT{
		MaxWait: 2 * time.Millisecond,
		Flush: func(_ context.Context, items []int, st state) (int, error) {
			id := int(seq.Add(1))
			rec.add(call{items: append([]int(nil), items...), st: st, res: id})
			return id, nil
		},
		ShouldSplit: maxItemsSplit(5),
	}
	b := newB(t, cfg)

	var (
		mu        sync.Mutex
		succeeded []int
		wg        sync.WaitGroup
	)
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(g)))
			for i := range perG {
				item := g*1000 + i
				ctx, cancel := context.WithTimeout(context.Background(),
					time.Duration(rng.Intn(4000))*time.Microsecond)
				_, err := b.Submit(ctx, []int{item})
				cancel()
				switch {
				case err == nil:
					mu.Lock()
					succeeded = append(succeeded, item)
					mu.Unlock()
				case !errors.Is(err, context.DeadlineExceeded):
					t.Errorf("unexpected error: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
	shutdown(t, b)

	flushed := uniqueItems(t, rec.snapshot()) // also asserts no duplicates
	sort.Ints(succeeded)
	for _, it := range succeeded {
		require.Containsf(t, flushed, it, "successful Submit(%d) must have been flushed", it)
	}
	require.True(t, isIdle(b))
}

// ===========================================================================
// Added: bug regressions, Flush panics, contract and edge cases
// ===========================================================================

func TestNew_NegativeMaxWaitPanics(t *testing.T) {
	t.Parallel()

	cfg := baseCfg(&recorder{})
	cfg.MaxWait = -time.Second
	require.Panics(t, func() { New(cfg) })
}

// A panic in the *second* ShouldSplit call (against the fresh state) must not
// lose the batch that was just closed by the first call.
func TestShouldSplitPanicOnFreshState_DoesNotStrandClosedBatch(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = func(s *state, in []int) bool {
		if in[0] == 2 {
			if s.n > 0 {
				return true
			}
			panic("fresh") // second call, on the empty new batch
		}
		s.n += len(in)
		return false
	}
	b := New(cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	require.PanicsWithValue(t, "fresh", func() { _, _ = b.Submit(context.Background(), []int{2}) })

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, b.Shutdown(ctx), "Shutdown must not hang on a stranded batch")
	require.NoError(t, recv(t, chA).err)
	require.Equal(t, [][]int{{1}}, itemsOf(rec.snapshot()))
}

// A panic in ShouldSplit while opening a batch from idle must not leave an
// empty batch behind whose timer then calls Flush with zero items.
func TestShouldSplitPanicFromIdle_NoEmptyFlush(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 20 * time.Millisecond
	cfg.ShouldSplit = func(*state, []int) bool { panic("boom") }
	b := newB(t, cfg)

	require.Panics(t, func() { _, _ = b.Submit(context.Background(), []int{1}) })
	require.True(t, isIdle(b))
	time.Sleep(5 * cfg.MaxWait)
	require.Empty(t, rec.snapshot(), "Flush must never be called with an empty batch")
}

// Removing an entry must not keep the removed items reachable.
func TestCancel_DoesNotRetainRemovedItems(t *testing.T) {
	t.Parallel()

	b := newB(t, baseCfg(&recorder{}))
	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	ctxB, cancelB := context.WithCancel(context.Background())
	chB := goSubmit(ctxB, b, 2)
	waitPending(t, b, 2)
	cancelB()
	require.ErrorIs(t, recv(t, chB).err, context.Canceled)

	b.mu.Lock()
	tail := b.cur.entries[:cap(b.cur.entries)][1:2]
	b.mu.Unlock()
	require.Nil(t, tail[0].items, "stale entry left behind the slice length")

	shutdown(t, b)
	require.NoError(t, recv(t, chA).err)
}

// ---------------------------------------------------------------------------
// Flush contract
// ---------------------------------------------------------------------------

func TestFlush_MayMutateItemsWithoutAffectingCaller(t *testing.T) {
	t.Parallel()

	cfg := baseCfg(&recorder{})
	cfg.MaxWait = 10 * time.Millisecond
	cfg.Flush = func(_ context.Context, items []int, _ state) (int, error) {
		for i := range items {
			items[i] = -1
		}
		return len(items), nil
	}
	b := newB(t, cfg)

	in := []int{1, 2, 3}
	_, err := b.Submit(context.Background(), in)
	require.NoError(t, err)
	require.Equal(t, []int{1, 2, 3}, in)
}

func TestFlush_NeverCalledWithEmptyItems(t *testing.T) {
	t.Parallel()

	var empty atomic.Int32
	cfg := cfgT{
		MaxWait: time.Millisecond,
		Flush: func(_ context.Context, items []int, _ state) (int, error) {
			if len(items) == 0 {
				empty.Add(1)
			}
			return len(items), nil
		},
		ShouldSplit: maxItemsSplit(3),
	}
	b := newB(t, cfg)

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range 40 {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%4)*time.Millisecond+time.Microsecond)
				_, _ = b.Submit(ctx, []int{g*100 + i})
				cancel()
			}
		})
	}
	wg.Wait()
	shutdown(t, b)
	require.Zero(t, empty.Load())
}

func TestFlush_ErrorDoesNotPoisonNextBatch(t *testing.T) {
	t.Parallel()

	boom := fmt.Errorf("boom")
	var n atomic.Int32
	cfg := baseCfg(&recorder{})
	cfg.MaxWait = 10 * time.Millisecond
	cfg.Flush = func(_ context.Context, items []int, _ state) (int, error) {
		if n.Add(1) == 1 {
			return 0, boom
		}
		return len(items), nil
	}
	b := newB(t, cfg)

	_, err := b.Submit(context.Background(), []int{1})
	require.ErrorIs(t, err, boom)
	v, err := b.Submit(context.Background(), []int{2, 3})
	require.NoError(t, err)
	require.Equal(t, 2, v)
}

func TestFlush_SequentialWindowsAreIndependent(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = 10 * time.Millisecond
	b := newB(t, cfg)

	for i := 1; i <= 5; i++ {
		v, err := b.Submit(context.Background(), []int{i})
		require.NoError(t, err)
		require.Equal(t, 1, v)
	}
	require.Equal(t, [][]int{{1}, {2}, {3}, {4}, {5}}, itemsOf(rec.snapshot()))
}

// Documents that flushes of different batches may overlap: a slow flush must
// not block the next batch.
func TestFlush_DifferentBatchesRunConcurrently(t *testing.T) {
	t.Parallel()

	g := newGate()
	var first atomic.Bool
	rec := &recorder{}
	inner := recordingFlush(rec)
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(1)
	cfg.Flush = func(ctx context.Context, items []int, st state) (int, error) {
		if first.CompareAndSwap(false, true) {
			g.enter() // batch 1 blocks
		}
		return inner(ctx, items, st)
	}
	b := newB(t, cfg)
	t.Cleanup(g.open)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2) // splits A; A's flush blocks
	g.waitStarted(t)
	waitPending(t, b, 1)
	chC := goSubmit(context.Background(), b, 3) // splits B; B must flush while A is stuck

	require.NoError(t, recv(t, chB).err)
	g.open()
	require.NoError(t, recv(t, chA).err)
	shutdown(t, b)
	require.NoError(t, recv(t, chC).err)
}

// ---------------------------------------------------------------------------
// State
// ---------------------------------------------------------------------------

type mapState struct{ seen map[int]bool }

func TestNewState_ReferenceStateIsNotSharedBetweenBatches(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var states []map[int]bool
	cfg := Config[int, int, mapState]{
		MaxWait:  time.Hour,
		NewState: func() mapState { return mapState{seen: map[int]bool{}} },
		ShouldSplit: func(s *mapState, in []int) bool {
			if s.seen[in[0]] { // duplicate key forces a new batch
				return true
			}
			s.seen[in[0]] = true
			return false
		},
		Flush: func(_ context.Context, items []int, s mapState) (int, error) {
			mu.Lock()
			states = append(states, s.seen)
			mu.Unlock()
			return len(items), nil
		},
	}
	b := New(cfg)

	var chs []<-chan result
	ch := func(v int) {
		c := make(chan result, 1)
		go func() { r, err := b.Submit(context.Background(), []int{v}); c <- result{r, err} }()
		chs = append(chs, c)
	}
	ch(1)
	require.Eventually(t, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.cur != nil && len(b.cur.entries) == 1 }, waitTimeout, time.Millisecond)
	ch(1) // same key: splits
	require.NoError(t, recv(t, chs[0]).err)

	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	require.NoError(t, b.Shutdown(ctx))
	require.NoError(t, recv(t, chs[1]).err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, states, 2)
	require.Equal(t, map[int]bool{1: true}, states[0])
	require.Equal(t, map[int]bool{1: true}, states[1])
	states[0][2] = true
	require.NotContains(t, states[1], 2, "batches must not share a map")
}

func TestShouldSplit_PanicDoesNotLoseStateOrOrder(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = func(s *state, in []int) bool {
		if in[0] < 0 {
			panic("neg")
		}
		s.n += len(in)
		return false
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	require.Panics(t, func() { _, _ = b.Submit(context.Background(), []int{-1}) })
	chC := goSubmit(context.Background(), b, 3)
	waitPending(t, b, 2)
	shutdown(t, b)
	require.NoError(t, recv(t, chA).err)
	require.NoError(t, recv(t, chC).err)

	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, []int{1, 3}, calls[0].items)
	require.Equal(t, 2, calls[0].st.n)
}

func TestNewStatePanicDuringSplit_KeepsCurrentBatchPending(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	var fail atomic.Bool
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(1)
	cfg.NewState = func() state {
		if fail.Load() {
			panic("ns")
		}
		return state{}
	}
	b := newB(t, cfg)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)

	fail.Store(true)
	require.PanicsWithValue(t, "ns", func() { _, _ = b.Submit(context.Background(), []int{2}) })
	require.Equal(t, 1, pending(b), "the open batch must stay pending, not be stranded")

	fail.Store(false)
	shutdown(t, b)
	require.NoError(t, recv(t, chA).err)
	require.Equal(t, [][]int{{1}}, itemsOf(rec.snapshot()))
}

// ---------------------------------------------------------------------------
// Cancellation / Shutdown edge cases
// ---------------------------------------------------------------------------

func TestCancel_FirstEntryRemovedKeepsOrderOfRest(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	b := newB(t, baseCfg(rec))

	ctxA, cancelA := context.WithCancel(context.Background())
	chA := goSubmit(ctxA, b, 1, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2)
	waitPending(t, b, 2)
	chC := goSubmit(context.Background(), b, 3, 3)
	waitPending(t, b, 3)

	cancelA()
	require.ErrorIs(t, recv(t, chA).err, context.Canceled)
	shutdown(t, b)
	require.NoError(t, recv(t, chB).err)
	require.NoError(t, recv(t, chC).err)
	require.Equal(t, [][]int{{2, 3, 3}}, itemsOf(rec.snapshot()))
}

func TestCancel_CancelAllThenNewSubmitUsesFreshState(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.ShouldSplit = maxItemsSplit(100)
	b := newB(t, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	ch := goSubmit(ctx, b, 1, 2, 3)
	waitPending(t, b, 1)
	cancel()
	require.ErrorIs(t, recv(t, ch).err, context.Canceled)
	require.True(t, isIdle(b))

	ch2 := goSubmit(context.Background(), b, 9)
	waitPending(t, b, 1)
	shutdown(t, b)
	require.NoError(t, recv(t, ch2).err)
	calls := rec.snapshot()
	require.Len(t, calls, 1)
	require.Equal(t, 1, calls[0].st.n, "state of the emptied batch must not leak into the next")
}

func TestShutdown_ConcurrentSubmitsNeverHang(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	cfg := baseCfg(rec)
	cfg.MaxWait = time.Millisecond
	cfg.ShouldSplit = maxItemsSplit(4)
	b := New(cfg)

	const n = 64
	var wg sync.WaitGroup
	var ok, closed atomic.Int32
	for i := range n {
		wg.Go(func() {
			_, err := b.Submit(context.Background(), []int{i})
			if err == nil {
				ok.Add(1)
			} else if errors.Is(err, ErrClosed) {
				closed.Add(1)
			}
		})
	}
	time.Sleep(time.Millisecond)
	shutdown(t, b)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(waitTimeout):
		require.FailNow(t, "Submit hung across Shutdown")
	}
	require.EqualValues(t, n, ok.Load()+closed.Load())
	require.Len(t, uniqueItems(t, rec.snapshot()), int(ok.Load()), "every accepted item flushed exactly once")
}

func TestShutdown_ReturnsCtxErrWhileSplitFlushInflight(t *testing.T) {
	t.Parallel()

	g := newGate()
	cfg := baseCfg(&recorder{})
	cfg.ShouldSplit = maxItemsSplit(1)
	cfg.Flush = func(ctx context.Context, _ []int, _ state) (int, error) {
		g.o1.Do(func() { close(g.started) })
		select {
		case <-g.release:
			return 0, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	b := newB(t, cfg)
	t.Cleanup(g.open)

	chA := goSubmit(context.Background(), b, 1)
	waitPending(t, b, 1)
	chB := goSubmit(context.Background(), b, 2)
	g.waitStarted(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, b.Shutdown(ctx), context.DeadlineExceeded)

	require.ErrorIs(t, recv(t, chA).err, context.Canceled)
	require.ErrorIs(t, recv(t, chB).err, context.Canceled)
}
