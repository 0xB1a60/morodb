package fasttime

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNowIsCloseToTimeNow(t *testing.T) {
	t.Parallel()

	got := Now()
	want := time.Now().UnixMilli()

	const tolerance = 100

	diff := want - got
	require.GreaterOrEqual(t, diff, int64(0))
	require.LessOrEqual(t, diff, int64(tolerance))
}

func TestNowIsNonDecreasing(t *testing.T) {
	t.Parallel()

	prev := Now()

	for range 10_000 {
		got := Now()

		require.GreaterOrEqual(t, got, prev)
		prev = got
	}
}

func TestNowUpdates(t *testing.T) {
	t.Parallel()

	before := Now()

	deadline := time.Now().Add(100 * time.Millisecond)

	for time.Now().Before(deadline) {
		if Now() > before {
			return
		}

		time.Sleep(time.Millisecond)
	}

	require.Greater(t, Now(), before)
}

func TestNowConcurrent(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 100
		iterations = 10_000
	)

	var wg sync.WaitGroup
	wg.Add(goroutines)

	for range goroutines {
		go func() {
			defer wg.Done()

			for range iterations {
				_ = Now()
			}
		}()
	}

	wg.Wait()
}
