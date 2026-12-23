package writetimestamp

const (
	InternalMarkerField = "morodb_internal"

	TypeField     = "type"
	TimestampType = "write_timestamp"
)

// Build returns a timestamp placeholder, resolved later to the object write time in UTC.
// It must be inside a field, when it is the whole (top level) value it is not resolved.
func Build() map[string]any {
	return map[string]any{
		InternalMarkerField: true,
		TypeField:           TimestampType,
	}
}
