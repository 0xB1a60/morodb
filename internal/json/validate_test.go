package json

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    []byte
		expected bool
	}{
		{
			name:     "valid JSON object",
			input:    []byte(`{"key": "value"}`),
			expected: true,
		},
		{
			name:     "valid nested JSON object",
			input:    []byte(`{"key": {"nested": "value"}}`),
			expected: true,
		},
		{
			name:     "empty byte slice",
			input:    []byte{},
			expected: false,
		},
		{
			name:     "nil byte slice",
			input:    nil,
			expected: false,
		},
		{
			name:     "JSON array (not object)",
			input:    []byte(`["a", "b"]`),
			expected: false,
		},
		{
			name:     "plain string",
			input:    []byte(`"hello"`),
			expected: false,
		},
		{
			name:     "invalid JSON",
			input:    []byte(`{invalid}`),
			expected: false,
		},
		{
			name:     "incomplete JSON",
			input:    []byte(`{"key":`),
			expected: false,
		},
		{
			name:     "empty JSON object",
			input:    []byte(`{}`),
			expected: true,
		},
		{
			name:     "leading whitespace is rejected",
			input:    []byte(` {"key": "value"}`),
			expected: false,
		},
		{
			name:     "leading newline is rejected",
			input:    []byte("\n{}"),
			expected: false,
		},
		{
			name:     "trailing whitespace is accepted",
			input:    []byte("{} \n"),
			expected: true,
		},
		{
			name:     "trailing garbage",
			input:    []byte(`{}x`),
			expected: false,
		},
		{
			name:     "two objects",
			input:    []byte(`{}{}`),
			expected: false,
		},
		{
			name:     "only an opening brace",
			input:    []byte(`{`),
			expected: false,
		},
		{
			name:     "trailing comma",
			input:    []byte(`{"a":1,}`),
			expected: false,
		},
		{
			name:     "single quoted key",
			input:    []byte(`{'a':1}`),
			expected: false,
		},
		{
			name:     "invalid UTF-8 in a string value",
			input:    []byte("{\"a\":\"\xff\xfe\"}"),
			expected: false,
		},
		{
			name:     "invalid UTF-8 in a key",
			input:    []byte("{\"\xc3\x28\":1}"),
			expected: false,
		},
		{
			name:     "valid multi-byte UTF-8",
			input:    []byte(`{"ключ":"值 🎉"}`),
			expected: true,
		},
		{
			name:     "escaped unicode",
			input:    []byte(`{"a":"\u00e9"}`),
			expected: true,
		},
		{
			name:     "invalid escape",
			input:    []byte(`{"a":"\x"}`),
			expected: false,
		},
		{
			name:     "all value types",
			input:    []byte(`{"s":"x","n":-1.5e3,"b":true,"f":false,"z":null,"a":[1,{}],"o":{}}`),
			expected: true,
		},
		{
			name:     "duplicate keys are accepted",
			input:    []byte(`{"a":1,"a":2}`),
			expected: true,
		},
		{
			name:     "number with leading zero",
			input:    []byte(`{"a":01}`),
			expected: false,
		},
		{
			name:     "NaN is not JSON",
			input:    []byte(`{"a":NaN}`),
			expected: false,
		},
		{
			name:     "unquoted key",
			input:    []byte(`{a:1}`),
			expected: false,
		},
		{
			name:     "number only",
			input:    []byte(`123`),
			expected: false,
		},
		{
			name:     "null literal",
			input:    []byte(`null`),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsValid(tt.input)
			require.Equal(t, tt.expected, result)
		})
	}
}
