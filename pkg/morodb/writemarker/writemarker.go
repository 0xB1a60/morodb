// Package writemarker builds the markers that a write replaces inside a value.
// A marker must be inside a field, when it is the whole (top level) value it is stored as it is.
// The names of the fields that lead to it must not be repeated in their objects.
package writemarker

const (
	InternalMarkerField = "morodb_internal"

	TypeField     = "type"
	TimestampType = "write_timestamp"
	VersionType   = "write_version"
)

// Timestamp returns a marker that is replaced by the time of the write, as an RFC3339 string in UTC
func Timestamp() map[string]any {
	return build(TimestampType)
}

// Version returns a marker that is replaced by the version of the write, as a number
func Version() map[string]any {
	return build(VersionType)
}

func build(markerType string) map[string]any {
	return map[string]any{
		InternalMarkerField: true,
		TypeField:           markerType,
	}
}
