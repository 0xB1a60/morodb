package types

import (
	"encoding/base64"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestSnapshotRead_TextRoundTrip(t *testing.T) {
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
			s := NewSnapshotRead(tt.version, tt.serverTime)

			text, err := EncodeSnapshotRead(s)
			require.NoError(t, err)

			decoded, err := DecodeSnapshotRead(text)
			require.NoError(t, err)

			// the text of the decoded one is the same, also when the precision was dropped
			decodedText, err := EncodeSnapshotRead(*decoded)
			require.NoError(t, err)
			require.Equal(t, text, decodedText)

			require.NoError(t, decoded.Validate())
			require.Equal(t, tt.version, decoded.Version())
			require.Equal(t, tt.want, decoded.ServerTime())
			require.Equal(t, s.Id(), decoded.Id())
		})
	}
}

// Clients can hold text from before the type was introduced, when it was called the id of the snapshot
func TestSnapshotRead_TextFormatIsStable(t *testing.T) {
	t.Parallel()

	const id = "6b0f3c1e-92d4-4f0a-8a57-1d2c9be07741"
	text := base64.RawURLEncoding.EncodeToString([]byte("\x00\x00\x00\x00\x00\x00\x00\x2a" + "Thu, 17 Dec 2026 10:30:15 GMT" + id))

	s, err := DecodeSnapshotRead(text)
	require.NoError(t, err)

	require.Equal(t, uuid.MustParse(id), s.Id())
	require.EqualValues(t, 42, s.Version())
	require.Equal(t, time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC), s.ServerTime())

	encoded, err := EncodeSnapshotRead(*s)
	require.NoError(t, err)
	require.Equal(t, text, encoded)
}

func TestNewSnapshotRead_IsUnique(t *testing.T) {
	t.Parallel()

	serverTime := time.Date(2026, 12, 17, 10, 30, 15, 0, time.UTC)
	first := NewSnapshotRead(1, serverTime)
	second := NewSnapshotRead(1, serverTime)
	require.NotEqual(t, first, second)
}

func TestSnapshotRead_Zero(t *testing.T) {
	t.Parallel()

	_, err := EncodeSnapshotRead(SnapshotRead{})
	require.ErrorIs(t, err, ErrInvalidSnapshot)

	require.ErrorIs(t, SnapshotRead{}.Validate(), ErrInvalidSnapshot)
}

func TestDecodeSnapshotRead_Invalid(t *testing.T) {
	t.Parallel()

	const (
		version    = "\x00\x00\x00\x00\x00\x00\x00\x01"
		serverTime = "Thu, 17 Dec 2026 10:30:15 GMT"
		id         = "6b0f3c1e-92d4-4f0a-8a57-1d2c9be07741"
	)
	encode := func(raw string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(raw))
	}

	tests := []struct {
		name string
		text string
	}{
		{name: "empty", text: ""},
		{name: "not base64", text: "!!!"},
		{name: "too short", text: encode(version + serverTime + id[1:])},
		{name: "too long", text: encode(version + serverTime + id + "0")},
		{name: "no id", text: encode(version + serverTime)},
		{name: "malformed id", text: encode(version + serverTime + strings.Repeat("x", len(id)))},
		{name: "nil id", text: encode(version + serverTime + uuid.Nil.String())},
		{name: "malformed server time", text: encode(version + strings.Repeat("x", len(http.TimeFormat)) + id)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := DecodeSnapshotRead(tt.text)
			require.ErrorIs(t, err, ErrInvalidSnapshot)
			require.Nil(t, s)
		})
	}
}
