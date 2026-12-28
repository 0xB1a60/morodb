package endpoints

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMatchesETag(t *testing.T) {
	t.Parallel()

	const etag = `"0123456789abcdef"`
	for name, tc := range map[string]struct {
		ifNoneMatch []string
		matches     bool
	}{
		"missing":         {},
		"empty":           {ifNoneMatch: []string{""}},
		"same":            {ifNoneMatch: []string{etag}, matches: true},
		"other":           {ifNoneMatch: []string{`"other"`}},
		"unquoted":        {ifNoneMatch: []string{"0123456789abcdef"}},
		"weak":            {ifNoneMatch: []string{"W/" + etag}, matches: true},
		"list":            {ifNoneMatch: []string{`"other", ` + etag}, matches: true},
		"list of others":  {ifNoneMatch: []string{`"other", W/"another"`}},
		"several headers": {ifNoneMatch: []string{`"other"`, etag}, matches: true},
		"any":             {ifNoneMatch: []string{"*"}, matches: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.matches, matchesETag(tc.ifNoneMatch, etag))
		})
	}
}
