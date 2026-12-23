package snapshot

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// ID layout: [version: 8 bytes][serverTime: 29 bytes, http.TimeFormat][unique: remaining bytes]
const (
	versionEnd    = 8
	serverTimeEnd = versionEnd + len(http.TimeFormat)
)

var ErrInvalid = fmt.Errorf("invalid id")

func Encode(version uint64, serverTime time.Time) string {
	unique := uuid.NewString()

	id := make([]byte, 0, serverTimeEnd+len(unique))
	id = binary.BigEndian.AppendUint64(id, version)
	id = serverTime.UTC().AppendFormat(id, http.TimeFormat)
	id = append(id, unique...)

	return base64.RawURLEncoding.EncodeToString(id)
}

func Decode(encoded string) (uint64, time.Time, error) {
	id, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(id) < serverTimeEnd {
		return 0, time.Time{}, ErrInvalid
	}

	version := binary.BigEndian.Uint64(id[:versionEnd])

	serverTime, err := time.Parse(http.TimeFormat, string(id[versionEnd:serverTimeEnd]))
	if err != nil {
		return 0, time.Time{}, ErrInvalid
	}

	return version, serverTime, nil
}
