package slicegroup

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWait_NoTasks(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())

	res, err := sg.Wait()
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Empty(t, res)
}

func TestGo_CollectsAllResults(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())

	for i := range 10 {
		sg.Go(func(ctx context.Context) (*int, error) {
			return &i, nil
		})
	}

	res, err := sg.Wait()
	require.NoError(t, err)
	require.ElementsMatch(t, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, res)
}

func TestGoMany_CollectsAllResults(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())

	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{1, 2, 3}, nil })
	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{4, 5}, nil })
	sg.GoMany(func(ctx context.Context) ([]int, error) { return nil, nil })
	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{}, nil })

	res, err := sg.Wait()
	require.NoError(t, err)
	require.ElementsMatch(t, []int{1, 2, 3, 4, 5}, res)
}

func TestGoAndGoMany_Mixed(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())

	one := 1
	sg.Go(func(ctx context.Context) (*int, error) { return &one, nil }).
		GoMany(func(ctx context.Context) ([]int, error) { return []int{2, 3}, nil })

	res, err := sg.Wait()
	require.NoError(t, err)
	require.ElementsMatch(t, []int{1, 2, 3}, res)
}

func TestGo_ReturnsSameInstanceForChaining(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())

	v := 1
	require.Same(t, sg, sg.Go(func(ctx context.Context) (*int, error) { return &v, nil }))
	require.Same(t, sg, sg.GoMany(func(ctx context.Context) ([]int, error) { return nil, nil }))

	_, err := sg.Wait()
	require.NoError(t, err)
}

func TestGo_ErrorReturnsNilAndError(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	wantErr := fmt.Errorf("boom")

	ok := 1
	sg.Go(func(ctx context.Context) (*int, error) { return &ok, nil })
	sg.Go(func(ctx context.Context) (*int, error) { return nil, wantErr })

	res, err := sg.Wait()
	require.ErrorIs(t, err, wantErr)
	require.Nil(t, res)
}

func TestGoMany_ErrorReturnsNilAndError(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	wantErr := fmt.Errorf("boom")

	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{1, 2}, nil })
	sg.GoMany(func(ctx context.Context) ([]int, error) { return nil, wantErr })

	res, err := sg.Wait()
	require.ErrorIs(t, err, wantErr)
	require.Nil(t, res)
}

func TestWait_ReturnsFirstError(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	first := fmt.Errorf("first")
	second := fmt.Errorf("second")

	release := make(chan struct{})

	sg.Go(func(ctx context.Context) (*int, error) {
		defer close(release)
		return nil, first
	})
	sg.Go(func(ctx context.Context) (*int, error) {
		// Fail only after the first task failed.
		<-release
		<-ctx.Done()
		return nil, second
	})

	_, err := sg.Wait()
	require.ErrorIs(t, err, first)
}

func TestError_CancelsContextForOtherTasks(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	wantErr := fmt.Errorf("boom")

	var sawCancel atomic.Bool

	sg.Go(func(ctx context.Context) (*int, error) {
		select {
		case <-ctx.Done():
			sawCancel.Store(true)
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, fmt.Errorf("context was not cancelled")
		}
	})
	sg.Go(func(ctx context.Context) (*int, error) {
		return nil, wantErr
	})

	_, err := sg.Wait()
	require.ErrorIs(t, err, wantErr)
	require.True(t, sawCancel.Load(), "expected sibling task to observe context cancellation")
}

func TestParentContextCancellation_IsPropagated(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	sg := New[int](ctx)

	started := make(chan struct{})

	sg.Go(func(ctx context.Context) (*int, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	<-started
	cancel()

	res, err := sg.Wait()
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, res)
}

func TestTasksReceiveNonNilContext(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())

	sg.Go(func(ctx context.Context) (*int, error) {
		require.NotNil(t, ctx)
		require.NoError(t, ctx.Err())
		v := 1
		return &v, nil
	})

	_, err := sg.Wait()
	require.NoError(t, err)
}

func TestWithLimit_BoundsConcurrency(t *testing.T) {
	t.Parallel()

	const (
		limit = 2
		tasks = 10
	)

	sg := New[int](context.Background(), WithLimit(limit))

	var current, peak atomic.Int32

	for i := range tasks {
		sg.Go(func(ctx context.Context) (*int, error) {
			n := current.Add(1)
			defer current.Add(-1)

			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}

			time.Sleep(10 * time.Millisecond)
			return &i, nil
		})
	}

	res, err := sg.Wait()
	require.NoError(t, err)
	require.Len(t, res, tasks)
	require.LessOrEqual(t, peak.Load(), int32(limit))
}

func TestWithLimit_One_RunsSequentially(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background(), WithLimit(1))

	var current, peak atomic.Int32

	for i := range 5 {
		sg.GoMany(func(ctx context.Context) ([]int, error) {
			n := current.Add(1)
			defer current.Add(-1)

			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}

			time.Sleep(5 * time.Millisecond)
			return []int{i}, nil
		})
	}

	res, err := sg.Wait()
	require.NoError(t, err)
	require.Len(t, res, 5)
	require.EqualValues(t, 1, peak.Load())
}

func TestDefaultLimit_WhenLimitIsZero(t *testing.T) {
	t.Parallel()

	// Zero limit falls back to ioconcurrency.Max and must not block or panic.
	sg := New[int](context.Background(), WithLimit(0))

	for i := range 20 {
		sg.Go(func(ctx context.Context) (*int, error) { return &i, nil })
	}

	res, err := sg.Wait()
	require.NoError(t, err)
	require.Len(t, res, 20)
}

// Run with -race to verify the mutex protects the shared slice.
func TestConcurrentAppends_AreSafe(t *testing.T) {
	t.Parallel()

	const n = 500

	sg := New[int](context.Background(), WithLimit(50))

	want := make([]int, 0, n)
	for i := range n {
		want = append(want, i)

		if i%2 == 0 {
			sg.Go(func(ctx context.Context) (*int, error) { return &i, nil })
		} else {
			sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{i}, nil })
		}
	}

	res, err := sg.Wait()
	require.NoError(t, err)
	require.ElementsMatch(t, want, res)
}

func TestStructResultType(t *testing.T) {
	t.Parallel()

	type item struct {
		ID   int
		Name string
	}

	sg := New[item](context.Background())

	sg.Go(func(ctx context.Context) (*item, error) { return &item{ID: 1, Name: "a"}, nil })
	sg.GoMany(func(ctx context.Context) ([]item, error) {
		return []item{{ID: 2, Name: "b"}, {ID: 3, Name: "c"}}, nil
	})

	res, err := sg.Wait()
	require.NoError(t, err)
	require.ElementsMatch(t, []item{
		{ID: 1, Name: "a"},
		{ID: 2, Name: "b"},
		{ID: 3, Name: "c"},
	}, res)
}

func TestWithLimit_SetsConfigLimit(t *testing.T) {
	t.Parallel()

	var cfg Config
	WithLimit(7)(&cfg)

	require.Equal(t, 7, cfg.Limit)
}

func TestWithLimit_LastOptionWins(t *testing.T) {
	t.Parallel()

	var cfg Config
	for _, opt := range []Option{WithLimit(1), WithLimit(2), WithLimit(3)} {
		opt(&cfg)
	}

	require.Equal(t, 3, cfg.Limit)
}

func TestNew_ReturnsEmptyNonNilResultWithoutTasks(t *testing.T) {
	t.Parallel()

	sg := New[string](context.Background(), WithLimit(3))

	res, err := sg.Wait()

	require.NoError(t, err)
	require.NotNil(t, res)
	require.Empty(t, res)
}

func TestWait_CanBeCalledTwice(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{1, 2}, nil })

	first, err := sg.Wait()
	require.NoError(t, err)

	second, err := sg.Wait()
	require.NoError(t, err)

	require.ElementsMatch(t, first, second)
}

func TestWait_ErrorIsStableAcrossCalls(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	boom := fmt.Errorf("boom")
	sg.Go(func(ctx context.Context) (*int, error) { return nil, boom })

	_, err1 := sg.Wait()
	res, err2 := sg.Wait()

	require.ErrorIs(t, err1, boom)
	require.ErrorIs(t, err2, boom)
	require.Nil(t, res)
}

func TestNew_CancelledParentContextIsVisibleToTasks(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	sg := New[int](ctx)
	sg.Go(func(ctx context.Context) (*int, error) {
		return nil, ctx.Err()
	})

	res, err := sg.Wait()

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, res)
}

func TestWait_ContextIsCancelledAfterWait(t *testing.T) {
	t.Parallel()

	var captured context.Context

	sg := New[int](context.Background())
	sg.Go(func(ctx context.Context) (*int, error) {
		captured = ctx //nolint:fatcontext // checked after Wait
		v := 1
		return &v, nil
	})

	_, err := sg.Wait()
	require.NoError(t, err)

	// errgroup releases its context once Wait returned
	require.Error(t, captured.Err())
}

func TestWithLimit_Negative_DoesNotLimit(t *testing.T) {
	t.Parallel()

	const tasks = 8
	var running atomic.Int32
	release := make(chan struct{})
	allStarted := make(chan struct{})

	sg := New[int](context.Background(), WithLimit(-1))
	for i := range tasks {
		sg.Go(func(ctx context.Context) (*int, error) {
			if running.Add(1) == tasks {
				close(allStarted)
			}
			<-release
			return &i, nil
		})
	}

	<-allStarted
	close(release)

	res, err := sg.Wait()
	require.NoError(t, err)
	require.Len(t, res, tasks)
}

func TestGoMany_ResultsFromSameTaskStayTogether(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	for base := 0; base < 50; base += 10 {
		sg.GoMany(func(ctx context.Context) ([]int, error) {
			out := make([]int, 10)
			for i := range out {
				out[i] = base + i
			}
			return out, nil
		})
	}

	res, err := sg.Wait()
	require.NoError(t, err)
	require.Len(t, res, 50)

	// every block of ten is appended atomically, so it stays contiguous and ordered
	for i := 0; i < len(res); i += 10 {
		for j := 1; j < 10; j++ {
			require.Equal(t, res[i]+j, res[i+j])
		}
	}
}

func TestGo_PointerResultIsCopiedIntoSlice(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background())
	v := 1
	sg.Go(func(ctx context.Context) (*int, error) { return &v, nil })

	res, err := sg.Wait()
	require.NoError(t, err)

	v = 99

	require.Equal(t, []int{1}, res)
}

func TestGoMany_ErrorDiscardsPartialResultsOfOtherTasks(t *testing.T) {
	t.Parallel()

	sg := New[int](context.Background(), WithLimit(1))
	boom := fmt.Errorf("boom")

	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{1, 2, 3}, nil })
	sg.GoMany(func(ctx context.Context) ([]int, error) { return []int{4}, boom })

	res, err := sg.Wait()

	require.ErrorIs(t, err, boom)
	require.Nil(t, res)
}
