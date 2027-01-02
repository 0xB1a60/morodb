package vectorsearch

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

func TestDocument_Distance(t *testing.T) {
	t.Parallel()

	doc := Document{"v": vector.Encode([]float32{3, 4}), "zero": vector.Encode([]float32{0, 0})}
	query := vector.Encode([]float32{3, 0})

	got, ok := doc.Distance("v", jqf.MetricEuclidean, query)
	require.True(t, ok)
	require.Equal(t, jqf.VectorDistance{Dimensions: 2, Distance: 4}, got)

	got, ok = doc.Distance("v", jqf.MetricCosine, query)
	require.True(t, ok)
	require.InDelta(t, 0.4, got.Distance, 1e-6)

	got, ok = doc.Distance("v", jqf.MetricCosine, vector.Encode([]float32{1, 2, 3}))
	require.True(t, ok)
	require.Equal(t, 2, got.Dimensions)
	require.True(t, math.IsNaN(got.Distance))

	got, ok = doc.Distance("zero", jqf.MetricCosine, query)
	require.True(t, ok)
	require.True(t, got.OnlyZeros)
	require.True(t, math.IsNaN(got.Distance))

	got, ok = doc.Distance("zero", jqf.MetricEuclidean, query)
	require.True(t, ok)
	require.Equal(t, 3.0, got.Distance) //nolint:testifylint // it is exact

	_, ok = doc.Distance("missing", jqf.MetricCosine, query)
	require.False(t, ok)
}
