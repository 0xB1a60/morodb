package mergeiter

import (
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

func queryPlan(t *testing.T, db *sql.DB, q string, args []any) string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q, args...)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()

	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		steps = append(steps, detail)
	}
	require.NoError(t, rows.Err())
	return strings.Join(steps, "\n")
}

func requiredVectors(t *testing.T, expr string) []jqf.VectorCondition {
	t.Helper()

	filter, err := jqf.Parse(expr)
	require.NoError(t, err)
	compiled := jqf.Compile(*filter)
	return compiled.RequiredVectors()
}

// a list must not read all documents or vectors before it returns the first one, which a sort would need
func TestBlockQuery_ReadsInOrder(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	tables, err := os.ReadFile("../maintenance/writeblock/table.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), string(tables))
	require.NoError(t, err)

	one := requiredVectors(t, `v cosine(> 0.1, < 0.3) [1, 2]`)
	two := requiredVectors(t, `v cosine(< 0.3) [1, 2] OR w euclidean(< 0.3) [1, 2]`)
	require.Len(t, one, 1)
	require.Len(t, two, 2)

	for _, startKey := range []*string{nil, new("a")} {
		for _, opts := range []Options{
			{},
			{VectorPaths: []string{"v", "w"}},
			{VectorPaths: []string{"v"}, RequiredVectors: one},
			{VectorPaths: []string{"v", "w"}, RequiredVectors: two},
		} {
			opts.StartKey = startKey
			q, args := blockQuery(opts)
			plan := queryPlan(t, db, q, args)
			require.NotContains(t, plan, "TEMP B-TREE", q)
			if len(opts.RequiredVectors) != 0 {
				require.NotContains(t, plan, "SCAN kvs", q)
				require.NotContains(t, plan, "SCAN k\n", q)
				require.Contains(t, plan, "(path=?", q)
			}
		}
	}
}
