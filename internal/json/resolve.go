package json

import (
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
)

// ResolveWriteTimestamps returns a copy of val with the write timestamps at the paths replaced by t.
// The paths have to be the ones Analyze returned for val, in the same order.
//
// When a field name is repeated in an object, a path can lead to another field with the same name. If that one is
// not a write timestamp, nothing is replaced
func ResolveWriteTimestamps(val []byte, paths []string, t time.Time) []byte {
	asString := primitive.BytesToString(val)

	// a write timestamp is longer than the time that replaces it, so the result always fits
	result := make([]byte, 0, len(val))
	copied := 0
	for _, path := range paths {
		found, index := getByPath(asString, path)
		// index < copied is a repeated field name, which is already replaced
		if index < copied || !isWriteTimestamp(found) {
			continue
		}

		result = append(result, val[copied:index]...)
		result = append(result, '"')
		result = t.AppendFormat(result, time.RFC3339)
		result = append(result, '"')
		copied = index + len(found.Raw)
	}
	return append(result, val[copied:]...)
}

// getByPath returns the value at the path and its position in json
func getByPath(json, path string) (gjson.Result, int) {
	offset := 0
	// gjson reads a path starting with ".." as JSON lines, but here it is two empty field names
	for strings.HasPrefix(path, "..") {
		parent := gjson.Get(json, "")
		offset += parent.Index
		json = parent.Raw
		path = path[1:]
	}

	found := gjson.Get(json, path)
	return found, offset + found.Index
}
