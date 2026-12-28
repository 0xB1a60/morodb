package json

import (
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// IsValid reports whether val can be stored: only an object can
func IsValid(val []byte) bool {
	return len(val) != 0 && val[0] == '{' && utf8.Valid(val) && gjson.ValidBytes(val)
}

// IsValidAny reports whether val is a JSON value of any type
func IsValidAny(val []byte) bool {
	return len(val) != 0 && utf8.Valid(val) && gjson.ValidBytes(val)
}
