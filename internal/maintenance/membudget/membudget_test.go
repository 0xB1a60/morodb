package membudget

import (
	"context"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func noTask() error {
	return nil
}

func TestDo_NeverOverBudget(t *testing.T) {
	t.Parallel()

	const size = 100
	budget := New(size)

	var used, tasks atomic.Int64
	g, ctx := errgroup.WithContext(t.Context())
	for range 500 {
		// some cost more than the whole budget
		cost := rand.Int64N(size*3/2) + 1
		g.Go(func() error {
			return budget.Do(ctx, cost, func() error {
				tasks.Add(1)
				taken := min(cost, size)
				if now := used.Add(taken); now > size {
					t.Errorf("%d in use, the budget is %d", now, size)
				}
				used.Add(-taken)
				return nil
			})
		})
	}
	require.NoError(t, g.Wait())
	require.EqualValues(t, 500, tasks.Load())
}

func TestDo_OversizedRunsAlone(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		budget := New(100)

		finish := make(chan struct{})
		var oversizedRuns, smallRuns atomic.Bool
		go func() {
			assertNoError(t, budget.Do(t.Context(), 1_000, func() error {
				oversizedRuns.Store(true)
				<-finish
				return nil
			}))
		}()
		synctest.Wait()
		require.True(t, oversizedRuns.Load())

		go func() {
			assertNoError(t, budget.Do(t.Context(), 1, func() error {
				smallRuns.Store(true)
				return nil
			}))
		}()
		synctest.Wait()
		require.False(t, smallRuns.Load())

		close(finish)
		synctest.Wait()
		require.True(t, smallRuns.Load())
	})
}

func TestDo_CancelledWhileWaiting(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		budget := New(100)

		finish := make(chan struct{})
		go func() {
			assertNoError(t, budget.Do(t.Context(), 60, func() error {
				<-finish
				return nil
			}))
		}()
		synctest.Wait()

		ctx, cancel := context.WithCancel(t.Context())
		waiting := make(chan error, 1)
		go func() {
			waiting <- budget.Do(ctx, 60, func() error {
				t.Error("the cancelled task ran")
				return nil
			})
		}()
		synctest.Wait()
		require.Empty(t, waiting)

		cancel()
		require.ErrorIs(t, <-waiting, context.Canceled)

		// the cancelled task took nothing, and does not block the ones after it
		require.NoError(t, budget.Do(t.Context(), 40, noTask))

		close(finish)
		synctest.Wait()
		require.NoError(t, budget.Do(t.Context(), 100, noTask))
	})
}

func TestDo_GivesBackAfterError(t *testing.T) {
	t.Parallel()

	budget := New(100)
	for range 3 {
		require.ErrorIs(t, budget.Do(t.Context(), 100, func() error {
			return context.DeadlineExceeded
		}), context.DeadlineExceeded)
	}
	require.True(t, budget.sem.TryAcquire(100))
}

func TestUploadCost(t *testing.T) {
	t.Parallel()

	require.EqualValues(t, 3_000, UploadCost(1_000))
	require.EqualValues(t, 48<<20, UploadCost(16<<20))
	require.EqualValues(t, 48<<20, UploadCost(1<<30))
}

// assertNoError is for the goroutines, which cannot stop the test
func assertNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}
