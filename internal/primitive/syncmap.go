package primitive

import (
	"log"
	"sync"
)

// SyncMap is a generic, type-safe wrapper around sync.Map.
// Nil values for key and value are not allowed.
type SyncMap[K comparable, V any] struct {
	m sync.Map
}

// Store sets the value for a key.
func (m *SyncMap[K, V]) Store(key K, value V) {
	if any(key) == nil || any(value) == nil {
		log.Fatalf("BUG: key or value is nil, key: %v, value: %v", key, value)
	}

	m.m.Store(key, value)
}

// Load returns the value stored in the map for a key, or the zero value
// and false if no value is present.
func (m *SyncMap[K, V]) Load(key K) (V, bool) {
	v, ok := m.m.Load(key)
	if !ok {
		var zero V
		return zero, false
	}
	return v.(V), true
}

// LoadOrStore returns the existing value for the key if present.
// Otherwise, it stores and returns the given value.
// The loaded result is true if the value was loaded, false if stored.
func (m *SyncMap[K, V]) LoadOrStore(key K, value V) (V, bool) {
	v, loaded := m.m.LoadOrStore(key, value)
	return v.(V), loaded
}

// LoadAndDelete deletes the value for a key, returning the previous value
// if any. The loaded result reports whether the key was present.
func (m *SyncMap[K, V]) LoadAndDelete(key K) (V, bool) {
	v, loaded := m.m.LoadAndDelete(key)
	if !loaded {
		var zero V
		return zero, false
	}
	return v.(V), true
}

// Delete deletes the value for a key.
func (m *SyncMap[K, V]) Delete(key K) {
	m.m.Delete(key)
}

// Swap swaps the value for a key and returns the previous value if any.
func (m *SyncMap[K, V]) Swap(key K, value V) (V, bool) {
	v, loaded := m.m.Swap(key, value)
	if !loaded {
		var zero V
		return zero, false
	}
	return v.(V), true
}

// CompareAndSwap swaps the old and new values for a key
// if the value stored in the map is equal to oldValue.
// Requires V to be comparable.
func (m *SyncMap[K, V]) CompareAndSwap(key K, oldValue, newValue V) bool {
	return m.m.CompareAndSwap(key, oldValue, newValue)
}

// CompareAndDelete deletes a key if its value is equal to old.
func (m *SyncMap[K, V]) CompareAndDelete(key K, old V) bool {
	return m.m.CompareAndDelete(key, old)
}

// Range calls f sequentially for each key and value present in the map.
// If f returns false, Range stops the iteration.
func (m *SyncMap[K, V]) Range(f func(key K, value V) bool) {
	m.m.Range(func(k, v any) bool {
		return f(k.(K), v.(V))
	})
}

func (m *SyncMap[K, V]) CollectAndDrop() map[K]V {
	data := make(map[K]V)
	m.Range(func(k K, v V) bool {
		data[k] = v
		m.Delete(k)
		return true
	})
	return data
}
