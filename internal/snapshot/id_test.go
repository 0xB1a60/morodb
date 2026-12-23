package snapshot

import (
	"encoding/base64"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEncode_RoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		version    uint64
		serverTime time.Time
		want       time.Time
	}{
		{
			name:       "utc",
			version:    42,
			serverTime: time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC),
			want:       time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC),
		},
		{
			name:       "other timezone is converted to utc",
			version:    42,
			serverTime: time.Date(2026, 12, 17, 1, 30, 15, 0, time.FixedZone("EET", 2*60*60)),
			want:       time.Date(2026, 12, 16, 23, 30, 15, 0, time.UTC),
		},
		{
			name:       "sub-second precision is dropped",
			version:    42,
			serverTime: time.Date(2026, 12, 17, 10, 30, 15, 999_999_999, time.UTC),
			want:       time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC),
		},
		{
			name:       "zero values",
			version:    0,
			serverTime: time.Time{},
			want:       time.Time{},
		},
		{
			name:       "max version",
			version:    math.MaxUint64,
			serverTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			want:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			version, serverTime, err := Decode(Encode(tt.version, tt.serverTime))
			require.NoError(t, err)
			require.Equal(t, tt.version, version)
			require.Equal(t, tt.want, serverTime)
		})
	}
}

func TestEncode_SerializesServerTimeAsHTTPTimeFormat(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC)

	id, err := base64.RawURLEncoding.DecodeString(Encode(1, serverTime))
	require.NoError(t, err)
	require.Equal(t, "Thu, 17 Dec 2026 10:30:15 GMT", string(id[versionEnd:serverTimeEnd]))
}

func TestEncode_IsUnique(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC)

	first := Encode(1, serverTime)
	second := Encode(1, serverTime)
	require.NotEqual(t, first, second)
}

func TestDecode_Invalid(t *testing.T) {
	t.Parallel()

	versionBytes := strings.Repeat("\x00", versionEnd)

	tests := []struct {
		name    string
		encoded string
	}{
		{
			name:    "empty",
			encoded: "",
		},
		{
			name:    "not base64",
			encoded: "!!!",
		},
		{
			name:    "too short",
			encoded: base64.RawURLEncoding.EncodeToString(make([]byte, serverTimeEnd-1)),
		},
		{
			name:    "malformed server time",
			encoded: base64.RawURLEncoding.EncodeToString([]byte(versionBytes + strings.Repeat("x", len(http.TimeFormat)))),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			version, serverTime, err := Decode(tt.encoded)
			require.ErrorIs(t, err, ErrInvalid)
			require.Zero(t, version)
			require.Zero(t, serverTime)
		})
	}
}
