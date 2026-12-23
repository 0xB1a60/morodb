package debouncer

import (
	"io"
	"log"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// -----------------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------------

// newTestDebouncer builds a Debouncer and returns a pointer to it. The value
// returned by NewDebouncer is never copied again after this point.
func newTestDebouncer(wait, maxWait time.Duration, fn func()) *Debouncer {
	d := New(wait, maxWait, fn)
	return &d
}

// recorder counts fn invocations and records their timestamps.
type recorder struct {
	n     atomic.Int32
	mu    sync.Mutex
	times []time.Time
	ch    chan time.Time // buffered; receives every fire timestamp
}

func newRecorder() *recorder {
	return &recorder{ch: make(chan time.Time, 1024)}
}

func (r *recorder) fn() {
	now := time.Now()
	r.n.Add(1)
	r.mu.Lock()
	r.times = append(r.times, now)
	r.mu.Unlock()
	select {
	case r.ch <- now:
	default:
	}
}

func (r *recorder) count() int { return int(r.n.Load()) }

func (r *recorder) firstTime() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.times[0]
}

// drain discards fire notifications that have already been delivered.
func (r *recorder) drain() {
	for {
		select {
		case <-r.ch:
		default:
			return
		}
	}
}

// waitFire waits for the next fire notification or fails after timeout.
func (r *recorder) waitFire(t *testing.T, timeout time.Duration) time.Time {
	t.Helper()
	select {
	case ts := <-r.ch:
		return ts
	case <-time.After(timeout):
		require.FailNowf(t, "fn was not called", "no call within %v", timeout)
		return time.Time{}
	}
}

func silenceLog(t *testing.T) {
	t.Helper()
	prev := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(prev) })
}

func isPending(d *Debouncer) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pending
}

func currentGen(d *Debouncer) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

func hasTimer(d *Debouncer) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.timer != nil
}

// settled reports whether the debouncer has no pending call and no timer.
func settled(d *Debouncer) func() bool {
	return func() bool { return !isPending(d) && !hasTimer(d) }
}

// Timing tolerances. Timers never fire early, so lower bounds are tight;
// upper bounds are generous to avoid flakiness on loaded CI machines.
const (
	earlyTolerance = 5 * time.Millisecond
	lateSlack      = 250 * time.Millisecond
	tick           = time.Millisecond
)

// -----------------------------------------------------------------------------
// Constructor
// -----------------------------------------------------------------------------

func TestNewDebouncer_Panics(t *testing.T) {
	silenceLog(t)
	noop := func() {}

	tests := []struct {
		name    string
		wait    time.Duration
		maxWait time.Duration
		fn      func()
		want    string
	}{
		{"zero maxWait", time.Second, 0, noop, "BUG: maxWait must not be zero"},
		{"zero maxWait and zero wait", 0, 0, noop, "BUG: maxWait must not be zero"},
		{"wait greater than maxWait", 2 * time.Second, time.Second, noop, "BUG: wait must not be greater than maxWait"},
		{"wait slightly greater than maxWait", time.Second + 1, time.Second, noop, "BUG: wait must not be greater than maxWait"},
		{"negative wait", -1, time.Second, noop, "BUG: wait must not be negative"},
		{"negative wait and negative maxWait", -2, -1, noop, "BUG: wait must not be negative"},
		{"negative maxWait", 0, -1, noop, "BUG: wait must not be greater than maxWait"},
		{"nil fn", time.Millisecond, time.Second, nil, "BUG: fn must not be nil"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.PanicsWithValue(t, tc.want, func() {
				New(tc.wait, tc.maxWait, tc.fn)
			})
		})
	}
}

func TestNewDebouncer_ValidConfigs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wait    time.Duration
		maxWait time.Duration
	}{
		{"wait less than maxWait", 10 * time.Millisecond, 100 * time.Millisecond},
		{"wait equals maxWait", 50 * time.Millisecond, 50 * time.Millisecond},
		{"zero wait", 0, time.Second},
		{"tiny durations", 1, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			d := New(tc.wait, tc.maxWait, func() { called = true })

			require.Equal(t, tc.wait, d.wait)
			require.Equal(t, tc.maxWait, d.maxWait)
			require.NotNil(t, d.fn, "fn must be stored")
			require.False(t, d.pending, "fresh debouncer must be idle")
			require.Nil(t, d.timer, "fresh debouncer must be idle")
			require.Zero(t, d.gen, "fresh debouncer must be idle")
			require.False(t, called, "constructor must not call fn")
		})
	}
}

// -----------------------------------------------------------------------------
// Basic Do behaviour
// -----------------------------------------------------------------------------

func TestDo_FiresOnceAfterWait(t *testing.T) {
	t.Parallel()

	const wait = 80 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	start := time.Now()
	d.Do()

	require.Zero(t, r.count(), "fn must not run synchronously inside Do")

	fired := r.waitFire(t, wait+lateSlack)
	require.GreaterOrEqual(t, fired.Sub(start), wait-earlyTolerance)

	time.Sleep(2 * wait)
	require.Equal(t, 1, r.count())
}

func TestDo_DoesNotFireBeforeWait(t *testing.T) {
	t.Parallel()

	const wait = 200 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	d.Do()
	time.Sleep(wait / 4)

	require.Zero(t, r.count(), "fn called before wait elapsed")
	require.True(t, isPending(d), "expected pending=true while waiting")
}

func TestDo_ZeroWaitFiresPromptly(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(0, time.Second, r.fn)

	d.Do()
	r.waitFire(t, lateSlack)

	require.Equal(t, 1, r.count())
}

func TestDo_RapidCallsCoalesceIntoOne(t *testing.T) {
	t.Parallel()

	const wait = 80 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	for range 1000 {
		d.Do()
	}
	r.waitFire(t, wait+lateSlack)
	time.Sleep(2 * wait)

	require.Equal(t, 1, r.count())
}

func TestDo_ResetsTimerOnEachCall(t *testing.T) {
	t.Parallel()

	const (
		wait     = 150 * time.Millisecond
		interval = 50 * time.Millisecond
		calls    = 5
	)
	r := newRecorder()
	d := newTestDebouncer(wait, 10*time.Second, r.fn)

	var lastDo time.Time
	for i := range calls {
		d.Do()
		lastDo = time.Now()
		if i < calls-1 {
			time.Sleep(interval)
		}
	}

	// Total span (~200ms) exceeds wait (150ms): without trailing-edge reset
	// the first call's timer would already have fired.
	require.Zero(t, r.count(), "fn fired while calls were still arriving")

	fired := r.waitFire(t, wait+lateSlack)
	require.GreaterOrEqual(t, fired.Sub(lastDo), wait-earlyTolerance, "fired too soon after last Do")

	time.Sleep(2 * wait)
	require.Equal(t, 1, r.count())
}

func TestDo_ConsecutiveWindowsFireSeparately(t *testing.T) {
	t.Parallel()

	const wait = 40 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	for i := 1; i <= 3; i++ {
		d.Do()
		r.waitFire(t, wait+lateSlack)
		require.Equal(t, i, r.count(), "window %d", i)
		require.False(t, isPending(d), "window %d: pending should be false after fire", i)
	}
}

func TestDo_StateAfterFire(t *testing.T) {
	t.Parallel()

	const wait = 30 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	d.Do()
	require.True(t, isPending(d), "expected pending after Do")
	require.True(t, hasTimer(d), "expected timer after Do")

	r.waitFire(t, wait+lateSlack)

	// fire clears state before invoking fn, so by the time we observe the
	// fire the state must be idle.
	require.False(t, isPending(d), "pending must be false after fire")
	require.False(t, hasTimer(d), "timer must be nil after fire")
}

// -----------------------------------------------------------------------------
// maxWait behaviour
// -----------------------------------------------------------------------------

func TestMaxWait_CapsContinuousDo(t *testing.T) {
	t.Parallel()

	const (
		wait     = 100 * time.Millisecond
		maxWait  = 300 * time.Millisecond
		interval = 25 * time.Millisecond
		stormFor = 1000 * time.Millisecond
	)
	r := newRecorder()
	d := newTestDebouncer(wait, maxWait, r.fn)

	start := time.Now()
	d.Do()

	deadline := start.Add(stormFor)
	for time.Now().Before(deadline) {
		time.Sleep(interval)
		d.Do()
	}

	// With calls arriving more often than `wait`, plain debounce would never
	// fire. maxWait must force fires roughly every maxWait.
	require.GreaterOrEqual(t, r.count(), 2, "expected at least 2 fires during the storm (maxWait=%v)", maxWait)

	elapsed := r.firstTime().Sub(start)
	require.GreaterOrEqual(t, elapsed, maxWait-earlyTolerance, "first fire too early")
	require.LessOrEqual(t, elapsed, maxWait+lateSlack, "first fire too late")

	// Drain the trailing fire.
	require.Eventually(t, settled(d), wait+lateSlack, tick, "trailing fire")
}

func TestMaxWait_WindowStartsAtFirstDo(t *testing.T) {
	const (
		wait     = 100 * time.Millisecond
		maxWait  = 250 * time.Millisecond
		interval = 50 * time.Millisecond // < wait, so the timer keeps being reset
	)
	r := newRecorder()
	d := newTestDebouncer(wait, maxWait, r.fn)

	start := time.Now()
	d.Do()
	for range 4 { // Do at 0, 50, 100, 150, 200ms; never lets `wait` elapse
		time.Sleep(interval)
		d.Do()
	}
	lastDo := time.Now() // ~200ms: remaining budget ~50ms < wait

	require.Zero(t, r.count(), "fn must not fire while calls keep resetting the timer")

	fired := r.waitFire(t, maxWait)
	require.GreaterOrEqual(t, fired.Sub(start), maxWait-earlyTolerance, "fired before maxWait elapsed")
	// Must fire noticeably before lastDo + wait.
	require.Less(t, fired.Sub(lastDo), wait,
		"maxWait should have shortened the delay below wait")
}

func TestMaxWait_EqualToWaitBehavesAsFixedDeadline(t *testing.T) {
	t.Parallel()

	const w = 120 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(w, w, r.fn)

	start := time.Now()
	d.Do()
	time.Sleep(w / 2)
	d.Do() // remaining = w/2 < wait, so deadline stays at start+w

	fired := r.waitFire(t, w+lateSlack)
	elapsed := fired.Sub(start)
	require.GreaterOrEqual(t, elapsed, w-earlyTolerance, "fired too early")
	require.LessOrEqual(t, elapsed, w+lateSlack, "second Do must not extend past maxWait")
}

func TestMaxWait_ExhaustedBudgetClampsToZeroDelay(t *testing.T) {
	t.Parallel()

	// Use an enormous wait/maxWait so only the clamp can make fn fire quickly.
	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()

	// Pretend the window opened two hours ago -> remaining is negative.
	d.mu.Lock()
	d.first = time.Now().Add(-2 * time.Hour)
	d.mu.Unlock()

	d.Do()

	r.waitFire(t, lateSlack)
	require.Equal(t, 1, r.count())
}

func TestMaxWait_NewWindowAfterFire(t *testing.T) {
	t.Parallel()

	const (
		wait    = 30 * time.Millisecond
		maxWait = 100 * time.Millisecond
	)
	r := newRecorder()
	d := newTestDebouncer(wait, maxWait, r.fn)

	d.Do()
	r.waitFire(t, maxWait+lateSlack)

	// Idle for much longer than maxWait. If `first` leaked from the previous
	// window, the next Do would see an exhausted budget and fire instantly.
	time.Sleep(2 * maxWait)

	start := time.Now()
	d.Do()
	fired := r.waitFire(t, wait+lateSlack)
	require.GreaterOrEqual(t, fired.Sub(start), wait-earlyTolerance, "stale first timestamp?")
}

// -----------------------------------------------------------------------------
// Flush
// -----------------------------------------------------------------------------

func TestFlush_RunsFnSynchronouslyWhenPending(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	d.Flush()

	require.Equal(t, 1, r.count(), "Flush must run fn synchronously")
	require.False(t, isPending(d), "pending must be false after Flush")
	require.False(t, hasTimer(d), "timer must be nil after Flush")
}

func TestFlush_RunsFnEvenWhenNothingPending(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Flush()

	require.Equal(t, 1, r.count(), "Flush on idle debouncer still calls fn")
	require.Zero(t, currentGen(d), "Flush on idle debouncer must not bump gen")
	require.False(t, isPending(d), "Flush on idle debouncer must stay idle")
	require.False(t, hasTimer(d), "Flush on idle debouncer must not create a timer")
}

func TestFlush_CancelsScheduledTimer(t *testing.T) {
	t.Parallel()

	const wait = 50 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	d.Do()
	d.Flush()

	time.Sleep(3 * wait)
	require.Equal(t, 1, r.count(), "timer must not fire after Flush")
}

func TestFlush_SecondFlushRunsFnAgain(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	d.Flush() // pending: runs fn and clears state
	require.Equal(t, 1, r.count())

	d.Flush() // idle: still runs fn, but must not touch state
	require.Equal(t, 2, r.count())
	require.False(t, isPending(d))
	require.False(t, hasTimer(d))
}

func TestFlush_AfterNaturalFireRunsFnAgain(t *testing.T) {
	t.Parallel()

	const wait = 20 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	d.Do()
	r.waitFire(t, wait+lateSlack)
	require.Equal(t, 1, r.count())

	d.Flush() // nothing pending, but Flush still invokes fn

	require.Equal(t, 2, r.count())
	require.False(t, isPending(d))
	require.False(t, hasTimer(d))
}

func TestFlush_ThenDoStartsFreshWindow(t *testing.T) {
	t.Parallel()

	const wait = 50 * time.Millisecond
	r := newRecorder()
	d := newTestDebouncer(wait, time.Second, r.fn)

	d.Do()
	d.Flush()
	require.Equal(t, 1, r.count())
	r.drain() // discard the notification produced by the synchronous Flush

	start := time.Now()
	d.Do()
	fired := r.waitFire(t, wait+lateSlack)

	require.GreaterOrEqual(t, fired.Sub(start), wait-earlyTolerance, "fired too soon after post-flush Do")
	require.Equal(t, 2, r.count(), "one call from Flush, one from the new window")
}

func TestFlush_ResetsMaxWaitWindow(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	// Age the window, then flush: a later Do must start from a clean `first`.
	d.mu.Lock()
	d.first = time.Now().Add(-2 * time.Hour)
	d.mu.Unlock()
	d.Flush()
	before := r.count()

	d.Do() // would fire immediately if stale `first` leaked
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, before, r.count(), "fn fired after post-flush Do; stale first timestamp leaked")
	d.Flush()
}

// -----------------------------------------------------------------------------
// Generation counter / stale timer protection (deterministic)
// -----------------------------------------------------------------------------

func TestGeneration_IncrementsOnDoAndFlush(t *testing.T) {
	t.Parallel()

	d := newTestDebouncer(time.Hour, time.Hour, func() {})

	g0 := currentGen(d)
	d.Do()
	g1 := currentGen(d)
	d.Do()
	g2 := currentGen(d)
	d.Flush()
	g3 := currentGen(d)

	require.Less(t, g0, g1)
	require.Less(t, g1, g2)
	require.Less(t, g2, g3)
}

func TestFire_StaleGenerationIsIgnored(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	stale := currentGen(d)
	d.Do() // supersedes `stale`

	d.fire(stale)

	require.Zero(t, r.count(), "stale fire must not invoke fn")
	require.True(t, isPending(d), "stale fire must not clear pending")
	require.True(t, hasTimer(d), "stale fire must not clear the current timer")
	d.Flush()
}

func TestFire_CurrentGenerationRuns(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	d.fire(currentGen(d))

	require.Equal(t, 1, r.count())
	require.False(t, isPending(d), "state must be reset after fire")
	require.False(t, hasTimer(d), "state must be reset after fire")
}

func TestFire_NotPendingIsIgnored(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.fire(0) // matches initial gen, but nothing is pending

	require.Zero(t, r.count())
}

func TestFire_AfterFlushWithOldGenIsIgnored(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	stale := currentGen(d)
	d.Flush()
	require.Equal(t, 1, r.count(), "Flush should have run fn once")

	d.fire(stale) // simulates a timer callback that was already running

	require.Equal(t, 1, r.count(), "stale callback after Flush must not run fn again")
}

func TestFire_StaleCallbackDoesNotCancelNewerPending(t *testing.T) {
	t.Parallel()

	r := newRecorder()
	d := newTestDebouncer(time.Hour, time.Hour, r.fn)

	d.Do()
	stale := currentGen(d)
	d.Flush()
	d.Do() // new pending call
	d.fire(stale)

	require.Equal(t, 1, r.count(), "only the Flush should have run fn")
	require.True(t, isPending(d), "newer pending call must survive a stale callback")
	d.Flush()
	require.Equal(t, 2, r.count())
}

// -----------------------------------------------------------------------------
// Re-entrancy and blocking behaviour
// -----------------------------------------------------------------------------

func TestReentrancy_FnCanCallDo(t *testing.T) {
	t.Parallel()

	const wait = 15 * time.Millisecond
	var calls atomic.Int32
	done := make(chan struct{})

	var d *Debouncer
	d = newTestDebouncer(wait, time.Second, func() {
		if calls.Add(1) < 3 {
			d.Do() // must not deadlock: fn runs outside the lock
		} else {
			close(done)
		}
	})

	d.Do()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		require.FailNowf(t, "deadlock or lost reschedule", "calls=%d", calls.Load())
	}
	require.EqualValues(t, 3, calls.Load())
}

func TestReentrancy_FnCanCallDoWhenInvokedByFlush(t *testing.T) {
	t.Parallel()

	const wait = 15 * time.Millisecond
	var calls atomic.Int32
	done := make(chan struct{})

	var d *Debouncer
	d = newTestDebouncer(wait, time.Second, func() {
		if calls.Add(1) == 1 {
			d.Do()
		} else {
			close(done)
		}
	})

	d.Do()
	d.Flush() // fn -> Do()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "Do called from fn during Flush was lost or deadlocked")
	}
}

func TestReentrancy_FnCanCallFlushOnce(t *testing.T) {
	t.Parallel()

	// The pending-path Flush runs fn outside the lock, so fn may call Flush.
	// That inner Flush sees nothing pending and runs fn again.
	var d *Debouncer
	var calls atomic.Int32
	finished := make(chan struct{})

	d = newTestDebouncer(time.Hour, time.Hour, func() {
		if calls.Add(1) == 1 {
			d.Flush() // idle -> runs fn once more (call #2)
			close(finished)
		}
	})

	d.Do()
	d.Flush()

	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "deadlock: Flush from inside fn")
	}
	require.EqualValues(t, 2, calls.Load())
	require.False(t, isPending(d))
	require.False(t, hasTimer(d))
}

func TestReentrancy_FnCanCallDoWhenInvokedByIdleFlush(t *testing.T) {
	t.Parallel()

	var d *Debouncer
	d = newTestDebouncer(time.Hour, time.Hour, func() {
		d.Do()
	})

	returned := make(chan struct{})
	go func() {
		d.Flush() // idle path
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "deadlock: Do called from fn during an idle Flush")
	}
	require.True(t, isPending(d), "Do called from fn must schedule a new run")
}

func TestDo_DoesNotBlockWhileFnRunning(t *testing.T) {
	t.Parallel()

	const wait = 10 * time.Millisecond
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	d := newTestDebouncer(wait, time.Second, func() {
		if calls.Add(1) == 1 {
			close(started)
			<-release // block the first invocation
		}
	})

	d.Do()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "fn never started")
	}

	// fn is blocked; Do and Flush must still return promptly.
	returned := make(chan struct{})
	go func() {
		d.Do()
		d.Flush()
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(release) // let the blocked fn goroutine exit
		require.FailNow(t, "Do/Flush blocked while fn was running (lock held during fn?)")
	}

	close(release)
	require.Eventually(t, func() bool { return calls.Load() >= 2 }, 2*time.Second, tick,
		"Flush should have invoked fn again")
}

func TestDo_CallDuringFnSchedulesNewRun(t *testing.T) {
	t.Parallel()

	const wait = 20 * time.Millisecond
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	d := newTestDebouncer(wait, time.Second, func() {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
	})

	d.Do()
	<-started // first fn execution in progress, state already reset

	d.Do() // new window while fn #1 is still running
	close(release)

	require.Eventually(t, func() bool { return calls.Load() == 2 }, 2*time.Second, tick,
		"second window should fire")
	time.Sleep(3 * wait)
	require.EqualValues(t, 2, calls.Load())
}

// -----------------------------------------------------------------------------
// Concurrency (run with -race)
// -----------------------------------------------------------------------------

func TestConcurrent_DoFromManyGoroutines(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 50
		perG       = 200
		wait       = 5 * time.Millisecond
		maxWait    = 20 * time.Millisecond
	)
	r := newRecorder()
	d := newTestDebouncer(wait, maxWait, r.fn)

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range goroutines {
		wg.Go(func() {
			<-start
			for range perG {
				d.Do()
			}
		})
	}
	close(start)
	wg.Wait()

	require.Eventually(t, settled(d), time.Second, tick, "debouncer should settle")

	got := r.count()
	require.GreaterOrEqual(t, got, 1, "fn was never called")
	require.LessOrEqual(t, got, goroutines*perG, "fn called more often than Do")

	// Quiescence: nothing more may fire.
	time.Sleep(5 * wait)
	require.Equal(t, got, r.count(), "fn fired after quiescence")
}

func TestConcurrent_DoAndFlushInterleaved(t *testing.T) {
	t.Parallel()

	const (
		wait    = 3 * time.Millisecond
		maxWait = 10 * time.Millisecond
	)
	r := newRecorder()
	d := newTestDebouncer(wait, maxWait, r.fn)

	stop := make(chan struct{})
	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					d.Do()
				}
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					d.Flush()
					time.Sleep(100 * time.Microsecond)
				}
			}
		})
	}

	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()

	// After the storm stops the debouncer must settle: no pending call and
	// no leftover timer.
	require.Eventually(t, settled(d), time.Second, tick, "debouncer should settle")

	n := r.count()
	require.NotZero(t, n, "fn never called")
	time.Sleep(5 * wait)
	require.Equal(t, n, r.count(), "fn fired after settling")
}

func TestConcurrent_NoLostTrailingCall(t *testing.T) {
	t.Parallel()

	// Every Do must be followed by a fn invocation that starts after it.
	const (
		wait    = 5 * time.Millisecond
		maxWait = 25 * time.Millisecond
	)
	var lastFn atomic.Int64 // UnixNano of last fn start
	d := newTestDebouncer(wait, maxWait, func() { lastFn.Store(time.Now().UnixNano()) })

	var lastDo atomic.Int64
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 100 {
				d.Do()
				now := time.Now().UnixNano()
				for {
					old := lastDo.Load()
					if now <= old || lastDo.CompareAndSwap(old, now) {
						break
					}
				}
				time.Sleep(200 * time.Microsecond)
			}
		})
	}
	wg.Wait()

	require.Eventually(t, settled(d), time.Second, tick, "should settle")

	// lastDo is recorded after d.Do returns, so fn must start >= (Do start).
	// We conservatively require that some fn run started after the final Do
	// *began*; recorded lastDo is slightly later, so allow a 1ms grace.
	require.GreaterOrEqual(t, lastFn.Load(), lastDo.Load()-int64(time.Millisecond),
		"last fn run precedes final Do: trailing call lost")
}

func TestConcurrent_ReentrantDoFromFnUnderLoad(t *testing.T) {
	t.Parallel()

	const wait = 2 * time.Millisecond
	var calls atomic.Int32
	var d *Debouncer
	d = newTestDebouncer(wait, 10*time.Millisecond, func() {
		if calls.Add(1) < 50 {
			d.Do()
		}
	})

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				d.Do()
				time.Sleep(100 * time.Microsecond)
			}
		})
	}
	wg.Wait()

	require.Eventually(t, func() bool { return calls.Load() >= 50 }, 5*time.Second, tick,
		"reentrant chain should complete")
	require.Eventually(t, settled(d), time.Second, tick, "should settle")
}

// -----------------------------------------------------------------------------
// Table-driven scheduling scenarios
// -----------------------------------------------------------------------------

func TestSchedule_Scenarios(t *testing.T) {
	t.Parallel()

	type step struct {
		sleepBefore time.Duration // sleep before this Do
	}
	tests := []struct {
		name      string
		wait      time.Duration
		maxWait   time.Duration
		steps     []step
		wantFires int
	}{
		{
			name:      "single call",
			wait:      40 * time.Millisecond,
			maxWait:   400 * time.Millisecond,
			steps:     []step{{0}},
			wantFires: 1,
		},
		{
			name:    "burst then silence",
			wait:    40 * time.Millisecond,
			maxWait: 400 * time.Millisecond,
			steps: []step{
				{0}, {5 * time.Millisecond}, {5 * time.Millisecond}, {5 * time.Millisecond},
			},
			wantFires: 1,
		},
		{
			name:    "two bursts separated by more than wait",
			wait:    40 * time.Millisecond,
			maxWait: 400 * time.Millisecond,
			steps: []step{
				{0}, {5 * time.Millisecond},
				{150 * time.Millisecond}, {5 * time.Millisecond},
			},
			wantFires: 2,
		},
		{
			name:    "three isolated calls",
			wait:    30 * time.Millisecond,
			maxWait: 300 * time.Millisecond,
			steps: []step{
				{0}, {120 * time.Millisecond}, {120 * time.Millisecond},
			},
			wantFires: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecorder()
			d := newTestDebouncer(tc.wait, tc.maxWait, r.fn)

			for _, s := range tc.steps {
				time.Sleep(s.sleepBefore)
				d.Do()
			}
			// Let the final window close, then verify nothing else fires.
			time.Sleep(tc.wait + 150*time.Millisecond)

			require.Equal(t, tc.wantFires, r.count())
		})
	}
}

// -----------------------------------------------------------------------------
// Misc edge cases
// -----------------------------------------------------------------------------

func TestFn_ReceivesNoConcurrentFireFromSupersededTimer(t *testing.T) {
	t.Parallel()

	// Do repeatedly with a tiny wait so many timers are stopped/superseded.
	// Each Do/fire cycle must produce at most one fn call per pending window.
	const wait = time.Millisecond
	var calls atomic.Int32
	d := newTestDebouncer(wait, 50*time.Millisecond, func() { calls.Add(1) })

	const doCalls = 500
	for range doCalls {
		d.Do()
	}
	require.Eventually(t, settled(d), time.Second, tick, "should settle")
	time.Sleep(10 * wait)

	got := int(calls.Load())
	require.GreaterOrEqual(t, got, 1)
	require.LessOrEqual(t, got, doCalls)
}

func TestDo_MultipleIndependentDebouncers(t *testing.T) {
	t.Parallel()

	const wait = 30 * time.Millisecond
	r1, r2 := newRecorder(), newRecorder()
	d1 := newTestDebouncer(wait, time.Second, r1.fn)
	d2 := newTestDebouncer(wait, time.Second, r2.fn)

	d1.Do()
	d1.Do()
	d2.Do()
	d1.Flush()

	time.Sleep(3 * wait)
	require.Equal(t, 1, r1.count(), "d1")
	require.Equal(t, 1, r2.count(), "d2 must be independent of d1")
}

// -----------------------------------------------------------------------------
// Benchmarks
// -----------------------------------------------------------------------------

func BenchmarkDo(b *testing.B) {
	d := newTestDebouncer(time.Hour, time.Hour, func() {})
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		d.Do()
	}
	b.StopTimer()
	d.Flush()
}

func BenchmarkDo_Parallel(b *testing.B) {
	d := newTestDebouncer(time.Hour, time.Hour, func() {})
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			d.Do()
		}
	})
	b.StopTimer()
	d.Flush()
}

func BenchmarkDoFlush(b *testing.B) {
	d := newTestDebouncer(time.Hour, time.Hour, func() {})
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		d.Do()
		d.Flush()
	}
}
