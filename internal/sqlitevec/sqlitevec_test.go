package sqlitevec

import (
	"database/sql"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/vector"
)

func TestDistance(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		a, b              []float32
		cosine, euclidean float64
	}{
		"same":           {[]float32{1, 2, 3}, []float32{1, 2, 3}, 0, 0},
		"same direction": {[]float32{1, 0}, []float32{3, 0}, 0, 2},
		"unrelated":      {[]float32{3, 0}, []float32{0, 4}, 1, 5},
		"opposite":       {[]float32{1, 1}, []float32{-1, -1}, 2, 2 * math.Sqrt2},
		"one number":     {[]float32{2}, []float32{-1}, 2, 3},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a, b := vector.Encode(tt.a), vector.Encode(tt.b)
			require.InDelta(t, tt.cosine, Cosine(a, b), 1e-6)
			require.InDelta(t, tt.euclidean, Euclidean(a, b), 1e-6)
		})
	}
}

func TestDistance_OnlyZeros(t *testing.T) {
	t.Parallel()

	zeros, other := vector.Encode([]float32{0, 0}), vector.Encode([]float32{3, 4})
	require.True(t, math.IsNaN(Cosine(zeros, other)))
	require.InDelta(t, 5, Euclidean(zeros, other), 1e-6)
}

// a list compares in SQL and everything else in Go, so they must agree on every bit
func TestDistance_SameInSQL(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	random := rand.New(rand.NewPCG(1, 2))
	for _, dimensions := range []int{1, 2, 3, 15, 16, 17, 64, 384, 768, 1000, vector.MaxDimensions} {
		numbers := func() []byte {
			values := make([]float32, dimensions)
			for i := range values {
				values[i] = float32(random.NormFloat64())
			}
			return vector.Encode(values)
		}
		a, b := numbers(), numbers()

		var cosine, euclidean float64
		require.NoError(t, db.QueryRowContext(t.Context(),
			"SELECT vec_distance_cosine(?1, ?2), vec_distance_L2(?1, ?2)", a, b).Scan(&cosine, &euclidean))
		require.Equal(t, math.Float64bits(cosine), math.Float64bits(Cosine(a, b)), dimensions)
		require.Equal(t, math.Float64bits(euclidean), math.Float64bits(Euclidean(a, b)), dimensions)
	}
}

func TestDistance_DifferentLengthPanics(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() { Cosine(make([]byte, 8), make([]byte, 12)) })
	require.Panics(t, func() { Euclidean(nil, nil) })
}
