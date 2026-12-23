package maintenance

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/changelog"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// reg builds a regular (non-compaction) changelog object.
func reg(version uint64) changelog.ChangelogObject {
	return changelog.ChangelogObject{Version: version}
}

// compact builds a compaction object that covers everything up to and
// including low.
func compact(version, low uint64) changelog.ChangelogObject {
	o := reg(version)
	o.Metadata = changelog.MetadataChange{
		CompactionType: new(changelog.BlockCompactionType),
		LowVersion:     new(low),
	}
	return o
}

func versions(objs []changelog.ChangelogObject) []uint64 {
	out := make([]uint64, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.Version)
	}
	return out
}

func regs(vs ...uint64) []changelog.ChangelogObject {
	out := make([]changelog.ChangelogObject, 0, len(vs))
	for _, v := range vs {
		out = append(out, reg(v))
	}
	return out
}

// ---------------------------------------------------------------------------
// table-driven tests
// ---------------------------------------------------------------------------

func TestSelectRemovableChangelogs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input []changelog.ChangelogObject
		want  []uint64 // expected versions, in order; empty means nothing removable
	}{
		// ---- the cases from the spec ----
		{
			name:  "spec 1: only regular objects",
			input: regs(1, 2, 3, 4),
			want:  nil,
		},
		{
			name:  "spec 2: single compaction covering 1..4",
			input: append(regs(1, 2, 3, 4), compact(5, 4)),
			want:  []uint64{1, 2, 3, 4},
		},
		{
			name: "spec 3: two compactions, second covers the first",
			input: append(
				append(regs(1, 2, 3, 4), compact(5, 4), reg(6), reg(7)),
				compact(8, 7),
			),
			want: []uint64{1, 2, 3, 4, 5, 6, 7},
		},
		{
			name:  "spec 4: compaction covers only a prefix",
			input: append(regs(1, 2, 3, 4), compact(5, 2)),
			want:  []uint64{1, 2},
		},

		// ---- degenerate inputs ----
		{
			name:  "nil input",
			input: nil,
			want:  nil,
		},
		{
			name:  "empty input",
			input: []changelog.ChangelogObject{},
			want:  nil,
		},
		{
			name:  "single regular object",
			input: regs(1),
			want:  nil,
		},
		{
			name:  "single compaction object, nothing below it to cover",
			input: []changelog.ChangelogObject{compact(2, 1)},
			want:  nil,
		},

		// ---- LowVersion boundaries ----
		{
			name:  "low version 1 covers only the first object",
			input: append(regs(1, 2, 3), compact(4, 1)),
			want:  []uint64{1},
		},
		{
			name:  "low version equals last regular object",
			input: append(regs(1, 2, 3), compact(4, 3)),
			want:  []uint64{1, 2, 3},
		},
		{
			name:  "low version equals the compaction's own version (malformed, includes itself)",
			input: append(regs(1, 2, 3), compact(4, 4)),
			want:  []uint64{1, 2, 3, 4},
		},
		{
			name:  "low version greater than every version (malformed, everything returned)",
			input: append(regs(1, 2, 3), compact(4, 100)),
			want:  []uint64{1, 2, 3, 4},
		},
		{
			name:  "low version is max uint64",
			input: append(regs(1, 2, 3), compact(4, math.MaxUint64)),
			want:  []uint64{1, 2, 3, 4},
		},

		// ---- multiple compactions ----
		{
			name:  "later compaction has lower low version, max wins",
			input: append(regs(1, 2, 3, 4), compact(5, 4), reg(6), compact(7, 2)),
			want:  []uint64{1, 2, 3, 4},
		},
		{
			name:  "later compaction has higher low version, max wins",
			input: append(regs(1, 2, 3, 4), compact(5, 2), reg(6), compact(7, 4)),
			want:  []uint64{1, 2, 3, 4},
		},
		{
			name:  "two compactions with identical low version",
			input: append(regs(1, 2, 3), compact(4, 3), compact(5, 3)),
			want:  []uint64{1, 2, 3},
		},
		{
			name: "three chained compactions",
			input: []changelog.ChangelogObject{
				reg(1), reg(2), compact(3, 2),
				reg(4), reg(5), compact(6, 5),
				reg(7), reg(8), compact(9, 8),
			},
			want: []uint64{1, 2, 3, 4, 5, 6, 7, 8},
		},
		{
			name: "compaction in the middle, regular objects after it untouched",
			input: []changelog.ChangelogObject{
				reg(1), reg(2), reg(3), compact(4, 2), reg(5), reg(6),
			},
			want: []uint64{1, 2},
		},
		{
			name: "back-to-back compactions with growing low",
			input: []changelog.ChangelogObject{
				reg(1), reg(2), compact(3, 1), compact(4, 2), compact(5, 3),
			},
			want: []uint64{1, 2, 3},
		},
		{
			name: "only compaction objects",
			input: []changelog.ChangelogObject{
				compact(2, 1), compact(3, 2),
			},
			want: []uint64{2},
		},

		// ---- non-contiguous / unusual version numbers ----
		{
			name:  "gaps in versions, low falls in a gap",
			input: []changelog.ChangelogObject{reg(10), reg(20), reg(30), reg(40), compact(50, 25)},
			want:  []uint64{10, 20},
		},
		{
			name:  "gaps in versions, low exactly on an existing version",
			input: []changelog.ChangelogObject{reg(10), reg(20), reg(30), reg(40), compact(50, 30)},
			want:  []uint64{10, 20, 30},
		},
		{
			name:  "versions do not start at 1, low below first version",
			input: []changelog.ChangelogObject{reg(10), reg(11), reg(12), compact(13, 5)},
			want:  nil,
		},
		{
			name:  "versions do not start at 1, low equals first version",
			input: []changelog.ChangelogObject{reg(10), reg(11), reg(12), compact(13, 10)},
			want:  []uint64{10},
		},
		{
			name: "very large version numbers",
			input: []changelog.ChangelogObject{
				reg(math.MaxUint64 - 3),
				reg(math.MaxUint64 - 2),
				compact(math.MaxUint64-1, math.MaxUint64-3),
			},
			want: []uint64{math.MaxUint64 - 3},
		},

		// ---- partially filled compaction metadata is ignored ----
		{
			name: "low version set but compaction type nil is ignored",
			input: func() []changelog.ChangelogObject {
				o := reg(5)
				o.Metadata.LowVersion = new(uint64(4))
				return append(regs(1, 2, 3, 4), o)
			}(),
			want: nil,
		},
		{
			name: "incomplete compaction ignored, valid one still applied",
			input: func() []changelog.ChangelogObject {
				bad := reg(5)
				bad.Metadata.LowVersion = new(uint64(4))
				return append(regs(1, 2, 3, 4), bad, compact(6, 2))
			}(),
			want: []uint64{1, 2},
		},

		// ---- other metadata fields must not trigger compaction ----
		{
			name: "objects with unrelated metadata are not compactions",
			input: []changelog.ChangelogObject{
				{Version: 1, Metadata: changelog.MetadataChange{Checksum: new("abc"), ContentSize: new(uint64(10))}},
				{Version: 2, Metadata: changelog.MetadataChange{Version: new(uint64(2)), BlockVersion: new(uint64(1))}},
				{Version: 3, Metadata: changelog.MetadataChange{
					SettingsCompression: new(true),
					SettingsBlockIndex:  new(false),
				}},
				{Version: 4, Metadata: changelog.MetadataChange{
					NextSettingsCompression: new(changelog.BoolChange),
					NextSettingsBlockIndex:  new(changelog.BoolChange),
				}},
			},
			want: nil,
		},
		{
			name: "BlockVersion on a regular object does not affect result",
			input: func() []changelog.ChangelogObject {
				o := reg(3)
				o.Metadata.BlockVersion = new(uint64(99))
				return []changelog.ChangelogObject{reg(1), reg(2), o, compact(4, 2)}
			}(),
			want: []uint64{1, 2},
		},
		{
			name: "compaction object carrying extra metadata still works",
			input: func() []changelog.ChangelogObject {
				c := compact(4, 2)
				c.Metadata.Checksum = new("abc")
				c.Metadata.ContentSize = new(uint64(1234))
				c.Metadata.BlockVersion = new(uint64(3))
				c.Metadata.SettingsCompression = new(true)
				return []changelog.ChangelogObject{reg(1), reg(2), reg(3), c}
			}(),
			want: []uint64{1, 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectRemovableChangelogs(tt.input)

			if len(tt.want) == 0 {
				require.Empty(t, got)
				return
			}

			require.Equal(t, tt.want, versions(got))
			// The returned objects must be the original ones, untouched.
			require.Equal(t, tt.input[:len(tt.want)], got)
		})
	}
}

// ---------------------------------------------------------------------------
// behavioural / contract tests
// ---------------------------------------------------------------------------

func TestSelectRemovableChangelogs_ReturnsNilWhenNothingRemovable(t *testing.T) {
	t.Parallel()

	require.Nil(t, selectRemovableChangelogs(nil))
	require.Nil(t, selectRemovableChangelogs([]changelog.ChangelogObject{}))
	require.Nil(t, selectRemovableChangelogs(regs(1, 2, 3)))
	require.Nil(t, selectRemovableChangelogs([]changelog.ChangelogObject{compact(2, 1)}))
}

func TestSelectRemovableChangelogs_DoesNotMutateInput(t *testing.T) {
	t.Parallel()

	input := append(regs(1, 2, 3, 4), compact(5, 3), reg(6))

	snapshot := make([]changelog.ChangelogObject, len(input))
	copy(snapshot, input)
	lowBefore := *input[4].Metadata.LowVersion

	_ = selectRemovableChangelogs(input)

	require.Equal(t, snapshot, input)
	require.Equal(t, lowBefore, *input[4].Metadata.LowVersion)
	require.Len(t, input, 6)
}

func TestSelectRemovableChangelogs_IsIdempotent(t *testing.T) {
	t.Parallel()

	input := append(regs(1, 2, 3, 4), compact(5, 3), reg(6))

	first := selectRemovableChangelogs(input)
	second := selectRemovableChangelogs(input)

	require.Equal(t, first, second)
}

func TestSelectRemovableChangelogs_ResultIsPrefixOfInput(t *testing.T) {
	t.Parallel()

	input := append(regs(1, 2, 3, 4, 5), compact(6, 4), reg(7), compact(8, 3))

	got := selectRemovableChangelogs(input)

	require.NotEmpty(t, got)
	require.LessOrEqual(t, len(got), len(input))
	require.Equal(t, input[:len(got)], got)
}

func TestSelectRemovableChangelogs_ResultStaysSortedAndBounded(t *testing.T) {
	t.Parallel()

	input := append(regs(1, 2, 3, 4, 5, 6), compact(7, 5), reg(8), compact(9, 6))

	got := selectRemovableChangelogs(input)
	require.NotEmpty(t, got)

	for i := 1; i < len(got); i++ {
		require.Less(t, got[i-1].Version, got[i].Version)
	}

	// Every returned version is <= the highest LowVersion.
	var maxLow uint64
	for _, o := range input {
		if o.Metadata.CompactionType != nil && o.Metadata.LowVersion != nil {
			maxLow = max(maxLow, *o.Metadata.LowVersion)
		}
	}
	for _, o := range got {
		require.LessOrEqual(t, o.Version, maxLow)
	}
}

func TestSelectRemovableChangelogs_NothingAfterMaxLowIsReturned(t *testing.T) {
	t.Parallel()

	input := append(regs(1, 2, 3, 4), compact(5, 3), reg(6), reg(7))

	got := selectRemovableChangelogs(input)

	require.Equal(t, []uint64{1, 2, 3}, versions(got))
	for _, o := range got {
		require.NotEqual(t, uint64(4), o.Version, "v4 must survive: it is above LowVersion")
		require.NotEqual(t, uint64(6), o.Version)
		require.NotEqual(t, uint64(7), o.Version)
	}
}

func TestSelectRemovableChangelogs_CompactionChangelogCanBeRemovableItself(t *testing.T) {
	t.Parallel()

	input := []changelog.ChangelogObject{
		reg(1), reg(2), compact(3, 2), reg(4), compact(5, 4),
	}

	got := selectRemovableChangelogs(input)

	require.Equal(t, []uint64{1, 2, 3, 4}, versions(got))
	// v3 is a compaction changelog and is itself removable.
	require.NotNil(t, got[2].Metadata.CompactionType)
}

func TestSelectRemovableChangelogs_LargeInput(t *testing.T) {
	t.Parallel()

	const n = 10_000

	input := make([]changelog.ChangelogObject, 0, n+1)
	for v := range uint64(n) {
		input = append(input, reg(v+1))
	}
	input = append(input, compact(n+1, n/2))

	got := selectRemovableChangelogs(input)

	require.Len(t, got, n/2)
	require.Equal(t, uint64(1), got[0].Version)
	require.Equal(t, uint64(n/2), got[len(got)-1].Version)
}
