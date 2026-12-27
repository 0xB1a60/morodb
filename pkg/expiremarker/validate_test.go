package expiremarker

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestValidate_NeitherSet(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "time or ttl is required")
}

func TestValidate_TTL_Zero(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{TTL: new(uint64(0))})
	require.Error(t, err)
	require.Contains(t, err.Error(), "ttl must be bigger than 0")
}

func TestValidate_TTL_Valid(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{TTL: new(uint64(1))})
	require.NoError(t, err)
}

func TestValidate_BothSet(t *testing.T) {
	t.Parallel()

	// both are valid on their own
	err := Validate(ExpireMarker{TTL: new(uint64(5)), Time: new(time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC))})
	require.Error(t, err)
	require.Contains(t, err.Error(), "either time or ttl must be specified")
}

func TestValidate_Time_Zero(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{Time: &time.Time{}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "time must not be 0")
}

func TestValidate_Time_NotUTC(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	err = Validate(ExpireMarker{Time: new(time.Date(2025, 1, 1, 12, 0, 0, 0, loc))})
	require.Error(t, err)
	require.Contains(t, err.Error(), "time must be in UTC")
}

func TestValidate_Time_Local(t *testing.T) {
	t.Parallel()

	tm := time.Date(2025, 1, 1, 12, 0, 0, 0, time.Local)
	err := Validate(ExpireMarker{Time: &tm})

	if _, offset := tm.Zone(); offset == 0 {
		require.NoError(t, err)
		return
	}

	require.Error(t, err)
	require.Contains(t, err.Error(), "time must be in UTC")
}

func TestValidate_Time_ValidUTC(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{Time: new(time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC))})
	require.NoError(t, err)
}

func TestValidate_TTL_TooLarge(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{TTL: new(uint64(math.MaxUint64))})
	require.Error(t, err)
	require.Contains(t, err.Error(), "ttl must not expire after")
}

func TestValidate_TTL_JustBelowMax(t *testing.T) {
	t.Parallel()

	// a minute of slack so the boundary does not move under the test
	maxTTL := uint64(maxTime.Unix()-time.Now().Unix()) - 60
	require.NoError(t, Validate(ExpireMarker{TTL: &maxTTL}))
}

func TestValidate_TTL_JustAboveMax(t *testing.T) {
	t.Parallel()

	maxTTL := uint64(maxTime.Unix()-time.Now().Unix()) + 60
	err := Validate(ExpireMarker{TTL: &maxTTL})
	require.Error(t, err)
	require.Contains(t, err.Error(), "ttl must not expire after")
}

func TestValidate_Time_AfterMax(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{Time: new(maxTime.Add(time.Second))})
	require.Error(t, err)
	require.Contains(t, err.Error(), "time must not be after")
}

func TestValidate_Time_ExactlyMax(t *testing.T) {
	t.Parallel()

	require.NoError(t, Validate(ExpireMarker{Time: &maxTime}))
}

func TestValidate_Time_ZeroOffsetNonUTCLocation(t *testing.T) {
	t.Parallel()

	// a zero-offset zone is equivalent to UTC and is accepted
	require.NoError(t, Validate(ExpireMarker{Time: new(time.Date(2025, 1, 1, 12, 0, 0, 0, time.FixedZone("GMT", 0)))}))
}

func TestValidate_Time_PositiveOffset(t *testing.T) {
	t.Parallel()

	err := Validate(ExpireMarker{Time: new(time.Date(2025, 1, 1, 12, 0, 0, 0, time.FixedZone("EET", 2*60*60)))})
	require.Error(t, err)
	require.Contains(t, err.Error(), "time must be in UTC")
}
