package changewatcher

import (
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func testKey(name string) types.KVGet {
	return types.KVGet{Keyspace: "default", Key: name}
}

func subscriptionsOf(ki *keyIndex, key types.KVGet) []uint64 {
	contentIds := make([]uint64, 0)
	ki.forEachSubscription(key, func(contentId uint64) {
		contentIds = append(contentIds, contentId)
	})
	slices.Sort(contentIds)
	return contentIds
}

func TestKeyIndex_Subscriptions(t *testing.T) {
	t.Parallel()

	a, b := testKey("a"), testKey("b")

	ki := newKeyIndex()
	ki.add(1, []types.KVGet{a, b})
	ki.add(2, []types.KVGet{a})
	ki.add(3, []types.KVGet{a})
	// adding it again changes nothing
	ki.add(1, []types.KVGet{a, b})

	require.Equal(t, []uint64{1, 2, 3}, subscriptionsOf(ki, a))
	require.Equal(t, []uint64{1}, subscriptionsOf(ki, b))
	require.Empty(t, subscriptionsOf(ki, testKey("c")))

	// not one of its subscriptions
	ki.remove(2, []types.KVGet{b, testKey("c")})
	require.True(t, ki.has(b))

	ki.remove(1, []types.KVGet{a, b})
	require.Equal(t, []uint64{2, 3}, subscriptionsOf(ki, a))
	require.False(t, ki.has(b))

	ki.remove(2, []types.KVGet{a})
	ki.remove(3, []types.KVGet{a})
	require.Empty(t, ki.keys)
}

func TestKeyIndex_ExpiryIsKeptUntilTheLastSubscriptionLeaves(t *testing.T) {
	t.Parallel()

	a := testKey("a")

	ki := newKeyIndex()
	ki.add(1, []types.KVGet{a})
	ki.add(2, []types.KVGet{a})
	ki.setExpiry(a, 5, new(int64(100)))
	ki.setExpiry(testKey("not watched"), 5, new(int64(100)))
	require.Len(t, ki.expiries, 1)

	ki.remove(1, []types.KVGet{a})
	require.Len(t, ki.expiries, 1)

	ki.remove(2, []types.KVGet{a})
	require.Empty(t, ki.expiries)
}

func TestKeyIndex_SetExpiry(t *testing.T) {
	t.Parallel()

	a := testKey("a")
	now := time.Unix(1_000, 0)

	for name, tc := range map[string]struct {
		set      func(ki *keyIndex)
		expected *Expiry
	}{
		"expired": {
			set:      func(ki *keyIndex) { ki.setExpiry(a, 1, new(int64(999))) },
			expected: &Expiry{Version: 1, At: 999},
		},
		"expires now": {
			set: func(ki *keyIndex) { ki.setExpiry(a, 1, new(int64(1_000))) },
		},
		"extended": {
			set: func(ki *keyIndex) {
				ki.setExpiry(a, 1, new(int64(999)))
				ki.setExpiry(a, 2, new(int64(2_000)))
			},
		},
		"shortened": {
			set: func(ki *keyIndex) {
				ki.setExpiry(a, 1, new(int64(2_000)))
				ki.setExpiry(a, 2, new(int64(999)))
			},
			expected: &Expiry{Version: 2, At: 999},
		},
		"removed": {
			set: func(ki *keyIndex) {
				ki.setExpiry(a, 1, new(int64(999)))
				ki.setExpiry(a, 2, nil)
			},
		},
		"older version is ignored": {
			set: func(ki *keyIndex) {
				ki.setExpiry(a, 2, new(int64(999)))
				ki.setExpiry(a, 1, nil)
				ki.setExpiry(a, 1, new(int64(2_000)))
			},
			expected: &Expiry{Version: 2, At: 999},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ki := newKeyIndex()
			ki.add(1, []types.KVGet{a})
			tc.set(ki)

			key, expiry, ok := ki.popExpired(now)
			require.Equal(t, tc.expected != nil, ok)
			if ok {
				require.Equal(t, a, key)
				require.Equal(t, *tc.expected, expiry)
			}

			// reported once
			_, _, ok = ki.popExpired(now)
			require.False(t, ok)
			require.True(t, ki.has(a), "the key is still watched")
		})
	}
}

// compares the index with a plain map after random operations
func TestKeyIndex_Random(t *testing.T) {
	t.Parallel()

	const keyCount = 3_000

	ki := newKeyIndex()
	expected := make(map[types.KVGet]Expiry)

	for version := uint64(1); version <= 50_000; version++ {
		key := testKey(strconv.Itoa(rand.IntN(keyCount)))
		if !ki.has(key) {
			ki.add(1, []types.KVGet{key})
		}

		switch rand.IntN(5) {
		case 0:
			ki.setExpiry(key, version, nil)
			delete(expected, key)
		case 1:
			ki.remove(1, []types.KVGet{key})
			delete(expected, key)
		default:
			at := rand.Int64N(10_000)
			ki.setExpiry(key, version, &at)
			expected[key] = Expiry{Version: version, At: at}
		}
	}
	require.Len(t, ki.expiries, len(expected))

	for _, second := range []int64{2_500, 5_000, 10_000} {
		now := time.Unix(second, 0)

		lastAt := int64(-1)
		for {
			key, expiry, ok := ki.popExpired(now)
			if !ok {
				break
			}
			require.Equal(t, expected[key], expiry)
			require.GreaterOrEqual(t, expiry.At, lastAt, "not in expire order")
			lastAt = expiry.At
			delete(expected, key)
		}

		for expiry := range maps.Values(expected) {
			require.False(t, expiry.isExpired(now), "an expired key was not returned")
		}
	}
	require.Empty(t, expected)
	require.LessOrEqual(t, cap(ki.expiries), 1_024, "the memory of the expired keys is not released")
}
