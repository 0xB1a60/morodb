package writeblock

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dustinkirkland/golang-petname"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/maintenance/mergelog"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
)

//go:embed table.sql
var tableSQL string

//go:embed add.sql
var addSQL string

//go:embed add_all.sql
var addAllSQL string

//go:embed move.sql
var moveSQL string

type Block struct {
	tracer trace.Tracer

	db *sql.DB

	path string
	name string

	previousBlockFile *storage.BlockFile
}

func Load(ctx context.Context, tracer trace.Tracer, filePath string, previousBlockFile *storage.BlockFile) (*Block, error) {
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).Write().Build())
	if err != nil {
		return nil, fmt.Errorf("opening block %s: %w", filePath, err)
	}

	// single writer only
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := extendedsqlite.Pragmas().Build()
	if _, err := db.ExecContext(ctx, pragmas); err != nil {
		return nil, errors.Join(fmt.Errorf("applying pragmas(%s): %w", pragmas, err), db.Close())
	}

	if _, err := db.ExecContext(ctx, tableSQL); err != nil {
		return nil, errors.Join(fmt.Errorf("executing query while opening block: %w", err), db.Close())
	}

	return &Block{
		tracer:            tracer,
		previousBlockFile: previousBlockFile,
		db:                db,
		path:              filePath,
		name:              strings.TrimSuffix(filepath.Base(filePath), block.FileExtension),
	}, nil
}

func (wb *Block) Name() string {
	return wb.name
}

func (wb *Block) Path() string {
	return wb.path
}

func (wb *Block) Previous() *storage.BlockFile {
	return wb.previousBlockFile
}

// Add takes the changes of the keyspace for the keys the block already holds out of the merge log
func (wb *Block) Add(ctx context.Context, keyspace string, ml *mergelog.MergeLog) error {
	_, err := wb.db.ExecContext(ctx, extendedsqlite.ExecuteFromAttachedDatabase(ml.Path(), addSQL), keyspaceArgs(addSQL, keyspace)...)
	return err
}

// AddAll takes every change of the keyspace left in the merge log
func (wb *Block) AddAll(ctx context.Context, keyspace string, ml *mergelog.MergeLog) error {
	_, err := wb.db.ExecContext(ctx, extendedsqlite.ExecuteFromAttachedDatabase(ml.Path(), addAllSQL), keyspaceArgs(addAllSQL, keyspace)...)
	return err
}

// keyspaceArgs returns the keyspace for every parameter of the statements, which have no other parameters
func keyspaceArgs(query, keyspace string) []any {
	return slices.Repeat([]any{keyspace}, strings.Count(query, "?"))
}

// MoveFrom moves the keys the distributor assigned from the old location (the from block) to the new location (this block)
func (wb *Block) MoveFrom(ctx context.Context, distributorPath string, from *Block, oldLocation int, newLocation int) error {
	_, err := wb.db.ExecContext(ctx, fmt.Sprintf(moveSQL,
		extendedsqlite.FileURI(distributorPath), extendedsqlite.FileURI(from.path)), oldLocation, newLocation)
	return err
}

func (wb *Block) SetCompression(ctx context.Context, enabled bool) error {
	if enabled {
		return wb.enableCompression(ctx)
	}
	return wb.disableCompression(ctx)
}

func (wb *Block) Unchanged(low string, high string, keyCount uint64, touched bool) (bool, error) {
	if wb.previousBlockFile == nil || touched {
		return false, nil
	}

	if wb.previousBlockFile.Low != low || wb.previousBlockFile.High != high || wb.previousBlockFile.Count != keyCount {
		return false, nil
	}

	fileChecksum, err := checksum.Generate(wb.path)
	if err != nil {
		return false, fmt.Errorf("generating checksum: %w", err)
	}
	return wb.previousBlockFile.Checksum == *fileChecksum, nil
}

func (wb *Block) LowHighKeys(ctx context.Context) (*string, *string, error) {
	row := wb.db.QueryRowContext(ctx, `SELECT MIN(key) AS low, MAX(key) AS high FROM kvs`)

	var firstKey string
	var lastKey string
	if err := row.Scan(&firstKey, &lastKey); err != nil {
		return nil, nil, err
	}
	return &firstKey, &lastKey, nil
}

// CountKeys returns the count of all keys and of the keys with an expiration set
func (wb *Block) CountKeys(ctx context.Context) (uint64, uint64, error) {
	row := wb.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(expires_at) FROM kvs`)

	var count uint64
	var expiringCount uint64
	if err := row.Scan(&count, &expiringCount); err != nil {
		return 0, 0, fmt.Errorf("scanning kv for empty keyspace: %w", err)
	}

	return count, expiringCount, nil
}

// Close checks the integrity of the block before closing it
func (wb *Block) Close(ctx context.Context, vacuum bool) error {
	if vacuum {
		if _, err := wb.db.ExecContext(ctx, `VACUUM`); err != nil {
			return fmt.Errorf("vacuuming block: %w", err)
		}
	}

	var integrityStatus string
	err := wb.db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").
		Scan(&integrityStatus)
	if err != nil {
		return fmt.Errorf("checking integrity_check: %w", err)
	}

	if integrityStatus != extendedsqlite.IntegrityCheckOk {
		return fmt.Errorf("integrity_check failed: %s", integrityStatus)
	}

	if err := wb.db.Close(); err != nil {
		return fmt.Errorf("closing block: %w", err)
	}
	return nil
}

// CloseDB closes the block without any checks, for a block which is thrown away. Closing it again does nothing
func (wb *Block) CloseDB(ctx context.Context) {
	if err := wb.db.Close(); err != nil {
		slog.ErrorContext(ctx, "err closing db",
			"err", err)
	}
}

// RemoveExpired removes the expired keys one row at a time, rather than all at once, to avoid consuming excessive memory
func (wb *Block) RemoveExpired(ctx context.Context, expiredBefore time.Time) error {
	ctx, span := wb.tracer.Start(ctx, "RemoveExpiredBlock")
	defer span.End()

	// prepared once, as they run for every expiring row
	nextStmt, err := wb.db.PrepareContext(ctx, "SELECT key, expires_at FROM kvs WHERE key > ? AND expires_at IS NOT NULL ORDER BY key LIMIT 1")
	if err != nil {
		return fmt.Errorf("preparing next statement: %w", err)
	}
	defer func() {
		if closeErr := nextStmt.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing next statement",
				"err", closeErr)
		}
	}()

	deleteVectorsStmt, err := wb.db.PrepareContext(ctx, `DELETE FROM vectors WHERE key = ?`)
	if err != nil {
		return fmt.Errorf("preparing delete vectors statement: %w", err)
	}
	defer func() {
		if closeErr := deleteVectorsStmt.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing delete vectors statement",
				"err", closeErr)
		}
	}()

	deleteStmt, err := wb.db.PrepareContext(ctx, `DELETE FROM kvs WHERE key = ?`)
	if err != nil {
		return fmt.Errorf("preparing delete statement: %w", err)
	}
	defer func() {
		if err := deleteStmt.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing delete statement",
				"err", err)
		}
	}()

	var lastKey *string
	for {
		var row *sql.Row
		if lastKey != nil {
			row = nextStmt.QueryRowContext(ctx, *lastKey)
		} else {
			row = wb.db.QueryRowContext(ctx, "SELECT key, expires_at FROM kvs WHERE expires_at IS NOT NULL ORDER BY key LIMIT 1")
		}

		var key string
		var expiresAt string
		if err := row.Scan(&key, &expiresAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("querying: %w", err)
		}
		lastKey = &key

		if !expiredBefore.After(expiremarker.ResolveTime(expiresAt)) {
			continue
		}

		if _, err := deleteVectorsStmt.ExecContext(ctx, key); err != nil {
			return fmt.Errorf("removing vectors of expired key(%s): %w", key, err)
		}

		if _, err := deleteStmt.ExecContext(ctx, key); err != nil {
			return fmt.Errorf("removing expired key(%s): %w", key, err)
		}
	}
}

func NewName(taken *primitive.SyncMap[string, struct{}]) string {
	for {
		generated := petname.Generate(3, "_")
		if _, exists := taken.LoadOrStore(generated, struct{}{}); exists {
			continue
		}
		return generated
	}
}

func Compare(x, y *Block) int {
	a, b := x.previousBlockFile, y.previousBlockFile

	// push nils to the end (swap the signs to push them first)
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}

	if c := cmp.Compare(a.Low, b.Low); c != 0 {
		return c
	}
	return cmp.Compare(a.High, b.High)
}
