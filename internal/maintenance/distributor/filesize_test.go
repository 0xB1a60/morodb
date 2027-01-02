package distributor

import (
	"database/sql"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
)

// How VACUUM fills the pages is internal to SQLite, so this can fail after an upgrade of SQLite.
// The blocks are still correct then, only their sizes are not
func TestFileSize_MatchesVacuumedBlock(t *testing.T) {
	t.Parallel()

	type row struct {
		keySize   int
		valueSize int
		version   int64
		expiring  bool
		vectors   []vectorSize
	}

	fixed := func(r row) func(*rand.Rand) row {
		return func(*rand.Rand) row { return r }
	}

	cases := map[string]struct {
		count int
		row   func(rnd *rand.Rand) row
	}{
		"empty":           {count: 0, row: fixed(row{})},
		"single":          {count: 1, row: fixed(row{keySize: 10, valueSize: 20, version: 2})},
		"tiny":            {count: 50_000, row: fixed(row{keySize: 10, valueSize: 7, version: 300})},
		"small":           {count: 20_000, row: fixed(row{keySize: 16, valueSize: 300, version: 100_000})},
		"overflow":        {count: 5_000, row: fixed(row{keySize: 16, valueSize: 1_500, version: 100_000})},
		"large":           {count: 100, row: fixed(row{keySize: 16, valueSize: 300_000, version: 100_000})},
		"largest value":   {count: 2, row: fixed(row{keySize: 16, valueSize: 16 << 20, version: 100_000})},
		"largest key":     {count: 500, row: fixed(row{keySize: 10_240, valueSize: 20, version: 100_000})},
		"expiring":        {count: 20_000, row: fixed(row{keySize: 16, valueSize: 100, version: 100_000, expiring: true})},
		"overflow limits": {count: 5_000, row: func(rnd *rand.Rand) row { return row{keySize: 16, valueSize: 960 + rnd.IntN(40), version: 100_000} }},
		// the part kept in the page is the smallest or the largest one
		"local limits":         {count: 5_000, row: func(rnd *rand.Rand) row { return row{keySize: 16, valueSize: 5_060 + rnd.IntN(60), version: 100_000} }},
		"vectors":              {count: 3_000, row: fixed(row{keySize: 16, valueSize: 300, version: 100_000, vectors: []vectorSize{{path: 10, vector: 768 * 4}}})},
		"vectors small":        {count: 20_000, row: fixed(row{keySize: 16, valueSize: 300, version: 100_000, vectors: []vectorSize{{path: 10, vector: 64 * 4}}})},
		"vectors large":        {count: 1_000, row: fixed(row{keySize: 16, valueSize: 300, version: 100_000, vectors: []vectorSize{{path: 10, vector: 4096 * 4}}})},
		"vectors large keys":   {count: 1_000, row: fixed(row{keySize: 2_000, valueSize: 300, version: 100_000, vectors: []vectorSize{{path: 10, vector: 768 * 4}}})},
		"vectors of two sizes": {count: 3_000, row: fixed(row{keySize: 16, valueSize: 300, version: 100_000, vectors: []vectorSize{{path: 1, vector: 1536 * 4}, {path: 20, vector: 384 * 4}}})},
		"mixed": {count: 10_000, row: func(rnd *rand.Rand) row {
			return row{
				keySize:   10 + rnd.IntN(200),
				valueSize: 2 + int(math.Exp(rnd.Float64()*10)),
				version:   rnd.Int64N(1 << (1 + rnd.IntN(50))),
				expiring:  rnd.IntN(3) == 0,
			}
		}},
	}

	for name, tCase := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			filePath := filepath.Join(t.TempDir(), "name.block")
			wb, err := writeblock.Load(t.Context(), noop.NewTracerProvider().Tracer(""), filePath, nil)
			require.NoError(t, err)
			t.Cleanup(func() { wb.CloseDB(t.Context()) })

			db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).Build())
			require.NoError(t, err)
			tx, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)

			var size fileSize
			rnd := rand.New(rand.NewPCG(1, 2))
			for i := range tCase.count {
				r := tCase.row(rnd)

				var expiresAt *string
				rs := rowSize{key: r.keySize, value: r.valueSize, version: integerSize(r.version), vectors: r.vectors}
				if r.expiring {
					expiresAt = new("1800000000")
					rs.expiresAt = len(*expiresAt)
				}
				size.add(rs)

				// the number is first, so the rows are added in key order
				key := fmt.Sprintf("%-*s", r.keySize, fmt.Sprintf("%08d", i))
				_, err = tx.ExecContext(t.Context(), "INSERT INTO kvs (key, value, version, expires_at) VALUES (?, zeroblob(?), ?, ?)",
					key, r.valueSize, r.version, expiresAt)
				require.NoError(t, err)
				for j, v := range r.vectors {
					_, err = tx.ExecContext(t.Context(), "INSERT INTO vectors (path, key, vector) VALUES (?, ?, zeroblob(?))",
						strings.Repeat(string(rune('a'+j)), v.path), key, v.vector)
					require.NoError(t, err)
				}
			}
			require.NoError(t, tx.Commit())
			require.NoError(t, db.Close())
			require.NoError(t, wb.Close(t.Context(), true))

			stat, err := os.Stat(filePath)
			require.NoError(t, err)
			if tCase.count == 0 {
				// an empty table or index still has a page, such a block is not kept
				require.EqualValues(t, 5*pageSize, stat.Size())
				return
			}
			if strings.HasPrefix(name, "vectors") {
				// the parent pages are not calculated
				require.InEpsilon(t, stat.Size(), size.bytes(), 0.01)
				return
			}
			if name == "mixed" {
				require.InEpsilon(t, stat.Size(), size.bytes(), 0.001)
				return
			}
			require.Equal(t, stat.Size(), size.bytes())
		})
	}
}

func TestIntegerSize(t *testing.T) {
	t.Parallel()

	for value, want := range map[int64]int{
		0: 0, 1: 0, 2: 1, 127: 1, 128: 2, 32_767: 2, 32_768: 3, 8_388_607: 3, 8_388_608: 4,
		1<<31 - 1: 4, 1 << 31: 6, 1<<47 - 1: 6, 1 << 47: 8, math.MaxInt64: 8,
	} {
		require.Equal(t, want, integerSize(value), value)
	}
}
