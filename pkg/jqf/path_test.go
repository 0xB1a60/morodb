package jqf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParsePath(t *testing.T) {
	t.Parallel()

	key := func(name string) PathSegment { return PathSegment{Key: name} }
	index := func(n int) PathSegment { return PathSegment{Index: &n} }

	for path, expected := range map[string][]PathSegment{
		`name`:            {key("name")},
		`address.city`:    {key("address"), key("city")},
		`orders[0].price`: {key("orders"), index(0), key("price")},
		`matrix[1][0]`:    {key("matrix"), index(1), index(0)},
		`orders."42"`:     {key("orders"), key("42")},
		`"zip.code"`:      {key("zip.code")},
		`"present"`:       {key("present")},
		`present`:         {key("present")},
		`not.hours[0]`:    {key("not"), key("hours"), index(0)},
		`"a\"b"`:          {key(`a"b`)},
		`""`:              {key("")},
		`"".""`:           {key(""), key("")},
		`име`:             {key("име")},
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			segments, err := ParsePath(path)
			require.NoError(t, err)
			require.Equal(t, expected, segments)
		})
	}
}

func TestParsePath_Invalid(t *testing.T) {
	t.Parallel()

	for path, expected := range map[string]string{
		``:                           "expected a field name",
		`  `:                         "expected a field name",
		`[0]`:                        "expected a field name",
		`tags[-1]`:                   "non-negative integer",
		`tags[1.5]`:                  "non-negative integer",
		`tags[99999999999999999999]`: "non-negative integer",
		`tags[x]`:                    "expected integer index",
		`tags[0`:                     "expected",
		`orders[].status`:            "single place",
		`orders[]`:                   "single place",
		`first-name`:                 "digit",
		`42`:                         "expected a field name",
		`AND`:                        "needs quotes",
		`a.OR`:                       "needs quotes",
		`/address/city`:              "",
		`a.`:                         "expected a field name",
		`a..b`:                       "expected a field name",
		`a b`:                        "should have ended here",
		`a = 1`:                      "should have ended here",
		`"a`:                         "missing its closing",
		"\"\xff\"":                   "valid UTF-8",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			_, err := ParsePath(path)
			require.ErrorContains(t, err, expected)
		})
	}
}
