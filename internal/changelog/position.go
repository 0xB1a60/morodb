package changelog

import (
	"strconv"
	"strings"

	"github.com/0xB1a60/morodb/internal/primitive"
)

// positionDigits is the width of an encoded position, zero-padded so positions sort as strings
const positionDigits = 20

func EncodePosition(value uint64) string {
	var buf [positionDigits]byte
	return string(appendPosition(buf[:0], value))
}

// LogPath returns the path of the log of the given version, built in one buffer as it runs on every sync
func LogPath(version uint64) string {
	var buf [len(Dir) + 1 + positionDigits + len(LogExtension)]byte
	b := append(buf[:0], Dir...)
	b = append(b, '/')
	b = appendPosition(b, version)
	return string(append(b, LogExtension...))
}

func appendPosition(dst []byte, value uint64) []byte {
	var digits [positionDigits]byte
	s := strconv.AppendUint(digits[:0], value, 10)
	for range positionDigits - len(s) {
		dst = append(dst, '0')
	}
	return append(dst, s...)
}

// positionFromKey returns the position of a log from its object key or its local path
func positionFromKey(key string) string {
	return strings.TrimSuffix(strings.TrimPrefix(key, Dir+"/"), LogExtension)
}

// versionFromKey returns the version of a log from its object key or its local path
func versionFromKey(key string) uint64 {
	return DecodePosition(positionFromKey(key))
}

func DecodePosition(value string) uint64 {
	return primitive.MustUint64(strings.TrimSuffix(value, LogExtension))
}
