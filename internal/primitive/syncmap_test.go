package primitive

import (
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSyncMap_StoreAndLoad(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]

	v, ok := m.Load("missing")
	require.False(t, ok)
	require.Zero(t, v)

	m.Store("a", 1)
	v, ok = m.Load("a")
	require.True(t, ok)
	require.Equal(t, 1, v)

	m.Store("a", 2)
	v, _ = m.Load("a")
	require.Equal(t, 2, v)
}

func TestSyncMap_LoadMissingReturnsZeroForPointerValues(t *testing.T) {
	t.Parallel()

	var m SyncMap[int, *string]

	v, ok := m.Load(1)

	require.False(t, ok)
	require.Nil(t, v)
}

func TestSyncMap_LoadOrStore(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, string]

	actual, loaded := m.LoadOrStore("k", "first")
	require.False(t, loaded)
	require.Equal(t, "first", actual)

	actual, loaded = m.LoadOrStore("k", "second")
	require.True(t, loaded)
	require.Equal(t, "first", actual)
}

func TestSyncMap_LoadAndDelete(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]
	m.Store("k", 7)

	v, loaded := m.LoadAndDelete("k")
	require.True(t, loaded)
	require.Equal(t, 7, v)

	v, loaded = m.LoadAndDelete("k")
	require.False(t, loaded)
	require.Zero(t, v)

	_, ok := m.Load("k")
	require.False(t, ok)
}

func TestSyncMap_Delete(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]
	m.Store("k", 1)

	m.Delete("k")
	m.Delete("never existed")

	_, ok := m.Load("k")
	require.False(t, ok)
}

func TestSyncMap_Swap(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]

	prev, loaded := m.Swap("k", 1)
	require.False(t, loaded)
	require.Zero(t, prev)

	prev, loaded = m.Swap("k", 2)
	require.True(t, loaded)
	require.Equal(t, 1, prev)

	v, _ := m.Load("k")
	require.Equal(t, 2, v)
}

func TestSyncMap_CompareAndSwap(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]
	m.Store("k", 1)

	require.False(t, m.CompareAndSwap("k", 99, 2))
	require.False(t, m.CompareAndSwap("missing", 1, 2))
	require.True(t, m.CompareAndSwap("k", 1, 2))

	v, _ := m.Load("k")
	require.Equal(t, 2, v)
}

func TestSyncMap_CompareAndDelete(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]
	m.Store("k", 1)

	require.False(t, m.CompareAndDelete("k", 99))
	require.False(t, m.CompareAndDelete("missing", 1))
	require.True(t, m.CompareAndDelete("k", 1))

	_, ok := m.Load("k")
	require.False(t, ok)
}

func TestSyncMap_Range(t *testing.T) {
	t.Parallel()

	var m SyncMap[int, string]
	for i := range 10 {
		m.Store(i, strconv.Itoa(i))
	}

	seen := map[int]string{}
	m.Range(func(k int, v string) bool {
		seen[k] = v
		return true
	})

	require.Len(t, seen, 10)
	for i := range 10 {
		require.Equal(t, strconv.Itoa(i), seen[i])
	}
}

func TestSyncMap_Range_StopsWhenCallbackReturnsFalse(t *testing.T) {
	t.Parallel()

	var m SyncMap[int, int]
	for i := range 10 {
		m.Store(i, i)
	}

	calls := 0
	m.Range(func(int, int) bool {
		calls++
		return false
	})

	require.Equal(t, 1, calls)
}

func TestSyncMap_Range_EmptyMap(t *testing.T) {
	t.Parallel()

	var m SyncMap[int, int]

	m.Range(func(int, int) bool {
		require.Fail(t, "callback must not be called")
		return true
	})
}

func TestSyncMap_CollectAndDrop(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]
	m.Store("a", 1)
	m.Store("b", 2)
	m.Store("c", 3)

	got := m.CollectAndDrop()

	require.Equal(t, map[string]int{"a": 1, "b": 2, "c": 3}, got)

	again := m.CollectAndDrop()
	require.NotNil(t, again)
	require.Empty(t, again)

	_, ok := m.Load("a")
	require.False(t, ok)
}

func TestSyncMap_CollectAndDrop_OnEmptyMapReturnsEmptyNonNilMap(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]

	got := m.CollectAndDrop()

	require.NotNil(t, got)
	require.Empty(t, got)
}

func TestSyncMap_CollectAndDrop_ResultIsIndependentOfMap(t *testing.T) {
	t.Parallel()

	var m SyncMap[string, int]
	m.Store("a", 1)

	got := m.CollectAndDrop()
	m.Store("b", 2)

	require.Equal(t, map[string]int{"a": 1}, got)
}

func TestSyncMap_ConcurrentUse(t *testing.T) {
	t.Parallel()

	var m SyncMap[int, int]
	var wg sync.WaitGroup

	for g := range 16 {
		wg.Go(func() {
			for i := range 200 {
				k := g*1000 + i
				m.Store(k, i)
				v, ok := m.Load(k)
				require.True(t, ok)
				require.Equal(t, i, v)
			}
		})
	}
	wg.Wait()

	require.Len(t, m.CollectAndDrop(), 16*200)
}
