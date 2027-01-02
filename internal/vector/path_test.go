package vector

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFormatPath(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		`embeddings1`:       {"embeddings1"},
		`product.embedding`: {"product", "embedding"},
		// not the same as the one before it
		`"product.embedding"`: {"product.embedding"},
		`a."b c"."1d"._e`:     {"a", "b c", "1d", "_e"},
		`""`:                  {""},
		`"".""`:               {"", ""},
		`"a\"b"`:              {`a"b`},
		`"a\\"`:               {`a\`},
		`"a\\\".\"b"`:         {`a\"."b`},
		`"имя".x`:             {"имя", "x"},
		// also a keyword of JQF is written without quotes
		`contains.AND`: {"contains", "AND"},
	}
	for want, names := range tests {
		t.Run(want, func(t *testing.T) {
			require.Equal(t, want, FormatPath(names))
			require.Equal(t, names, ParsePath(want))
		})
	}
}
