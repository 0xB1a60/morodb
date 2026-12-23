package vtracker

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAddAndGetAll(t *testing.T) {
	t.Parallel()

	c := New()

	release1 := c.Add(1)
	_ = c.Add(2)

	keys := c.GetAll()
	require.Len(t, keys, 2)

	seen := map[uint64]bool{}
	for _, k := range keys {
		seen[k] = true
	}
	require.True(t, seen[1], "expected key 1 to be present")
	require.True(t, seen[2], "expected key 2 to be present")

	// release key 1 once -> should go to zero and be removed by GetAll
	release1()

	keys = c.GetAll()
	require.Len(t, keys, 1)
	require.Equal(t, uint64(2), keys[0])
}

func TestMultipleAddAndFullRelease(t *testing.T) {
	t.Parallel()

	c := New()

	r1a := c.Add(1)
	r1b := c.Add(1)

	keys := c.GetAll()
	require.Len(t, keys, 1)
	require.Equal(t, uint64(1), keys[0])

	r1a()
	r1b()

	keys = c.GetAll()
	require.Empty(t, keys)
}

func TestDoubleReleasePanics(t *testing.T) {
	t.Parallel()

	c := New()

	release := c.Add(1)

	release()
	require.Panics(t, release, "expected panic on double release")
}

func TestGetAllEmpty(t *testing.T) {
	t.Parallel()

	c := New()
	defer c.Close()

	keys := c.GetAll()
	require.NotNil(t, keys)
	require.Empty(t, keys)
}

func TestReleasedKeyCanBeAddedAgain(t *testing.T) {
	t.Parallel()

	c := New()
	defer c.Close()

	c.Add(7)()
	require.Empty(t, c.GetAll())

	release := c.Add(7)
	require.Equal(t, []uint64{7}, c.GetAll())

	release()
	require.Empty(t, c.GetAll())
}

func TestPartialReleaseKeepsKey(t *testing.T) {
	t.Parallel()

	c := New()
	defer c.Close()

	r1 := c.Add(3)
	_ = c.Add(3)
	_ = c.Add(3)

	r1()
	require.Equal(t, []uint64{3}, c.GetAll())
}

func TestReleaseOnlyAffectsItsOwnKey(t *testing.T) {
	t.Parallel()

	c := New()
	defer c.Close()

	release1 := c.Add(1)
	_ = c.Add(2)

	release1()
	require.Equal(t, []uint64{2}, c.GetAll())
	// a second release of key 1 must still panic, even though key 2 is held
	require.Panics(t, release1)
}

func TestZeroKey(t *testing.T) {
	t.Parallel()

	c := New()
	defer c.Close()

	release := c.Add(0)
	require.Equal(t, []uint64{0}, c.GetAll())
	release()
	require.Empty(t, c.GetAll())
}

func TestConcurrentAddAndRelease(t *testing.T) {
	t.Parallel()

	c := New()
	defer c.Close()

	const workers = 16
	const perWorker = 500

	held := c.Add(99)

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range perWorker {
				release := c.Add(uint64((w*perWorker + i) % 8))
				_ = c.GetAll()
				release()
			}
		})
	}
	wg.Wait()

	// every temporary key went back to zero, only the held key remains
	require.Equal(t, []uint64{99}, c.GetAll())
	held()
	require.Empty(t, c.GetAll())
}

func TestClose(t *testing.T) {
	t.Parallel()

	c := New()
	release := c.Add(1)

	c.Close()

	// the tracker stays usable for reads and releases after Close
	require.Equal(t, []uint64{1}, c.GetAll())
	release()
	require.Empty(t, c.GetAll())
}
