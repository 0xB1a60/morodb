package block

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/FastFilter/xorfilter"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/compression"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/vector"
)

const selectKVsQuery = "SELECT key, value, version, expires_at FROM kvs"

type KV struct {
	Key   string
	Value []byte

	Version   uint64
	ExpiresAt *string
}

type KeyVersioned struct {
	Key       string
	Version   uint64
	ExpiresAt *string
}

type ReadBlock struct {
	files *blockFiles

	binaryFilter *xorfilter.BinaryFuse[uint16]

	markRead func()
	loadDB   func(context.Context) (*dbHandle, error)

	Low  string
	High string
}

func (c *Client) loadReadBlock(files *blockFiles, blockFile storage.BlockFile, version uint64, blockIndex bool) (*ReadBlock, error) {
	basePath := c.vfsClient.Resolve(BasePath(blockFile.KeyspacePath, blockFile.Name))
	onLoaded := func(loaded bool) {
		c.metrics.setLoaded(blockFile.Keyspace, blockFile.Name, version, loaded)
	}

	var binaryFilter *xorfilter.BinaryFuse[uint16]
	if blockIndex {
		f, err := os.Open(basePath + IndexFileExtension)
		if err != nil {
			return nil, fmt.Errorf("opening file: %w", err)
		}

		binaryFilter, err = xorfilter.LoadBinaryFuse[uint16](f)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("loading binary fuse filter: %w", err), f.Close())
		}

		if err = f.Close(); err != nil {
			return nil, fmt.Errorf("closing file: %w", err)
		}
	}

	return &ReadBlock{
		files:        files,
		binaryFilter: binaryFilter,
		markRead: func() {
			c.metrics.markRead(version, blockFile.Name)
		},
		loadDB: func(ctx context.Context) (*dbHandle, error) {
			filePath := basePath + FileExtension

			return c.onDemandLoader.Get(filePath, func() (*dbHandle, error) {
				db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).ReadOnly().Build())
				if err != nil {
					return nil, fmt.Errorf("opening %s: %w", filePath, err)
				}

				// nice buffer for when burst reads come
				db.SetMaxIdleConns(20)
				db.SetConnMaxLifetime(0)

				pragmas := extendedsqlite.Pragmas().Build()
				if _, err = db.ExecContext(ctx, pragmas); err != nil {
					return nil, errors.Join(fmt.Errorf("applying pragmas(%s): %w", pragmas, err), db.Close())
				}

				getOneStmt, err := db.PrepareContext(ctx, selectKVsQuery+" WHERE key = ?")
				if err != nil {
					return nil, errors.Join(fmt.Errorf("preparing get one statement: %w", err), db.Close())
				}

				return &dbHandle{
					db:         db,
					getOneStmt: getOneStmt,
					onLoaded:   onLoaded,
				}, nil
			})
		},
		Low:  blockFile.Low,
		High: blockFile.High,
	}, nil
}

func (rb *ReadBlock) Get(ctx context.Context, keys []string) ([]KV, error) {
	rb.markRead()

	handle, release, err := rb.openDB(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	var rows *sql.Rows
	if len(keys) == 1 {
		rows, err = handle.getOneStmt.QueryContext(ctx, keys[0])
	} else {
		query, args := whereKeyIn(selectKVsQuery, keys)
		rows, err = handle.db.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, fmt.Errorf("querying: %w", err)
	}

	result := make([]KV, 0, len(keys))
	var value sql.RawBytes
	for rows.Next() {
		var expiresAt sql.NullString

		var kv KV
		if err = rows.Scan(&kv.Key, &value, &kv.Version, &expiresAt); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning: %w", err), rows.Close())
		}

		if expiresAt.Valid {
			kv.ExpiresAt = &expiresAt.String
		}

		if compression.IsCompressed(value) {
			val, decompressErr := compression.Decompress(value)
			if decompressErr != nil {
				return nil, errors.Join(fmt.Errorf("decompressing value of key %s: %w", kv.Key, decompressErr), rows.Close())
			}
			kv.Value = val.B
		} else {
			kv.Value = append([]byte(nil), value...)
		}

		result = append(result, kv)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating: %w", err)
	}

	if err = rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}

	return result, nil
}

// GetVectors returns the vectors of the documents that have any, by their key
func (rb *ReadBlock) GetVectors(ctx context.Context, keys []string) (map[string]vector.ByPath, error) {
	rb.markRead()

	db, release, err := rb.DB(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	query, args := whereKeyIn("SELECT key, path, vector FROM vectors", keys)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying vectors: %w", err)
	}

	result := make(map[string]vector.ByPath)
	for rows.Next() {
		var key, path string
		var encoded []byte
		if err = rows.Scan(&key, &path, &encoded); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning vectors: %w", err), rows.Close())
		}
		if result[key] == nil {
			result[key] = make(vector.ByPath)
		}
		result[key][path] = encoded
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating vectors: %w", err)
	}

	if err = rows.Close(); err != nil {
		return nil, fmt.Errorf("closing vector rows: %w", err)
	}
	return result, nil
}

func (rb *ReadBlock) Exist(ctx context.Context, keys []string) ([]KeyVersioned, error) {
	rb.markRead()

	query, args := whereKeyIn("SELECT key, version, expires_at FROM kvs", keys)

	db, release, err := rb.DB(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying exists: %w", err)
	}

	result := make([]KeyVersioned, 0, len(keys))
	for rows.Next() {
		var k KeyVersioned

		var expiresAt sql.NullString

		if err := rows.Scan(&k.Key, &k.Version, &expiresAt); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning exists: %w", err), rows.Close())
		}

		if expiresAt.Valid {
			k.ExpiresAt = &expiresAt.String
		}

		result = append(result, k)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating exists: %w", err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("closing exists rows: %w", err)
	}

	return result, nil
}

// whereKeyIn appends a filter on the keys to the query and returns the query with its arguments
func whereKeyIn(query string, keys []string) (string, []any) {
	return query + " WHERE key IN (?" + strings.Repeat(",?", len(keys)-1) + ")", lo.ToAnySlice(keys)
}

func (rb *ReadBlock) DB(ctx context.Context) (*sql.DB, func(), error) {
	handle, release, err := rb.openDB(ctx)
	if err != nil {
		return nil, nil, err
	}
	return handle.db, release, nil
}

// openDB loads and opens the database, the loader can evict the handle before it is opened
// (more blocks opened than allowed), then it is loaded again
func (rb *ReadBlock) openDB(ctx context.Context) (*dbHandle, func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		handle, err := rb.loadDB(ctx)
		if err != nil {
			return nil, nil, err
		}

		if release, ok := handle.tryOpen(); ok {
			return handle, release, nil
		}
	}
}

func (rb *ReadBlock) MarkRead() {
	rb.markRead()
}
