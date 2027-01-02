package json

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

// Analysis has the paths of the markers in a value, in the order of the value
type Analysis struct {
	WriteTimestampPaths [][]jqf.PathSegment
	WriteVersionPaths   [][]jqf.PathSegment
}

// Analyze finds the markers in a valid JSON value. It fails when a field name on the path to a marker is repeated in
// its object, as the path is then not only of the marker.
// A marker that is the whole value is not returned: it would become a string or a number, which is not a valid value
func Analyze(val []byte) (Analysis, error) {
	// check whether the value contains writemarker.InternalMarkerField
	// when it does not, do not analyze the JSON value
	asString := primitive.BytesToString(val)
	if !strings.Contains(asString, writemarker.InternalMarkerField) {
		return Analysis{}, nil
	}

	var analysis Analysis
	if _, err := analysis.collect(gjson.Parse(asString), nil); err != nil {
		return Analysis{}, err
	}
	return analysis, nil
}

// collect adds the markers in val, which is at the path, and reports whether there are any
func (a *Analysis) collect(val gjson.Result, path []jqf.PathSegment) (bool, error) {
	isObject := val.IsObject()
	if !isObject && !val.IsArray() {
		return false, nil
	}

	if isObject && len(path) != 0 {
		switch markerType(val) {
		case writemarker.TimestampType:
			a.WriteTimestampPaths = append(a.WriteTimestampPaths, slices.Clone(path))
			return true, nil
		case writemarker.VersionType:
			a.WriteVersionPaths = append(a.WriteVersionPaths, slices.Clone(path))
			return true, nil
		}
	}

	found := false
	// the fields with markers, and how many times their names are in the object
	var names map[string]int
	var err error
	val.ForEach(func(k, v gjson.Result) bool {
		if v.Type != gjson.JSON {
			return true
		}

		segment := jqf.PathSegment{Key: k.String()}
		if !isObject {
			segment = jqf.PathSegment{Index: new(int(k.Int()))}
		}

		var hasMarkers bool
		hasMarkers, err = a.collect(v, append(path, segment))
		if hasMarkers {
			found = true
			if isObject {
				if names == nil {
					names = make(map[string]int)
				}
				names[segment.Key] = 0
			}
		}
		return err == nil
	})
	if err != nil {
		return false, err
	}

	if len(names) == 0 {
		return found, nil
	}

	val.ForEach(func(k, _ gjson.Result) bool {
		name := k.String()
		count, ok := names[name]
		if !ok {
			return true
		}
		names[name] = count + 1
		if count != 0 {
			err = fmt.Errorf("the field name %q is repeated, a marker under it cannot be replaced", name)
		}
		return err == nil
	})
	return found, err
}

// markerType returns the type when obj is exactly {"morodb_internal":true,"type":"<type>"}, otherwise an empty string:
// an object with any other field is plain data
func markerType(obj gjson.Result) string {
	fields := 0
	hasMarker := false
	result := ""
	obj.ForEach(func(k, v gjson.Result) bool {
		fields++
		switch k.String() {
		case writemarker.InternalMarkerField:
			hasMarker = v.Raw == "true"
		case writemarker.TypeField:
			if v.Type == gjson.String {
				result = v.Str
			}
		}
		return fields <= 2
	})
	if fields != 2 || !hasMarker {
		return ""
	}
	return result
}
