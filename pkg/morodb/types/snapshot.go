package types

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// decoded text layout of a snapshot: [version: 8 bytes][serverTime: 29 bytes, http.TimeFormat][id: 36 bytes, uuid]
const (
	snapshotVersionEnd    = 8
	snapshotServerTimeEnd = snapshotVersionEnd + len(http.TimeFormat)
	snapshotIdEnd         = snapshotServerTimeEnd + 36
)

var ErrInvalidSnapshot = fmt.Errorf("invalid snapshot")

type SnapshotRead struct {
	id         uuid.UUID
	version    uint64
	serverTime time.Time
}

func NewSnapshotRead(version uint64, serverTime time.Time) SnapshotRead {
	return SnapshotRead{
		id:         uuid.New(),
		version:    version,
		serverTime: serverTime,
	}
}

// Validate returns ErrInvalidSnapshot for the zero snapshot, it does not check that the snapshot can still be used
func (s SnapshotRead) Validate() error {
	if s.id == uuid.Nil {
		return ErrInvalidSnapshot
	}
	return nil
}

// Id identifies the snapshot and its copies
func (s SnapshotRead) Id() uuid.UUID {
	return s.id
}

// Version is the last one the snapshot sees
func (s SnapshotRead) Version() uint64 {
	return s.version
}

// ServerTime is the one keys expire against, in UTC
func (s SnapshotRead) ServerTime() time.Time {
	return s.serverTime
}

func EncodeSnapshotRead(s SnapshotRead) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}

	raw := make([]byte, 0, snapshotIdEnd)
	raw = binary.BigEndian.AppendUint64(raw, s.version)
	raw = s.serverTime.AppendFormat(raw, http.TimeFormat)
	raw = append(raw, s.id.String()...)

	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func DecodeSnapshotRead(text string) (*SnapshotRead, error) {
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(raw) != snapshotIdEnd {
		return nil, ErrInvalidSnapshot
	}

	serverTime, err := time.Parse(http.TimeFormat, string(raw[snapshotVersionEnd:snapshotServerTimeEnd]))
	if err != nil {
		return nil, ErrInvalidSnapshot
	}

	id, err := uuid.ParseBytes(raw[snapshotServerTimeEnd:])
	if err != nil || id == uuid.Nil {
		return nil, ErrInvalidSnapshot
	}

	return &SnapshotRead{
		id:         id,
		version:    binary.BigEndian.Uint64(raw[:snapshotVersionEnd]),
		serverTime: serverTime,
	}, nil
}
