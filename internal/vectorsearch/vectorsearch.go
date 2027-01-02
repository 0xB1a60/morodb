// Package vectorsearch compares the vectors of documents with the query vectors of filters
package vectorsearch

import (
	"log"
	"math"

	"github.com/0xB1a60/morodb/internal/sqlitevec"
	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

// Document has the vectors of one document for a filter
type Document vector.ByPath

// Distance implements [jqf.Vectors]
func (d Document) Distance(path, metric string, query []byte) (jqf.VectorDistance, bool) {
	stored, ok := d[path]
	if !ok {
		return jqf.VectorDistance{}, false
	}

	result := jqf.VectorDistance{
		Dimensions: vector.Dimensions(stored),
		OnlyZeros:  vector.HasOnlyZeros(stored),
		Distance:   math.NaN(),
	}
	if len(stored) != len(query) {
		return result, true
	}

	switch metric {
	case jqf.MetricCosine:
		result.Distance = sqlitevec.Cosine(stored, query)
	case jqf.MetricEuclidean:
		result.Distance = sqlitevec.Euclidean(stored, query)
	default:
		log.Panicf("BUG: metric %s is not supported", metric)
	}
	return result, true
}
