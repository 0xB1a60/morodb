package json

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

// Analysis has the paths of the markers in a value, in the order of the value
type Analysis struct {
	WriteTimestampPaths [][]jqf.PathSegment
	WriteVersionPaths   [][]jqf.PathSegment
	Vectors             []Vector
}

// Vector is what a vector marker has
type Vector struct {
	// Path has the field names
	Path []string
	// Value is the text of the array, which replaces the marker
	Value string
	// Encoded are the numbers as vector.Encode returns them
	Encoded []byte
}

// Analyze finds the markers in a valid document. It fails when:
//   - a field name on the path to a marker is repeated in its object, as the path is then not only of the marker
//   - a marker has an unknown type
//   - a vector marker is invalid, is the whole document or is inside an array
//
// A write timestamp or version that is the whole document is not returned: it would become a string or a number, which
// is not a valid document
func Analyze(val []byte) (Analysis, error) {
	return analyze(val, nil)
}

// AnalyzePart is Analyze for a valid JSON value of any type that is set at the path, which has at least one segment.
// The markers are returned with their paths in the document
func AnalyzePart(val []byte, path []jqf.PathSegment) (Analysis, error) {
	return analyze(val, path)
}

func analyze(val []byte, path []jqf.PathSegment) (Analysis, error) {
	// check whether the value contains writemarker.InternalMarkerField
	// when it does not, do not analyze the JSON value
	asString := primitive.BytesToString(val)
	if !strings.Contains(asString, writemarker.InternalMarkerField) {
		return Analysis{}, nil
	}

	var analysis Analysis
	if _, err := analysis.collect(gjson.Parse(asString), path); err != nil {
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

	if isObject {
		isMarker, err := a.collectMarker(val, path)
		if isMarker || err != nil {
			return isMarker, err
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

// collectMarker adds obj when it is a marker
func (a *Analysis) collectMarker(obj gjson.Result, path []jqf.PathSegment) (bool, error) {
	m := readMarker(obj)
	if !m.isInternal || !m.hasType {
		return false, nil
	}

	switch m.markerType {
	case writemarker.VectorType:
		found, err := readVector(m, path)
		if err != nil {
			return false, fmt.Errorf("invalid vector%s: %w", at(path), err)
		}
		a.Vectors = append(a.Vectors, found)
		return true, nil
	case writemarker.TimestampType, writemarker.VersionType:
		// with any other field it is plain data
		if m.fields != 2 || len(path) == 0 {
			return false, nil
		}
		if m.markerType == writemarker.TimestampType {
			a.WriteTimestampPaths = append(a.WriteTimestampPaths, slices.Clone(path))
		} else {
			a.WriteVersionPaths = append(a.WriteVersionPaths, slices.Clone(path))
		}
		return true, nil
	default:
		return false, fmt.Errorf("an object with %q%s has the unknown type %q",
			writemarker.InternalMarkerField, at(path), m.markerType)
	}
}

// marker is what an object has of a marker
type marker struct {
	isInternal bool
	hasType    bool
	markerType string
	value      gjson.Result

	// fields is how many there are in total
	fields int
	// isRepeated is true when a field of a marker is in the object more than once
	isRepeated bool
}

func readMarker(obj gjson.Result) marker {
	var m marker
	hasInternal := false
	obj.ForEach(func(k, v gjson.Result) bool {
		m.fields++
		switch k.String() {
		case writemarker.InternalMarkerField:
			m.isRepeated = m.isRepeated || hasInternal
			hasInternal = true
			m.isInternal = m.isInternal || v.Raw == "true"
		case writemarker.TypeField:
			m.isRepeated = m.isRepeated || m.hasType
			m.hasType = true
			// a vector stays one when its type is repeated, as it must be rejected
			if m.markerType != writemarker.VectorType {
				m.markerType = v.String()
			}
		case writemarker.ValueField:
			m.isRepeated = m.isRepeated || m.value.Exists()
			m.value = v
		}
		return true
	})
	return m
}

func isVectorMarker(obj gjson.Result) bool {
	m := readMarker(obj)
	return m.isInternal && m.markerType == writemarker.VectorType
}

func readVector(m marker, path []jqf.PathSegment) (Vector, error) {
	if len(path) == 0 {
		return Vector{}, fmt.Errorf("it cannot be the whole document")
	}

	names := make([]string, 0, len(path))
	for _, segment := range path {
		if segment.Index != nil {
			return Vector{}, fmt.Errorf("it cannot be inside an array")
		}
		names = append(names, segment.Key)
	}

	if m.isRepeated {
		return Vector{}, fmt.Errorf("a field is repeated")
	}
	if !m.value.Exists() {
		return Vector{}, fmt.Errorf("the field %q is missing", writemarker.ValueField)
	}
	if m.fields != 3 {
		return Vector{}, fmt.Errorf("it can only have the fields %q, %q and %q",
			writemarker.InternalMarkerField, writemarker.TypeField, writemarker.ValueField)
	}
	if !m.value.IsArray() {
		return Vector{}, fmt.Errorf("the field %q must be an array of numbers", writemarker.ValueField)
	}

	var numbers []float32
	var err error
	m.value.ForEach(func(_, v gjson.Result) bool {
		if v.Type != gjson.Number {
			err = fmt.Errorf("element %d is not a number", len(numbers))
			return false
		}
		if len(numbers) == vector.MaxDimensions {
			err = fmt.Errorf("it can have at most %d numbers", vector.MaxDimensions)
			return false
		}

		var number float32
		number, err = vector.Parse(v.Raw)
		numbers = append(numbers, number)
		return err == nil
	})
	if err != nil {
		return Vector{}, err
	}
	if len(numbers) == 0 {
		return Vector{}, fmt.Errorf("it must have at least one number")
	}
	return Vector{Path: names, Value: m.value.Raw, Encoded: vector.Encode(numbers)}, nil
}

func at(path []jqf.PathSegment) string {
	if len(path) == 0 {
		return ""
	}
	return " at " + jqf.FormatPath(path)
}
