package primitive

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBytesToString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   []byte
		want string
	}{
		{
			name: "empty",
			in:   []byte{},
			want: "",
		},
		{
			name: "ascii",
			in:   []byte("hello"),
			want: "hello",
		},
		{
			name: "utf8",
			in:   []byte("こんにちは"),
			want: "こんにちは",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BytesToString(tt.in)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestBytesToStringAliasesSlice(t *testing.T) {
	t.Parallel()

	b := []byte("hello")

	s := BytesToString(b)

	b[0] = 'j'

	require.Equal(t, "jello", s)
}

type testCfg struct {
	A int
	B string
	C []int
}

type testOpt func(*testCfg)

func TestOptsToCfg_NoOptionsReturnsZeroValue(t *testing.T) {
	t.Parallel()

	require.Equal(t, testCfg{}, OptsToCfg[testCfg, testOpt]())
	require.Equal(t, testCfg{}, OptsToCfg[testCfg]([]testOpt{}...))
}

func TestOptsToCfg_AppliesOptions(t *testing.T) {
	t.Parallel()

	got := OptsToCfg[testCfg](
		testOpt(func(c *testCfg) { c.A = 5 }),
		testOpt(func(c *testCfg) { c.B = "x" }),
	)

	require.Equal(t, testCfg{A: 5, B: "x"}, got)
}

func TestOptsToCfg_AppliedInOrderLastWins(t *testing.T) {
	t.Parallel()

	var order []int
	got := OptsToCfg[testCfg](
		testOpt(func(c *testCfg) { c.A = 1; order = append(order, 1) }),
		testOpt(func(c *testCfg) { c.A = 2; order = append(order, 2) }),
		testOpt(func(c *testCfg) { c.A = 3; order = append(order, 3) }),
	)

	require.Equal(t, 3, got.A)
	require.Equal(t, []int{1, 2, 3}, order)
}

func TestOptsToCfg_OptionsSeeEarlierChanges(t *testing.T) {
	t.Parallel()

	got := OptsToCfg[testCfg](
		testOpt(func(c *testCfg) { c.A = 10 }),
		testOpt(func(c *testCfg) { c.A *= 2 }),
	)

	require.Equal(t, 20, got.A)
}

func TestOptsToCfg_CallsDoNotShareState(t *testing.T) {
	t.Parallel()

	first := OptsToCfg[testCfg](testOpt(func(c *testCfg) { c.A = 1; c.C = append(c.C, 1) }))
	second := OptsToCfg[testCfg](testOpt(func(c *testCfg) { c.B = "b" }))

	require.Equal(t, testCfg{A: 1, C: []int{1}}, first)
	require.Equal(t, testCfg{B: "b"}, second)
}

func TestOptsToCfg_WorksWithUnnamedFuncType(t *testing.T) {
	t.Parallel()

	got := OptsToCfg[testCfg, func(*testCfg)](func(c *testCfg) { c.A = 9 })

	require.Equal(t, 9, got.A)
}
