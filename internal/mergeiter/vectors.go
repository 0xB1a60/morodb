package mergeiter

import (
	"database/sql"
	"log"
	"strings"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/vectorsearch"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

// rowVectors are the vectors of the row that a cursor is on, valid only until it is advanced or closed
type rowVectors struct {
	paths []string
	raw   []sql.RawBytes
}

func newRowVectors(paths []string) rowVectors {
	return rowVectors{paths: paths, raw: make([]sql.RawBytes, len(paths))}
}

// scanArgs are for the columns of vectorColumns, after the ones of the document
func (v rowVectors) scanArgs(document ...any) []any {
	for i := range v.raw {
		document = append(document, &v.raw[i])
	}
	return document
}

func (v rowVectors) document() vectorsearch.Document {
	if len(v.paths) == 0 {
		return nil
	}

	document := make(vectorsearch.Document, len(v.paths))
	for i, path := range v.paths {
		if v.raw[i] != nil {
			document[path] = v.raw[i]
		}
	}
	return document
}

// vectorColumns returns a column for the vector of each path, where is what connects it to the row of the document
func vectorColumns(paths []string, where string) (string, []any) {
	columns := strings.Repeat(", (SELECT v.vector FROM vectors v WHERE "+where+" AND v.path = ?)", len(paths))
	return columns, lo.ToAnySlice(paths)
}

// candidatesQuery returns a query for the keys of a block, in their order, that have a vector within a limit of at least
// one of the conditions. Only one limit of each is checked, so the filter still has to be applied to the documents
func candidatesQuery(conditions []jqf.VectorCondition, startKey *string) (string, []any) {
	var args []any
	queries := lo.Map(conditions, func(condition jqf.VectorCondition, _ int) string {
		q := "SELECT key FROM vectors WHERE path = ?"
		args = append(args, condition.Path)
		if startKey != nil {
			q += " AND key > ?"
			args = append(args, *startKey)
		}

		// the last one is the upper limit when there are two, which leaves fewer documents
		limit := condition.Limits[len(condition.Limits)-1]
		args = append(args, len(condition.Query), condition.Query, limit.Distance)
		return q + " AND CASE WHEN length(vector) = ? THEN " + distanceFunction(condition.Metric) + "(vector, ?) " + limit.Operator + " ? END"
	})
	return strings.Join(queries, " UNION ") + " ORDER BY key", args
}

func distanceFunction(metric string) string {
	switch metric {
	case jqf.MetricCosine:
		return "vec_distance_cosine"
	case jqf.MetricEuclidean:
		return "vec_distance_L2"
	}
	log.Panicf("BUG: metric %s is not supported", metric)
	return ""
}
