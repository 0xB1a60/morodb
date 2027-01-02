// Package writemarker builds the markers that a write replaces inside a value.
// A marker must be inside a field, and the names of the fields that lead to it must not be repeated in their objects.
// When a write timestamp or version is the whole (top level) value it is stored as it is, a vector is rejected.
package writemarker

const (
	InternalMarkerField = "morodb_internal"

	TypeField     = "type"
	TimestampType = "write_timestamp"
	VersionType   = "write_version"
	VectorType    = "vector"

	// ValueField is only in a vector
	ValueField = "value"
)

// Timestamp returns a marker that is replaced by the time of the write, as an RFC3339 string in UTC
func Timestamp() map[string]any {
	return build(TimestampType)
}

// Version returns a marker that is replaced by the version of the write, as a number
func Version() map[string]any {
	return build(VersionType)
}

// Vector returns a marker that is replaced by the numbers, and makes them searchable with the cosine and euclidean
// conditions of jqf. There must be between 1 and 4096, and a vector cannot be inside an array. A document that is read
// has only the numbers, so writing it back needs the marker again. A patch keeps the vectors it does not touch
func Vector(numbers []float32) map[string]any {
	marker := build(VectorType)
	marker[ValueField] = numbers
	return marker
}

func build(markerType string) map[string]any {
	return map[string]any{
		InternalMarkerField: true,
		TypeField:           markerType,
	}
}
