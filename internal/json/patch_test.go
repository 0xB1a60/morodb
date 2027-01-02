package json

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

type patchStep struct {
	op, path, value string
}

func toPatchOps(t testing.TB, steps []patchStep) []PatchOp {
	t.Helper()

	ops := make([]PatchOp, 0, len(steps))
	for _, step := range steps {
		path, err := jqf.ParsePath(step.path)
		require.NoError(t, err)

		op := PatchOp{Path: path, Value: []byte(step.value)}
		switch step.op {
		case "set":
			op.Type = PatchSet
		case "remove":
			op.Type = PatchRemove
		case "increment":
			op.Type = PatchIncrement
		default:
			t.Fatalf("unknown operation: %s", step.op)
		}
		ops = append(ops, op)
	}
	return ops
}

func TestApplyPatch(t *testing.T) {
	t.Parallel()

	// the result is empty when the patch must fail
	for _, tc := range []struct {
		name  string
		doc   string
		steps []patchStep
		want  string
	}{
		// rules for paths
		{`set a.b on {"a":5}`, `{"a":5}`, []patchStep{{`set`, `a.b`, `1`}}, `{"a":{"b":1}}`},
		{`set a.b on {"a":null}`, `{"a":null}`, []patchStep{{`set`, `a.b`, `1`}}, `{"a":{"b":1}}`},
		{`set a[4] on {"a":[1]}`, `{"a":[1]}`, []patchStep{{`set`, `a[4]`, `1`}}, ``},
		{`set a."0" on {"a":[1,2]}`, `{"a":[1,2]}`, []patchStep{{`set`, `a."0"`, `1`}}, `{"a":{"0":1}}`},
		{`set a[0] on {"a":{"x":1}}`, `{"a":{"x":1}}`, []patchStep{{`set`, `a[0]`, `1`}}, `{"a":[1]}`},
		{`set a[1] on {"a":5}`, `{"a":5}`, []patchStep{{`set`, `a[1]`, `1`}}, ``},
		{`increment a.b on {"a":5}`, `{"a":5}`, []patchStep{{`increment`, `a.b`, `1`}}, ``},
		{`remove a.b on {"a":null}`, `{"a":null}`, []patchStep{{`remove`, `a.b`, ``}}, `{"a":null}`},
		{`increment a.b on {"a":null}`, `{"a":null}`, []patchStep{{`increment`, `a.b`, `1`}}, ``},
		{`remove a.b on {"a":5}`, `{"a":5}`, []patchStep{{`remove`, `a.b`, ``}}, `{"a":5}`},
		{`remove a on {"a":1,"a":2}`, `{"a":1,"a":2}`, []patchStep{{`remove`, `a`, ``}}, ``},
		{`set a[0] on {}`, `{}`, []patchStep{{`set`, `a[0]`, `1`}}, `{"a":[1]}`},
		{`set a."0" on {}`, `{}`, []patchStep{{`set`, `a."0"`, `1`}}, `{"a":{"0":1}}`},

		// set
		{`Change a field`, `{"age":30}`, []patchStep{{`set`, `age`, `31`}}, `{"age":31}`},
		{`Change its type`, `{"age":30}`, []patchStep{{`set`, `age`, `"unknown"`}}, `{"age":"unknown"}`},
		{`The number keeps its text`, `{}`, []patchStep{{`set`, `price`, `9.90`}}, `{"price":9.90}`},
		{`Overwrite null`, `{"tags":null}`, []patchStep{{`set`, `tags`, `[]`}}, `{"tags":[]}`},
		{`Overwrite an object, nothing is merged`, `{"address":{"city":"Sofia","zip":"1000"}}`, []patchStep{{`set`, `address`, `{"city":"Varna"}`}}, `{"address":{"city":"Varna"}}`},
		{`A field of a nested object`, `{"address":{"city":"Sofia"}}`, []patchStep{{`set`, `address.zip`, `"1000"`}}, `{"address":{"city":"Sofia","zip":"1000"}}`},
		{`Missing parents`, `{}`, []patchStep{{`set`, `a.b.c`, `1`}}, `{"a":{"b":{"c":1}}}`},
		{`A parent that is null`, `{"address":null}`, []patchStep{{`set`, `address.city`, `"Sofia"`}}, `{"address":{"city":"Sofia"}}`},
		{`A parent that is a string`, `{"address":"Sofia"}`, []patchStep{{`set`, `address.zip`, `"1000"`}}, `{"address":{"zip":"1000"}}`},
		{`A parent that is an array`, `{"tags":["a"]}`, []patchStep{{`set`, `tags.first`, `"b"`}}, `{"tags":{"first":"b"}}`},
		{`The whole array`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags`, `["c"]`}}, `{"tags":["c"]}`},
		{`Empty it`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags`, `[]`}}, `{"tags":[]}`},
		{`A missing array`, `{}`, []patchStep{{`set`, `tags`, `["a","b"]`}}, `{"tags":["a","b"]}`},
		{`An array that is null`, `{"tags":null}`, []patchStep{{`set`, `tags`, `["a"]`}}, `{"tags":["a"]}`},
		{`The first element`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags[0]`, `"x"`}}, `{"tags":["x","b"]}`},
		{`The last element`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags[1]`, `"x"`}}, `{"tags":["a","x"]}`},
		{`An element to null, it is not removed`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags[1]`, `null`}}, `{"tags":["a",null]}`},
		{`An element to an array`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags[1]`, `["x","y"]`}}, `{"tags":["a",["x","y"]]}`},
		{`At the length, adds to the end`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags[2]`, `"x"`}}, `{"tags":["a","b","x"]}`},
		{`Beyond the end`, `{"tags":["a","b"]}`, []patchStep{{`set`, `tags[3]`, `"x"`}}, ``},
		{`The first element of an empty array`, `{"tags":[]}`, []patchStep{{`set`, `tags[0]`, `"x"`}}, `{"tags":["x"]}`},
		{`The first element of a missing array`, `{}`, []patchStep{{`set`, `tags[0]`, `"x"`}}, `{"tags":["x"]}`},
		{`Another element of a missing array`, `{}`, []patchStep{{`set`, `tags[1]`, `"x"`}}, ``},
		{`An element of null`, `{"tags":null}`, []patchStep{{`set`, `tags[0]`, `"x"`}}, `{"tags":["x"]}`},
		{`Another element of null`, `{"tags":null}`, []patchStep{{`set`, `tags[1]`, `"x"`}}, ``},
		{`An element of a string`, `{"tags":"abc"}`, []patchStep{{`set`, `tags[0]`, `"x"`}}, `{"tags":["x"]}`},
		{`An element of an object`, `{"tags":{"a":1}}`, []patchStep{{`set`, `tags[0]`, `"x"`}}, `{"tags":["x"]}`},
		{`A field of an element`, `{"orders":[{"status":"new"}]}`, []patchStep{{`set`, `orders[0].status`, `"paid"`}}, `{"orders":[{"status":"paid"}]}`},
		{`A new field of an element`, `{"orders":[{"id":1}]}`, []patchStep{{`set`, `orders[0].paid`, `true`}}, `{"orders":[{"id":1,"paid":true}]}`},
		{`A field of a missing element`, `{"orders":[]}`, []patchStep{{`set`, `orders[0].paid`, `true`}}, ``},
		{`A field of an element, when the parent is not an array`, `{"orders":5}`, []patchStep{{`set`, `orders[0].paid`, `true`}}, ``},
		{`A field of an element that is not an object`, `{"orders":["x"]}`, []patchStep{{`set`, `orders[0].paid`, `true`}}, `{"orders":[{"paid":true}]}`},
		{`An array inside an element`, `{"orders":[{"items":["x"]}]}`, []patchStep{{`set`, `orders[0].items[1]`, `"y"`}}, `{"orders":[{"items":["x","y"]}]}`},
		{`An element of a nested array`, `{"matrix":[[1,2],[3]]}`, []patchStep{{`set`, `matrix[0][1]`, `9`}}, `{"matrix":[[1,9],[3]]}`},
		{`A whole row of a nested array`, `{"matrix":[[1,2],[3]]}`, []patchStep{{`set`, `matrix[1]`, `[4,5]`}}, `{"matrix":[[1,2],[4,5]]}`},
		{`With missing parents`, `{}`, []patchStep{{`set`, `profile.tags[0]`, `"a"`}}, `{"profile":{"tags":["a"]}}`},

		// remove
		{`A string, number or boolean`, `{"name":"Alice","age":31}`, []patchStep{{`remove`, `age`, ``}}, `{"name":"Alice"}`},
		{`A field that is null`, `{"name":"Alice","phone":null}`, []patchStep{{`remove`, `phone`, ``}}, `{"name":"Alice"}`},
		{`A whole object`, `{"name":"Alice","address":{"city":"Sofia"}}`, []patchStep{{`remove`, `address`, ``}}, `{"name":"Alice"}`},
		{`A whole array`, `{"name":"Alice","tags":["a"]}`, []patchStep{{`remove`, `tags`, ``}}, `{"name":"Alice"}`},
		{`A field of a nested object`, `{"address":{"city":"Sofia","zip":"1000"}}`, []patchStep{{`remove`, `address.zip`, ``}}, `{"address":{"city":"Sofia"}}`},
		{`The last field of a nested object`, `{"address":{"city":"Sofia"}}`, []patchStep{{`remove`, `address.city`, ``}}, `{"address":{}}`},
		{`The last field of the document`, `{"name":"Alice"}`, []patchStep{{`remove`, `name`, ``}}, `{}`},
		{`A missing field`, `{"name":"Alice"}`, []patchStep{{`remove`, `age`, ``}}, `{"name":"Alice"}`},
		{`A field of a missing object`, `{"name":"Alice"}`, []patchStep{{`remove`, `address.city`, ``}}, `{"name":"Alice"}`},
		{`A field of null`, `{"address":null}`, []patchStep{{`remove`, `address.city`, ``}}, `{"address":null}`},
		{`A field of a number`, `{"address":5}`, []patchStep{{`remove`, `address.city`, ``}}, `{"address":5}`},
		{`The first element`, `{"tags":["a","b","c"]}`, []patchStep{{`remove`, `tags[0]`, ``}}, `{"tags":["b","c"]}`},
		{`The last element`, `{"tags":["a","b","c"]}`, []patchStep{{`remove`, `tags[2]`, ``}}, `{"tags":["a","b"]}`},
		{`The only element`, `{"tags":["a"]}`, []patchStep{{`remove`, `tags[0]`, ``}}, `{"tags":[]}`},
		{`An element that is null`, `{"tags":["a",null]}`, []patchStep{{`remove`, `tags[1]`, ``}}, `{"tags":["a"]}`},
		{`An index beyond the end`, `{"tags":["a"]}`, []patchStep{{`remove`, `tags[5]`, ``}}, `{"tags":["a"]}`},
		{`An index of an empty array`, `{"tags":[]}`, []patchStep{{`remove`, `tags[0]`, ``}}, `{"tags":[]}`},
		{`An index of a missing array`, `{}`, []patchStep{{`remove`, `tags[0]`, ``}}, `{}`},
		{`An index of an array that is null`, `{"tags":null}`, []patchStep{{`remove`, `tags[0]`, ``}}, `{"tags":null}`},
		{`An index of a string`, `{"tags":"abc"}`, []patchStep{{`remove`, `tags[0]`, ``}}, `{"tags":"abc"}`},
		{`A field of an array element`, `{"orders":[{"id":1,"note":"x"}]}`, []patchStep{{`remove`, `orders[0].note`, ``}}, `{"orders":[{"id":1}]}`},
		{`A field of a missing element`, `{"orders":[]}`, []patchStep{{`remove`, `orders[0].note`, ``}}, `{"orders":[]}`},
		{`An element of a nested array`, `{"matrix":[[1,2],[3]]}`, []patchStep{{`remove`, `matrix[0][1]`, ``}}, `{"matrix":[[1],[3]]}`},

		// increment
		{`Add`, `{"n":5}`, []patchStep{{`increment`, `n`, `3`}}, `{"n":8}`},
		{`Subtract`, `{"n":5}`, []patchStep{{`increment`, `n`, `-3`}}, `{"n":2}`},
		{`Below zero`, `{"n":1}`, []patchStep{{`increment`, `n`, `-3`}}, `{"n":-2}`},
		{`By 0`, `{"n":5}`, []patchStep{{`increment`, `n`, `0`}}, `{"n":5}`},
		{`A fraction by 0, the text changes`, `{"n":1.0}`, []patchStep{{`increment`, `n`, `0`}}, `{"n":1}`},
		{`A missing field`, `{}`, []patchStep{{`increment`, `n`, `3`}}, `{"n":3}`},
		{`A missing field, subtract`, `{}`, []patchStep{{`increment`, `n`, `-3`}}, `{"n":-3}`},
		{`Missing parents`, `{}`, []patchStep{{`increment`, `stats.views`, `1`}}, `{"stats":{"views":1}}`},
		{`A field of a nested object`, `{"stats":{"views":9}}`, []patchStep{{`increment`, `stats.views`, `1`}}, `{"stats":{"views":10}}`},
		{`A parent that is not an object`, `{"stats":5}`, []patchStep{{`increment`, `stats.views`, `1`}}, ``},
		{`A parent that is null`, `{"stats":null}`, []patchStep{{`increment`, `stats.views`, `1`}}, ``},
		{`An element of an array that is null`, `{"counts":null}`, []patchStep{{`increment`, `counts[0]`, `5`}}, ``},
		{`A whole number by a fraction`, `{"n":5}`, []patchStep{{`increment`, `n`, `0.5`}}, `{"n":5.5}`},
		{`A fraction by a whole number`, `{"n":2.5}`, []patchStep{{`increment`, `n`, `1`}}, `{"n":3.5}`},
		{`Fractions that add up to a whole number`, `{"n":2.5}`, []patchStep{{`increment`, `n`, `0.5`}}, `{"n":3}`},
		{`The usual rounding`, `{"n":0.1}`, []patchStep{{`increment`, `n`, `0.2`}}, `{"n":0.30000000000000004}`},
		{`A number with an exponent`, `{"n":1e2}`, []patchStep{{`increment`, `n`, `1`}}, `{"n":101}`},
		{`Above 2^53, exact`, `{"n":9007199254740993}`, []patchStep{{`increment`, `n`, `2`}}, `{"n":9007199254740995}`},
		{`Above the largest int64`, `{"n":9223372036854775807}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`Below the smallest int64`, `{"n":-9223372036854775808}`, []patchStep{{`increment`, `n`, `-1`}}, ``},
		{`A whole number that is already above the range`, `{"n":9223372036854775808}`, []patchStep{{`increment`, `n`, `-1`}}, ``},
		{`A large number with an exponent`, `{"n":1e20}`, []patchStep{{`increment`, `n`, `1`}}, `{"n":1e+20}`},
		{`A number too large for float64`, `{"n":1e400}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`A field that is null`, `{"n":null}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`A number in a string`, `{"n":"5"}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`A boolean`, `{"n":true}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`An array`, `{"n":[1,2]}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`An object`, `{"n":{"a":1}}`, []patchStep{{`increment`, `n`, `1`}}, ``},
		{`An array element that is not a number`, `{"counts":["a"]}`, []patchStep{{`increment`, `counts[0]`, `1`}}, ``},
		{`An array element`, `{"counts":[1,2]}`, []patchStep{{`increment`, `counts[1]`, `5`}}, `{"counts":[1,7]}`},
		{`At the length of an array`, `{"counts":[1,2]}`, []patchStep{{`increment`, `counts[2]`, `5`}}, `{"counts":[1,2,5]}`},
		{`Beyond the end of an array`, `{"counts":[1,2]}`, []patchStep{{`increment`, `counts[3]`, `5`}}, ``},
		{`An element of a missing array`, `{}`, []patchStep{{`increment`, `counts[0]`, `5`}}, `{"counts":[5]}`},
		{`A field of an array element`, `{"items":[{"id":1,"qty":2}]}`, []patchStep{{`increment`, `items[0].qty`, `1`}}, `{"items":[{"id":1,"qty":3}]}`},
		{`A missing field of an array element`, `{"items":[{"id":1}]}`, []patchStep{{`increment`, `items[0].qty`, `1`}}, `{"items":[{"id":1,"qty":1}]}`},
		{`An element of a nested array`, `{"matrix":[[1,2],[3]]}`, []patchStep{{`increment`, `matrix[1][0]`, `1`}}, `{"matrix":[[1,2],[4]]}`},

		// field names
		{`With a dot`, `{"zip.code":"1000"}`, []patchStep{{`set`, `"zip.code"`, `"4000"`}}, `{"zip.code":"4000"}`},
		{`The same without quotes is a nested field`, `{"zip.code":"1000"}`, []patchStep{{`set`, `zip.code`, `"4000"`}}, `{"zip.code":"1000","zip":{"code":"4000"}}`},
		{`With a space or a dash`, `{"first-name":"A"}`, []patchStep{{`set`, `"first-name"`, `"B"`}}, `{"first-name":"B"}`},
		{`Only digits, in an object`, `{"orders":{"42":{"n":1}}}`, []patchStep{{`increment`, `orders."42".n`, `1`}}, `{"orders":{"42":{"n":2}}}`},
		{`Only digits, with missing parents`, `{}`, []patchStep{{`set`, `orders."0"`, `"x"`}}, `{"orders":{"0":"x"}}`},
		{`Digits as a field name of an array`, `{"orders":["x"]}`, []patchStep{{`remove`, `orders."0"`, ``}}, `{"orders":["x"]}`},
		{`A reserved word`, `{"present":1}`, []patchStep{{`increment`, `"present"`, `1`}}, `{"present":2}`},
		{`An empty name`, `{"":1}`, []patchStep{{`increment`, `""`, `1`}}, `{"":2}`},
		{`Other alphabets`, `{"име":"Иван"}`, []patchStep{{`set`, `"име"`, `"Петър"`}}, `{"име":"Петър"}`},
		{`With a quote`, `{"a\"b":1}`, []patchStep{{`increment`, `"a\"b"`, `1`}}, `{"a\"b":2}`},
		{`Upper and lower case are different`, `{"Name":"A"}`, []patchStep{{`set`, `name`, `"B"`}}, `{"Name":"A","name":"B"}`},
		{`The same name twice`, `{"a":1,"a":2}`, []patchStep{{`set`, `a`, `3`}}, ``},
		{`Next to a name that is there twice`, `{"a":1,"a":2,"b":3}`, []patchStep{{`increment`, `b`, `1`}}, `{"a":1,"a":2,"b":4}`},

		// several operations
		{`One of each`, `{"name":"Alice","logins":4,"legacy":true}`, []patchStep{{`set`, `name`, `"Alicia"`}, {`remove`, `legacy`, ``}, {`increment`, `logins`, `1`}}, `{"name":"Alicia","logins":5}`},
		{`Two new elements`, `{"tags":[]}`, []patchStep{{`set`, `tags[0]`, `"a"`}, {`set`, `tags[1]`, `"b"`}}, `{"tags":["a","b"]}`},
		{`Two elements in the wrong order`, `{"tags":[]}`, []patchStep{{`set`, `tags[1]`, `"b"`}, {`set`, `tags[0]`, `"a"`}}, ``},
		{`The same number twice`, `{"n":1}`, []patchStep{{`increment`, `n`, `1`}, {`increment`, `n`, `1`}}, `{"n":3}`},
		{`Change what was just created`, `{}`, []patchStep{{`set`, `user`, `{"n":1}`}, {`increment`, `user.n`, `1`}}, `{"user":{"n":2}}`},
		{`Set the same field twice`, `{}`, []patchStep{{`set`, `a`, `1`}, {`set`, `a`, `2`}}, `{"a":2}`},
		{`Another type, then a field of it`, `{"a":5}`, []patchStep{{`set`, `a`, `{}`}, {`set`, `a.b`, `1`}}, `{"a":{"b":1}}`},
		{`Remove, then increment, which starts again`, `{"n":7}`, []patchStep{{`remove`, `n`, ``}, {`increment`, `n`, `1`}}, `{"n":1}`},
		{`Remove by the original positions 0 and 1`, `{"tags":["a","b","c"]}`, []patchStep{{`remove`, `tags[1]`, ``}, {`remove`, `tags[0]`, ``}}, `{"tags":["c"]}`},
		{`The same in the wrong order`, `{"tags":["a","b","c"]}`, []patchStep{{`remove`, `tags[0]`, ``}, {`remove`, `tags[1]`, ``}}, `{"tags":["b"]}`},
		{`Another type, then increment`, `{"n":1}`, []patchStep{{`set`, `n`, `"x"`}, {`increment`, `n`, `1`}}, ``},
		{`One that fails after another that worked`, `{"n":1,"name":"Alice"}`, []patchStep{{`increment`, `n`, `1`}, {`increment`, `name`, `1`}}, ``},

		// a missing key
		{`Start a counter`, `{}`, []patchStep{{`increment`, `clicks`, `1`}}, `{"clicks":1}`},
		{`Start a list`, `{}`, []patchStep{{`set`, `events`, `[{"type":"login"}]`}}, `{"events":[{"type":"login"}]}`},
		{`Build a document`, `{}`, []patchStep{{`set`, `name`, `"Alice"`}, {`set`, `address.city`, `"Sofia"`}, {`increment`, `logins`, `1`}}, `{"name":"Alice","address":{"city":"Sofia"},"logins":1}`},
		{`Remove something`, `{}`, []patchStep{{`remove`, `legacy`, ``}}, `{}`},
		{`An index that is too high`, `{}`, []patchStep{{`set`, `tags[3]`, `"x"`}}, ``},

		// what stays the same
		{`Numbers are not rewritten`, `{"a":1.0,"b":1e2,"n":1}`, []patchStep{{`increment`, `n`, `1`}}, `{"a":1.0,"b":1e2,"n":2}`},
		{`A field that is set keeps its place`, `{"a":1,"b":2,"c":3}`, []patchStep{{`set`, `b`, `9`}}, `{"a":1,"b":9,"c":3}`},
		{`A new field is the last one`, `{"b":2}`, []patchStep{{`set`, `a`, `1`}}, `{"b":2,"a":1}`},
		{`Other elements of an array`, `{"list":[1.0,"x",{"b":1,"a":2}]}`, []patchStep{{`remove`, `list[1]`, ``}}, `{"list":[1.0,{"b":1,"a":2}]}`},

		// spaces
		{"spaces around the rest are kept", "{ \"a\" : 1.0 ,\n \"b\": [ 1 , 2 ] , \"c\":3 }", []patchStep{{"set", "b[0]", "9"}}, "{ \"a\" : 1.0 ,\n \"b\": [ 9 , 2 ] , \"c\":3 }"},
		{"spaces when a field is added", "{ \"a\" : 1 }\n", []patchStep{{"set", "b", "2"}}, "{ \"a\" : 1 ,\"b\":2}"},
		{"spaces of an empty object", "{ }", []patchStep{{"set", "a", "1"}}, `{"a":1}`},
		{"spaces when nothing changes", "{ \"a\" : { } }\n", []patchStep{{"remove", "a.b", ""}, {"remove", "c", ""}}, "{ \"a\" : { } }\n"},

		// field names
		{"escaped in the document", `{"\u0061":1}`, []patchStep{{"increment", "a", "1"}}, `{"\u0061":2}`},
		{"added with special characters", `{}`, []patchStep{{"set", "\"<&>\n\\\\\"", "1"}}, "{\"<&>\\u000a\\\\\\\\\":1}"},
		{"gjson syntax", `{"*":1,"a":2}`, []patchStep{{"increment", `"*"`, "1"}, {"set", `"@this"`, "3"}, {"set", `"#"`, "4"}}, `{"*":2,"a":2,"@this":3,"#":4}`},
		{"repeated after a change of another field", `{"a":1,"b":{},"a":2}`, []patchStep{{"set", "b.a", "1"}, {"remove", "a", ""}}, ""},
		{"repeated parent", `{"a":{},"a":{}}`, []patchStep{{"remove", "a.b", ""}}, ""},

		// several operations on what a previous one has created
		{"removed and added again goes to the end", `{"a":1,"b":2}`, []patchStep{{"remove", "a", ""}, {"set", "a", "3"}}, `{"b":2,"a":3}`},
		{"into a value that was set", `{}`, []patchStep{{"set", "a", `{"b":[1,2]}`}, {"increment", "a.b[1]", "5"}, {"set", "a.b[2]", "0"}}, `{"a":{"b":[1,7,0]}}`},
		{"into an element that has moved", `{"a":[{"n":1},{"n":2}]}`, []patchStep{{"set", "a[1].x", "1"}, {"remove", "a[0]", ""}, {"increment", "a[0].n", "1"}}, `{"a":[{"n":3,"x":1}]}`},
		{"a changed object is not a number", `{"a":{"b":1}}`, []patchStep{{"set", "a.b", "2"}, {"increment", "a", "1"}}, ""},
		{"a changed object that is set", `{"a":{"b":1}}`, []patchStep{{"set", "a.b", "2"}, {"set", "a", "1"}}, `{"a":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := []byte(tc.doc)
			result, err := ApplyPatch(doc, toPatchOps(t, tc.steps))
			require.Equal(t, tc.doc, string(doc), "the document must not be changed")
			if tc.want == "" {
				_, ok := errors.AsType[*PatchError](err)
				require.True(t, ok, "error: %v, result: %s", err, result)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, string(result))
			require.True(t, IsValid(result))
		})
	}
}

func TestApplyPatch_FailedOperation(t *testing.T) {
	t.Parallel()

	_, err := ApplyPatch([]byte(`{"n":1,"name":"x"}`), toPatchOps(t, []patchStep{{"increment", "n", "1"}, {"increment", "name", "1"}}))
	patchErr, ok := errors.AsType[*PatchError](err)
	require.True(t, ok)
	require.Equal(t, 1, patchErr.Op)
	require.EqualError(t, err, "operation 1: the current value is not a number")
}

func TestApplyPatch_PartOfVector(t *testing.T) {
	t.Parallel()

	doc := `{"t":"a","v":` + vectorOf(`[1,2]`) + `,"p":{"v":` + vectorOf(`[3]`) + `}}`
	for _, steps := range [][]patchStep{
		{{"set", "v[1]", "5"}},
		{{"set", "v.value", "[5]"}},
		{{"set", "v.value[1]", "5"}},
		{{"set", "v.a", "5"}},
		{{"remove", "v[0]", ""}},
		{{"remove", "v.value", ""}},
		{{"increment", "v[0]", "1"}},
		{{"increment", "p.v.value[0]", "1"}},
		// also one that the patch has set
		{{"set", "new", vectorOf(`[1]`)}, {"set", "new.value[0]", "2"}},
		{{"set", "new", vectorOf(`[1]`)}, {"set", "new[0]", "2"}},
		{{"set", "p", `{"x":` + vectorOf(`[1]`) + `}`}, {"remove", "p.x.type", ""}},
	} {
		_, err := ApplyPatch([]byte(doc), toPatchOps(t, steps))
		require.ErrorIs(t, err, errPartOfVector, steps)
	}

	for _, tc := range []struct {
		steps []patchStep
		want  string
	}{
		{[]patchStep{{"set", "v", vectorOf(`[7]`)}, {"set", "v", vectorOf(`[8]`)}}, `{"t":"a","v":` + vectorOf(`[8]`) + `,"p":{"v":` + vectorOf(`[3]`) + `}}`},
		{[]patchStep{{"set", "v", `[7]`}, {"set", "v[0]", `8`}, {"remove", "p.v", ""}}, `{"t":"a","v":[8],"p":{}}`},
		{[]patchStep{{"set", "p.x", `1`}, {"set", "t", `"b"`}}, `{"t":"b","v":` + vectorOf(`[1,2]`) + `,"p":{"v":` + vectorOf(`[3]`) + `,"x":1}}`},
	} {
		got, err := ApplyPatch([]byte(doc), toPatchOps(t, tc.steps))
		require.NoError(t, err)
		require.Equal(t, tc.want, string(got))
	}
}

func TestIncrement(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		current, amount string
		// empty when it must fail
		want string
	}{
		{"5", "0", "5"},
		{"-0", "0", "0"},
		{"1.0", "0", "1"},
		{"2.5", "0.5", "3"},
		{"0.1", "0.2", "0.30000000000000004"},
		{"1e2", "1", "101"},
		{"9007199254740993", "1", "9007199254740994"},
		{"9007199254740993", "0.5", "9007199254740992"},
		{"9223372036854775806", "1", "9223372036854775807"},
		{"9223372036854775807", "1", ""},
		{"-9223372036854775808", "-1", ""},
		{"-9223372036854775808", "9223372036854775807", "-1"},
		{"9223372036854775808", "-1", ""},
		{"9223372036854775808", "0.5", ""},
		{"1e400", "1", ""},
		{"1e308", "1e308", ""},
		{"1e400", "-1e308", ""},
		{"9e17", "2e17", "1.1e+18"},
		{"1.1e+18", "1", "1.1e+18"},
		{"0.0000001", "0", "1e-07"},
		{`"1"`, "1", ""},
		{"null", "1", ""},
		{"true", "1", ""},
		{"[1]", "1", ""},
	} {
		t.Run(tc.current+" "+tc.amount, func(t *testing.T) {
			t.Parallel()

			sum, err := increment(tc.current, tc.amount)
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, sum)
			require.True(t, IsValidAny([]byte(sum)))
		})
	}
}

func TestValidateAmount(t *testing.T) {
	t.Parallel()

	for _, amount := range []string{"1", "-1", "0", "1.5", "1e2", "9223372036854775807", "-9223372036854775808", "1e-400"} {
		require.NoError(t, ValidateAmount([]byte(amount)), amount)
	}
	for _, amount := range []string{`"1"`, "null", "true", "[]", "{}", "9223372036854775808", "1e400", "-1e400"} {
		require.Error(t, ValidateAmount([]byte(amount)), amount)
	}
}

// random operations give the same result as the same change of the decoded document
func TestApplyPatch_Random(t *testing.T) {
	t.Parallel()

	seed := rand.Uint64()
	t.Logf("seed: %d", seed)
	rnd := rand.New(rand.NewPCG(seed, 0))
	names := []string{"a", "b", "", "0", "a.b", "é", `"`}

	var randomValue func(depth int) any
	randomObject := func(depth int) map[string]any {
		object := make(map[string]any)
		for range rnd.IntN(4) {
			object[names[rnd.IntN(len(names))]] = randomValue(depth - 1)
		}
		return object
	}
	randomValue = func(depth int) any {
		switch kind := rnd.IntN(8); {
		case depth > 0 && kind < 3:
			return randomObject(depth)
		case depth > 0 && kind < 5:
			array := make([]any, 0)
			for range rnd.IntN(4) {
				array = append(array, randomValue(depth-1))
			}
			return array
		case kind == 5:
			return nil
		case kind == 6:
			return "x"
		default:
			return float64(rnd.IntN(100))
		}
	}
	marshal := func(value any) string {
		raw, err := sonic.Marshal(value)
		require.NoError(t, err)
		return string(raw)
	}

	applied, failed := 0, 0
	for range 50_000 {
		document := randomObject(3)
		doc := marshal(document)

		var steps []patchStep
		var model any = document
		isPossible := true
		for range 1 + rnd.IntN(5) {
			segments := []any{names[rnd.IntN(len(names))]}
			path := strconv.Quote(segments[0].(string))
			for range rnd.IntN(3) {
				if rnd.IntN(2) == 0 {
					index := rnd.IntN(3)
					segments = append(segments, index)
					path += fmt.Sprintf("[%d]", index)
				} else {
					name := names[rnd.IntN(len(names))]
					segments = append(segments, name)
					path += "." + strconv.Quote(name)
				}
			}

			step := patchStep{op: []string{"set", "remove", "increment"}[rnd.IntN(3)], path: path}
			value := randomValue(2)
			if step.op == "increment" {
				value = float64(rnd.IntN(9))
			}
			if step.op != "remove" {
				step.value = marshal(value)
			}
			steps = append(steps, step)

			if isPossible {
				// decoded again, as the model would otherwise change the value of the step
				if step.value != "" {
					require.NoError(t, sonic.UnmarshalString(step.value, &value))
				}
				model, isPossible = patchModel(model, segments, step.op, value)
			}
		}

		result, err := ApplyPatch([]byte(doc), toPatchOps(t, steps))
		if !isPossible {
			failed++
			require.Error(t, err, "%s %v", doc, steps)
			continue
		}
		applied++
		require.NoError(t, err, "%s %v", doc, steps)

		var decoded any
		require.NoError(t, sonic.Unmarshal(result, &decoded))
		require.Equal(t, model, decoded, "%s %v", doc, steps)
	}
	require.NotZero(t, applied)
	require.NotZero(t, failed)
}

// patchModel changes a decoded value, false when the operation does not fit
func patchModel(value any, path []any, op string, operand any) (any, bool) {
	if len(path) == 0 {
		if op == "increment" {
			number, ok := value.(float64)
			if !ok {
				return nil, false
			}
			return number + operand.(float64), true
		}
		return operand, true
	}

	// a missing value: it is created, and an increment starts with the amount
	create := func(path []any) (any, bool) {
		created := operand
		for i, segment := range slices.Backward(path) {
			switch segment := segment.(type) {
			case string:
				created = map[string]any{segment: created}
			case int:
				if segment != 0 || i != len(path)-1 {
					return nil, false
				}
				created = []any{created}
			}
		}
		return created, true
	}

	name, isName := path[0].(string)
	object, isObject := value.(map[string]any)
	array, isArray := value.([]any)
	if (isName && !isObject) || (!isName && !isArray) {
		switch op {
		case "remove":
			return value, true
		case "increment":
			return nil, false
		default:
			return create(path)
		}
	}

	if isName {
		current, exist := object[name]
		switch {
		case !exist && op == "remove":
			return value, true
		case len(path) == 1 && op == "remove":
			delete(object, name)
			return object, true
		}

		var changed any
		var ok bool
		if exist {
			changed, ok = patchModel(current, path[1:], op, operand)
		} else {
			changed, ok = create(path[1:])
		}
		if !ok {
			return nil, false
		}
		object[name] = changed
		return object, true
	}

	index := path[0].(int)
	if index >= len(array) {
		if op == "remove" {
			return value, true
		}
		if index > len(array) || len(path) != 1 {
			return nil, false
		}
		return append(array, operand), true
	}
	if len(path) == 1 && op == "remove" {
		return slices.Delete(array, index, index+1), true
	}
	changed, ok := patchModel(array[index], path[1:], op, operand)
	if !ok {
		return nil, false
	}
	array[index] = changed
	return array, true
}

func BenchmarkApplyPatch(b *testing.B) {
	const operations = 1024

	for _, size := range []int{32 << 10, 1 << 20, 16 << 20} {
		var sb strings.Builder
		sb.WriteString(`{"items":[`)
		elements := 0
		for ; sb.Len() < size-20_000; elements++ {
			if elements != 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `{"id":%d,"name":"item","tags":["a","b"]}`, elements)
		}
		sb.WriteByte(']')
		for i := range operations {
			fmt.Fprintf(&sb, `,"f%d":%d`, i, i)
		}
		sb.WriteByte('}')
		doc := []byte(sb.String())

		fields := make([]patchStep, 0, operations)
		removals := make([]patchStep, 0, operations)
		for i := range operations {
			fields = append(fields, patchStep{"increment", fmt.Sprintf("f%d", i), "5"})
			removals = append(removals, patchStep{"remove", "items[0]", ""})
		}

		for name, steps := range map[string][]patchStep{
			"one field":     fields[:1],
			"fields":        fields,
			"first element": removals,
		} {
			ops := toPatchOps(b, steps)
			b.Run(fmt.Sprintf("%s/%dKB", name, size>>10), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := ApplyPatch(doc, ops); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
