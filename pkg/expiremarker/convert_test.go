package expiremarker

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestToStorage_TTL(t *testing.T) {
	t.Parallel()

	ttl := uint64(42)
	got := ToStorage(ExpireMarker{TTL: &ttl})
	require.NotNil(t, got)
	require.Equal(t, "+42", got)
}

func TestToStorage_Time(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	got := ToStorage(ExpireMarker{Time: &tm})
	require.NotNil(t, got)
	require.Equal(t, strconv.FormatInt(tm.Unix(), 10), got)
}

func TestFromStorage_TTL_NotExpired(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := "+100"
	now := serverTime.Add(50 * time.Second)

	value, expired, err := IsExpired(raw, func() (*time.Time, error) {
		return &serverTime, nil
	}, now)

	require.NoError(t, err)
	require.False(t, expired)
	require.NotNil(t, value)
	require.True(t, value.Equal(serverTime.Add(100*time.Second)))
}

func TestFromStorage_TTL_Expired(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := "+100"
	now := serverTime.Add(200 * time.Second)

	value, expired, err := IsExpired(raw, func() (*time.Time, error) {
		return &serverTime, nil
	}, now)

	require.NoError(t, err)
	require.True(t, expired)
	require.NotNil(t, value)
	require.True(t, value.Equal(serverTime.Add(100*time.Second)))
}

func TestFromStorage_TTL_FetchError(t *testing.T) {
	t.Parallel()

	raw := "+100"
	fetchErr := fmt.Errorf("boom")

	value, expired, err := IsExpired(raw, func() (*time.Time, error) {
		return nil, fetchErr
	}, time.Now())

	require.Error(t, err)
	require.Equal(t, fetchErr, err)
	require.False(t, expired)
	require.Nil(t, value)
}

func TestFromStorage_TTL_InvalidNumber_Panics(t *testing.T) {
	t.Parallel()

	raw := "+notanumber"
	require.Panics(t, func() {
		_, _, _ = IsExpired(raw, func() (*time.Time, error) {
			require.FailNow(t, "fetchWriteTimestampByVersion should not be called before parse failure")
			return nil, nil
		}, time.Now())
	})
}

func TestFromStorage_AbsoluteTime_NotExpired(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := strconv.FormatInt(tm.Unix(), 10)
	now := tm.Add(-1 * time.Second)

	value, expired, err := IsExpired(raw, nil, now)

	require.NoError(t, err)
	require.False(t, expired)
	require.NotNil(t, value)
	require.True(t, value.Equal(tm))
}

func TestFromStorage_AbsoluteTime_Expired(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := strconv.FormatInt(tm.Unix(), 10)
	now := tm.Add(1 * time.Second)

	value, expired, err := IsExpired(raw, nil, now)

	require.NoError(t, err)
	require.True(t, expired)
	require.NotNil(t, value)
	require.True(t, value.Equal(tm))
}

func TestFromStorage_AbsoluteTime_InvalidNumber_Panics(t *testing.T) {
	t.Parallel()

	raw := "notanumber"
	require.Panics(t, func() {
		_, _, _ = IsExpired(raw, nil, time.Now())
	})
}

func TestFromStorage_RoundTrip_WithToStorage(t *testing.T) {
	t.Parallel()

	ttl := uint64(30)
	marker := ExpireMarker{TTL: &ttl}
	raw := ToStorage(marker)
	require.NotNil(t, raw)

	serverTime := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	value, expired, err := IsExpired(raw, func() (*time.Time, error) {
		return &serverTime, nil
	}, serverTime.Add(10*time.Second))

	require.NoError(t, err)
	require.False(t, expired)
	require.True(t, value.Equal(serverTime.Add(30*time.Second)))
}

func TestFromStorageDirect_AbsoluteTime(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 6, 1, 12, 30, 15, 0, time.UTC)
	raw := strconv.FormatInt(tm.Unix(), 10)

	got, err := FromStorage(raw, func() (*time.Time, error) {
		require.FailNow(t, "write timestamp must not be fetched for absolute times")
		return nil, nil
	})

	require.NoError(t, err)
	require.NotNil(t, got)
	require.True(t, got.Equal(tm))
}

func TestFromStorageDirect_AbsoluteTime_NilFetcherIsAllowed(t *testing.T) {
	t.Parallel()

	tm := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

	got, err := FromStorage(strconv.FormatInt(tm.Unix(), 10), nil)

	require.NoError(t, err)
	require.True(t, got.Equal(tm))
}

func TestFromStorageDirect_TTL(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	got, err := FromStorage("+90", func() (*time.Time, error) {
		return &serverTime, nil
	})

	require.NoError(t, err)
	require.NotNil(t, got)
	require.True(t, got.Equal(serverTime.Add(90*time.Second)))
}

func TestFromStorageDirect_TTL_DoesNotMutateServerTimestamp(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	original := serverTime

	_, err := FromStorage("+10", func() (*time.Time, error) {
		return &serverTime, nil
	})

	require.NoError(t, err)
	require.True(t, serverTime.Equal(original))
}

func TestFromStorageDirect_TTL_DropsFraction(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2025, 1, 1, 0, 0, 0, 999_000_000, time.UTC)

	got, err := FromStorage("+90", func() (*time.Time, error) {
		return &serverTime, nil
	})

	require.NoError(t, err)
	require.True(t, got.Equal(time.Date(2025, 1, 1, 0, 1, 30, 0, time.UTC)))
}

func TestFromStorageDirect_TTL_Zero(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	got, err := FromStorage("+0", func() (*time.Time, error) {
		return &serverTime, nil
	})

	require.NoError(t, err)
	require.True(t, got.Equal(serverTime))
}

func TestFromStorageDirect_TTL_FetchError(t *testing.T) {
	t.Parallel()

	fetchErr := fmt.Errorf("boom")

	got, err := FromStorage("+5", func() (*time.Time, error) {
		return nil, fetchErr
	})

	require.ErrorIs(t, err, fetchErr)
	require.Nil(t, got)
}

func TestFromStorageDirect_TTL_Invalid_Panics(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"+", "+-1", "+1.5", "+abc"} {
		t.Run(raw, func(t *testing.T) {
			require.Panics(t, func() {
				_, _ = FromStorage(raw, func() (*time.Time, error) {
					now := time.Now()
					return &now, nil
				})
			})
		})
	}
}

func TestFromStorageDirect_AbsoluteTime_Invalid_Panics(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"", "abc", "1.5", "12 3"} {
		t.Run(raw, func(t *testing.T) {
			require.Panics(t, func() {
				_, _ = FromStorage(raw, nil)
			})
		})
	}
}

func TestResolveTime(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 6, 1, 12, 30, 15, 0, time.UTC)

	got := ResolveTime(strconv.FormatInt(tm.Unix(), 10))

	require.True(t, got.Equal(tm))
}

func TestResolveTime_Epoch(t *testing.T) {
	t.Parallel()

	got := ResolveTime("0")

	require.True(t, got.Equal(time.Unix(0, 0)))
}

func TestResolveTime_BeforeEpoch(t *testing.T) {
	t.Parallel()

	got := ResolveTime("-1")

	require.True(t, got.Equal(time.Unix(-1, 0)))
}

func TestResolveTime_RoundTripWithToStorage(t *testing.T) {
	t.Parallel()

	tm := time.Date(2041, 11, 5, 6, 7, 8, 999_999_999, time.UTC)

	got := ResolveTime(ToStorage(ExpireMarker{Time: &tm}))

	// the fraction is dropped
	require.True(t, got.Equal(time.Date(2041, 11, 5, 6, 7, 8, 0, time.UTC)))
}

func TestResolveTime_Invalid_Panics(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"", "abc", "1.5", "99999999999999999999"} {
		t.Run(raw, func(t *testing.T) {
			require.Panics(t, func() { ResolveTime(raw) })
		})
	}
}

func TestToStorage_NeitherSet_Panics(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { ToStorage(ExpireMarker{}) })
}

func TestToStorage_TTLWinsOverTime(t *testing.T) {
	t.Parallel()

	ttl := uint64(7)
	tm := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)

	require.Equal(t, "+7", ToStorage(ExpireMarker{TTL: &ttl, Time: &tm}))
}

func TestIsExpired_ExactlyAtExpiry_IsNotExpired(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	value, expired, err := IsExpired(strconv.FormatInt(tm.Unix(), 10), nil, tm)

	require.NoError(t, err)
	require.False(t, expired)
	require.True(t, value.Equal(tm))
}
