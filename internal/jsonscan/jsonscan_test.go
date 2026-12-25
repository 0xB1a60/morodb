package jsonscan

import (
	"bytes"
	"math"
	"math/rand/v2"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// referenceString is String, one byte at a time
func referenceString(b []byte, i int) (int, bool) {
	escaped := false
	for ; i < len(b); i++ {
		switch b[i] {
		case '\\':
			escaped = true
			i++
		case '"':
			return i + 1, escaped
		}
	}
	return Damaged, false
}

// referenceSkip is SkipContainer, one byte at a time
func referenceSkip(b []byte, i int, opening byte, closing byte) int {
	depth := 1
	for i < len(b) {
		switch b[i] {
		case '"':
			i, _ = referenceString(b, i+1)
			if i < 0 {
				return Damaged
			}
			continue
		case opening:
			depth++
		case closing:
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return Damaged
}

func newRand(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // the same documents on every run
}

// randomText returns up to 300 bytes, long runs of plain text between the characters that matter
func randomText(r *rand.Rand, alphabet string, density int) []byte {
	b := make([]byte, r.IntN(300))
	for i := range b {
		b[i] = 'a'
		if r.IntN(100) < density {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
	}
	return b
}

// withoutLooseBackslashes removes the backslashes outside of strings, which are not valid anywhere in JSON
func withoutLooseBackslashes(b []byte) []byte {
	inString := false
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			inString = !inString
		case b[i] == '\\' && inString:
			i++
		case b[i] == '\\':
			b[i] = 'a'
		}
	}
	return b
}

func TestAssemblyIsUsed(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("there is no assembly for this platform")
	}
	require.True(t, hasBlocks)
}

func TestStringAgainstReference(t *testing.T) {
	r := newRand(1)
	for range 50_000 {
		b := randomText(r, `"\\\\`, []int{1, 3, 20, 90}[r.IntN(4)])
		end, escaped := referenceString(b, 0)

		got, gotEscaped := String(b, 0)
		require.Equal(t, end, got, "%q", b)
		require.Equal(t, escaped, gotEscaped, "%q", b)

		got, gotEscaped = stringGo(b, 0)
		require.Equal(t, end, got, "%q", b)
		require.Equal(t, escaped, gotEscaped, "%q", b)
	}
}

func TestSkipContainerAgainstReference(t *testing.T) {
	r := newRand(2)
	for range 50_000 {
		b := randomText(r, []string{`{}`, `{}"`, `{{}}[]"\`, `{{{}}"\\\`}[r.IntN(4)], []int{2, 10, 40, 100}[r.IntN(4)])
		b = withoutLooseBackslashes(b)
		end := referenceSkip(b, 0, '{', '}')
		require.Equal(t, end, SkipContainer(b, 0, '{', '}'), "%q", b)
		require.Equal(t, end, skipContainerGo(b, 0, '{', '}'), "%q", b)
	}
}

func TestSkip(t *testing.T) {
	for _, value := range []string{`1`, `-1.5e3`, `true`, `null`, `""`, `"a\"b"`, `{}`, `[]`, `{"a":[{"b":"]}"}]}`, `[[],[1,"]"]]`,
		`"` + strings.Repeat(`x`, 500) + `"`, `[` + strings.Repeat(`{"a":[1]},`, 100) + `1]`} {
		for _, after := range []string{``, `,1`, ` `, `}`, `]`} {
			require.Equal(t, len(value), Skip([]byte(value+after), 0), value+after)
		}
	}
	for _, damaged := range []string{`"a`, `"a\"`, `{"a":1`, `[1,"]`, `,`, `}`, `[` + strings.Repeat(`1,`, 100)} {
		require.Equal(t, Damaged, Skip([]byte(damaged), 0), damaged)
	}
}

func TestContainerElements(t *testing.T) {
	elements := func(array string) ([]string, bool) {
		b := []byte(array)
		values := []string{}
		i, done := First(b, 1, ']')
		for !done {
			end := Skip(b, i)
			if end == Damaged {
				return nil, false
			}
			values = append(values, string(b[i:end]))
			i, done = Next(b, end, ']')
		}
		return values, i == len(b)
	}

	for array, expected := range map[string][]string{
		`[]`:                        {},
		"[ \n ]":                    {},
		`[1]`:                       {`1`},
		`[ 1 , "a,]" , [2,3] , {}]`: {`1`, `"a,]"`, `[2,3]`, `{}`},
	} {
		values, ok := elements(array)
		require.True(t, ok, array)
		require.Equal(t, expected, values, array)
	}
	for _, damaged := range []string{`[`, `[ `, `[1`, `[1,`, `[1, `, `[1 2]`, `[1}`, `[,]`} {
		_, ok := elements(damaged)
		require.False(t, ok, damaged)
	}
}

func TestKeysFind(t *testing.T) {
	many := []string{}
	for i := range 2 * manyKeys {
		many = append(many, "k"+strconv.Itoa(i))
	}
	for _, names := range [][]string{{"a", "b", "c d"}, append([]string{"a", "b", "c d"}, many...)} {
		keys := NewKeys(names)
		require.Equal(t, len(names), keys.Len())
		for object, expected := range map[string]string{
			`{"a":1}`:                              `a=1`,
			`{"x":"}","y":{"a":2},"z":[3],"a":4}`:  `a=4`,
			`{ "x" : "long text here" , "b" : 5 }`: `b=5`,
			`{"\u0061":6}`:                         `a=6`,
			`{"x\"a":1,"c d":7}`:                   `c d=7`,
			`{"x":null}`:                           ``,
			`{"x":1 }`:                             ``,
		} {
			found, value := keys.Find([]byte(object), 1+strings.IndexByte(object[1:], '"'))
			if expected == "" {
				require.Equal(t, -1, found, object)
				require.Equal(t, len(object), value, object)
				continue
			}
			require.Equal(t, expected, names[found]+"="+object[value:value+1], object)
		}
		for _, damaged := range []string{`{"x"`, `{"x":`, `{"x":1`, `{"x":"a}`, `{"x":1,`, `{"x":1]`, `{"x":,"a":1}`, `{"x":1,2}`, `{x":1}`, `{"x" 1}`, `{"x","a":1}`, `{"x": `, `{"x`} {
			found, value := keys.Find([]byte(damaged), 1)
			require.Equal(t, -1, found, damaged)
			require.Equal(t, Damaged, value, damaged)
		}
	}
}

func TestNumber(t *testing.T) {
	numbers := []string{`0`, `-0`, `1`, `-1.5`, `0.1`, `999999999999999`, `9999999999999999`, `9007199254740993`, `0.000000000000001`, `1e3`, `1E-7`, `1e400`,
		`12345678901234567890`, `123456789012345.6`}
	r := newRand(3)
	for range 100_000 {
		number := strconv.FormatInt(r.Int64()>>r.IntN(63), 10)
		if r.IntN(2) == 0 {
			number += "." + strconv.Itoa(r.IntN(1<<(1+r.IntN(40))))
		}
		numbers = append(numbers, number)
	}
	for _, number := range numbers {
		expected, _ := strconv.ParseFloat(number, 64)
		// the bits, as the result has to be the same and not only close
		require.Equal(t, math.Float64bits(expected), math.Float64bits(Number([]byte(number))), number)
	}
	// damaged numbers do not panic
	for _, number := range []string{``, `-`, `.`, `1.2.3`, `-.`, `1-2`} {
		Number([]byte(number))
	}
}

func TestAppendUnescapedAgainstGJSON(t *testing.T) {
	pieces := []string{`a`, `é`, `😀`, `\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`, `\u0041`, `\u00e9`, `\uD83D\uDE00`, `\ud83d`, `\ude00`, `\uFFFF`, `\u0000`}
	r := newRand(4)
	var buffer []byte
	for range 50_000 {
		var content strings.Builder
		for range r.IntN(8) {
			content.WriteString(pieces[r.IntN(len(pieces))])
		}
		buffer = AppendUnescaped(buffer[:0], []byte(content.String()))
		if expected := gjson.Parse(`"` + content.String() + `"`).Str; string(buffer) != expected {
			require.Equal(t, expected, string(buffer), content.String())
		}
	}
	// damaged escapes do not panic
	for _, content := range []string{`\`, `\u`, `\u12`, `\ud83d\u12`, `\uzzzz`, `\x`} {
		AppendUnescaped(nil, []byte(content))
	}
}

func BenchmarkSkipContainer(b *testing.B) {
	for _, bench := range []struct {
		name     string
		document []byte
	}{
		{"small objects", []byte(strings.Repeat(`{"id":12345,"name":"item number","tags":["a","b"]},`, 1000) + `1]`)},
		{"escaped text", []byte(strings.Repeat(`"some text with a \"quote\" ",`, 2000) + `1]`)},
	} {
		b.Run(bench.name+"/assembly", func(b *testing.B) {
			b.SetBytes(int64(len(bench.document)))
			for b.Loop() {
				SkipContainer(bench.document, 0, '[', ']')
			}
		})
		b.Run(bench.name+"/go", func(b *testing.B) {
			b.SetBytes(int64(len(bench.document)))
			for b.Loop() {
				skipContainerGo(bench.document, 0, '[', ']')
			}
		})
	}
}

func BenchmarkString(b *testing.B) {
	text := append(bytes.Repeat([]byte(`some text with a \"quote\" `), 2000), '"')
	b.Run("assembly", func(b *testing.B) {
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			String(text, 0)
		}
	})
	b.Run("go", func(b *testing.B) {
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			stringGo(text, 0)
		}
	})
}

// BenchmarkField finds the last field of a document, which is most of the work of a filter
func BenchmarkField(b *testing.B) {
	for _, bench := range []struct {
		name  string
		items int
	}{
		{"0.3KB", 3},
		{"5KB", 70},
		{"70KB", 1000},
	} {
		items := strings.TrimSuffix(strings.Repeat(`{"id":12345,"name":"item number","tags":["a","b"],"price":10.5},`, bench.items), ",")
		text := `{"id":"u-1","status":"active","items":[` + items + `],"created_at":"2025-06-15T11:00:00Z","age":30}`
		document := []byte(text)
		keys := NewKeys([]string{"age"})

		_, value := keys.Find(document, 1)
		require.Equal(b, "30", string(document[value:Skip(document, value)]))
		require.Equal(b, "30", gjson.Get(text, "age").Raw)

		b.Run(bench.name+"/jsonscan", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, value := keys.Find(document, 1)
				Number(document[value:Scalar(document, value)])
			}
		})
		b.Run(bench.name+"/gjson", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = gjson.Get(text, "age").Num
			}
		})
		b.Run(bench.name+"/sonic", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				node, err := sonic.GetFromString(text, "age")
				if err != nil {
					b.Fatal(err)
				}
				if _, err := node.Float64(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
