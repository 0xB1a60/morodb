package blockidx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"

	"github.com/FastFilter/xorfilter"
	"github.com/cespare/xxhash/v2"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/maintenance/membudget"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/vfs"
)

// buildCostPerKey is the memory for building a filter: up to 10 bytes for the hash of the key, as the slice of the
// hashes grows by a quarter, and 26 for the filter and what xorfilter needs to build it
const buildCostPerKey = 36

// Builder builds the indexes of the blocks of a keyspace: a filter of the hashes of the keys of a block,
// written next to the block and uploaded with it
type Builder struct {
	objectStorageClient objectstorage.Client
	vfsClient           vfs.Client
	budget              *membudget.Budget

	tracer trace.Tracer

	keyspace string

	// dir holds the blocks, relative to the vfs
	dir string
}

func New(tracer trace.Tracer, vfsClient vfs.Client, objectStorageClient objectstorage.Client, budget *membudget.Budget,
	keyspace string, dir string) *Builder {
	return &Builder{
		objectStorageClient: objectStorageClient,
		vfsClient:           vfsClient,
		budget:              budget,
		tracer:              tracer,
		keyspace:            keyspace,
		dir:                 dir,
	}
}

func (b *Builder) BuildUpload(ctx context.Context, name string, keyCount uint64) (*string, error) {
	var indexChecksum *string
	err := b.budget.Do(ctx, int64(keyCount)*buildCostPerKey, func() error {
		var buildErr error
		indexChecksum, buildErr = b.build(ctx, name)
		return buildErr
	})
	if err != nil {
		return nil, fmt.Errorf("building block idx (%s/%s): %w", b.keyspace, name, err)
	}

	if err := b.upload(ctx, name, *indexChecksum); err != nil {
		return nil, err
	}
	return indexChecksum, nil
}

func (b *Builder) build(ctx context.Context, name string) (*string, error) {
	ctx, span := b.tracer.Start(ctx, "BuildBlockIndex",
		trace.WithAttributes(attribute.String("keyspace", b.keyspace),
			attribute.String("name", name)))
	defer span.End()

	baseFilePath := b.vfsClient.Resolve(b.dir, name)
	filePath := baseFilePath + block.FileExtension

	keys, err := readKeyHashes(ctx, filePath)
	if err != nil {
		return nil, err
	}

	filter, err := xorfilter.NewBinaryFuse[uint16](keys)
	if err != nil {
		return nil, fmt.Errorf("building filter: %w", err)
	}

	indexFilePath := baseFilePath + block.IndexFileExtension
	f, err := os.Create(indexFilePath)
	if err != nil {
		return nil, err
	}

	if err = filter.Save(f); err != nil {
		return nil, errors.Join(fmt.Errorf("saving file: %w", err), f.Close())
	}

	if err = f.Close(); err != nil {
		return nil, fmt.Errorf("closing file: %w", err)
	}

	fileChecksum, err := checksum.Generate(indexFilePath)
	if err != nil {
		return nil, fmt.Errorf("generating checksum (%s): %w", indexFilePath, err)
	}

	return fileChecksum, nil
}

func readKeyHashes(ctx context.Context, filePath string) ([]uint64, error) {
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).ReadOnly().Build())
	if err != nil {
		return nil, fmt.Errorf("opening block %s: %w", filePath, err)
	}

	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			// the error is not fatal as we are only reading
			slog.ErrorContext(ctx, "err closing block",
				"err", closeErr)
		}
	}()

	rows, err := db.QueryContext(ctx, "SELECT key FROM kvs")
	if err != nil {
		return nil, fmt.Errorf("querying versioned log: %w", err)
	}

	keys := make([]uint64, 0)
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning block keys: %w", err), rows.Close())
		}
		keys = append(keys, xxhash.Sum64String(key))
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating log: %w", err)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}
	return keys, nil
}

func (b *Builder) upload(ctx context.Context, name string, indexChecksum string) error {
	blockIdxPath := path.Join(b.dir, name) + block.IndexFileExtension

	stat, err := b.vfsClient.Stat(blockIdxPath)
	if err != nil {
		return fmt.Errorf("getting stat for file %s: %w", blockIdxPath, err)
	}

	reader, err := b.vfsClient.Reader(blockIdxPath)
	if err != nil {
		return fmt.Errorf("opening reader for block %s: %w", name, err)
	}

	err = b.budget.Do(ctx, membudget.UploadCost(stat.Size()), func() error {
		return b.objectStorageClient.PutObject(ctx, block.BasePath(block.KeyspaceDir(b.keyspace), name)+block.IndexFileExtension,
			reader, uint64(stat.Size()), objectstorage.PutObjectOptions{
				UseMultipart: true,
				UserMetadata: map[string]string{
					"checksum": indexChecksum,
				},
				ContentType: "application/octet-stream",
			})
	})
	if err != nil {
		return fmt.Errorf("uploading block: %w", err)
	}

	if err = reader.Close(); err != nil {
		return fmt.Errorf("closing reader for block index (%s): %w", name, err)
	}
	return nil
}
