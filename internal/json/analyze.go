package json

import (
	"fmt"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

type Analysis struct {
	WriteTimestampPaths []string
}

func Analyze(val []byte) Analysis {
	// check whether the value contains writetimestamp.InternalMarkerField
	// when it does not, do not analyze the JSON value
	asString := primitive.BytesToString(val)
	if !strings.Contains(asString, writetimestamp.InternalMarkerField) {
		return Analysis{}
	}

	root := gjson.Parse(asString)
	return Analysis{
		WriteTimestampPaths: findWriteTimestampPaths(root, "", true),
	}
}

func findWriteTimestampPaths(json gjson.Result, path string, isRoot bool) []string {
	if json.Type != gjson.JSON {
		return nil
	}

	var matches []string

	if json.IsObject() {
		if isWriteTimestamp(json) {
			// a top level write timestamp is not resolved and the value is stored as it is,
			// as it would become a string, which is not a valid value
			if isRoot {
				return nil
			}
			return []string{path}
		}

		json.ForEach(func(k, v gjson.Result) bool {
			kEscaped := escapeKey(k.String())
			// isRoot, not path == "", as an empty field name also gives an empty path
			nextPath := kEscaped
			if !isRoot {
				nextPath = path + "." + kEscaped
			}
			matches = append(matches, findWriteTimestampPaths(v, nextPath, false)...)
			return true
		})
		return matches
	}

	if json.IsArray() {
		json.ForEach(func(k, v gjson.Result) bool {
			nextPath := fmt.Sprintf("%d", k.Int())
			if !isRoot {
				nextPath = path + "." + nextPath
			}
			matches = append(matches, findWriteTimestampPaths(v, nextPath, false)...)
			return true
		})
		return matches
	}
	return nil
}

// isWriteTimestamp reports whether obj is exactly {"morodb_internal":true,"type":"write_timestamp"}:
// an object with any other field is plain data
func isWriteTimestamp(obj gjson.Result) bool {
	fields := 0
	hasMarker := false
	hasType := false
	obj.ForEach(func(k, v gjson.Result) bool {
		fields++
		switch k.String() {
		case writetimestamp.InternalMarkerField:
			hasMarker = v.Raw == "true"
		case writetimestamp.TypeField:
			hasType = v.Type == gjson.String && v.Str == writetimestamp.TimestampType
		}
		return fields <= 2
	})
	return fields == 2 && hasMarker && hasType
}

// pathEscaper escapes all characters with a special meaning in the sjson/gjson paths
var pathEscaper = strings.NewReplacer(
	`\`, `\\`,
	`.`, `\.`,
	`*`, `\*`,
	`?`, `\?`,
	`|`, `\|`,
	`#`, `\#`,
	`@`, `\@`,
	`!`, `\!`,
	`:`, `\:`,
	`{`, `\{`,
	`[`, `\[`,
)

func escapeKey(val string) string {
	return pathEscaper.Replace(val)
}
