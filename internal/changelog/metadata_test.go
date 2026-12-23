package changelog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckDuplicateObjectFields(t *testing.T) {
	t.Parallel()

	fields := []string{
		checksumObjectField,
		compactionTypeObjectField,
		contentSizeObjectField,
		versionField,
		lowVersionField,
		blockVersionField,
		currentSettingsCompressionField,
		currentSettingsBlockIndexField,
		nextSettingsCompressionField,
		nextSettingsBlockIndexField,
	}

	// regular
	idx := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		if _, ok := idx[field]; ok {
			require.Fail(t, "duplicate field found", field)
		}
		idx[field] = struct{}{}
	}

	before := 0
	after := 0

	// short
	idx = make(map[string]struct{}, len(fields))
	for _, longField := range fields {
		field := shorten(longField)
		if _, ok := idx[field]; ok {
			require.Fail(t, "duplicate field found", field)
		}
		idx[field] = struct{}{}

		before += len(longField)
		after += len(field)

		t.Logf("%s/%s, saved: %d", longField, field, len(longField)-len(field))
	}
	t.Logf("before / after / total saved : %d / %d / %d", before, after, before-after)

	require.Len(t, shortToLongObjectFields, len(longToShortObjectFields))

	for long, short := range longToShortObjectFields {
		require.Equal(t, long, shortToLongObjectFields[short])
	}

	for short, long := range shortToLongObjectFields {
		require.Equal(t, short, longToShortObjectFields[long])
	}
}
