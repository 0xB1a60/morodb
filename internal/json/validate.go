package json

import (
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

func IsValid(val []byte) bool {
	return len(val) != 0 && val[0] == '{' && utf8.Valid(val) && gjson.ValidBytes(val)
}
