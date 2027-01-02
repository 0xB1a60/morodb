package distributor

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"log"
	"log/slog"
	"path"
	"runtime"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/extendedsqlite"
	"github.com/0xB1a60/morodb/internal/maintenance/blockidx"
	"github.com/0xB1a60/morodb/internal/maintenance/membudget"
	"github.com/0xB1a60/morodb/internal/maintenance/writeblock"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/slicegroup"
	"github.com/0xB1a60/morodb/internal/vfs"
)

//go:embed tables.sql
var tablesSQL string

//go:embed add_current.sql
var addCurrentSQL string

type Config struct {
	ObjectStorageClient objectstorage.Client
	VFSClient           vfs.Client
	Budget              *membudget.Budget

	Tracer trace.Tracer

	// Dir is the compaction directory, relative to the vfs
	Dir string

	Keyspace   string
	BlockIndex bool
	BlockSize  int64

	TakenBlockNames *primitive.SyncMap[string, struct{}]
}

// largeRowVersionSize is the size used for the versions of large rows, which are not read: 3 bytes are up to 8 million
const largeRowVersionSize = 3

// Distributor spreads the keys of a keyspace over its blocks, so every block file is about the configured block size:
// each block is a location, the keys are assigned to new locations in key order and moved between the blocks,
// then every block is dropped (emptied), kept (unchanged) or uploaded (new)
type Distributor struct {
	cfg Config

	// dir is the keyspace directory in the compaction directory, relative to the vfs
	dir string

	index *blockidx.Builder

	// blocks by location, the existing blocks take the locations from 1
	blocks map[int]*writeblock.Block

	// locations which keys were moved from or to
	touched map[int]struct{}
}

func New(cfg Config, blocks []*writeblock.Block) *Distributor {
	byLocation := make(map[int]*writeblock.Block, len(blocks))
	for i, wb := range blocks {
		byLocation[i+1] = wb
	}

	dir := path.Join(cfg.Dir, block.KeyspaceDir(cfg.Keyspace))

	return &Distributor{
		cfg:     cfg,
		dir:     dir,
		index:   blockidx.New(cfg.Tracer, cfg.VFSClient, cfg.ObjectStorageClient, cfg.Budget, cfg.Keyspace, dir),
		blocks:  byLocation,
		touched: map[int]struct{}{},
	}
}

func (d *Distributor) Run(ctx context.Context) ([]storage.BlockFile, error) {
	ctx, span := d.cfg.Tracer.Start(ctx, "BuildDistributor",
		trace.WithAttributes(attribute.String("keyspace", d.cfg.Keyspace)))
	defer span.End()

	// finish closes every block, this is for the ones left open by an error
	defer func() {
		for _, wb := range d.blocks {
			wb.CloseDB(ctx)
		}
	}()

	if err := d.redistribute(ctx); err != nil {
		return nil, err
	}
	return d.finish(ctx)
}

// redistribute moves the keys between the blocks, using a temporary database which holds where every key is and goes
func (d *Distributor) redistribute(ctx context.Context) error {
	if err := d.cfg.VFSClient.Mkdir(d.dir); err != nil {
		return err
	}

	const fileName = "distributor.db"
	filePath := d.cfg.VFSClient.Resolve(d.dir, fileName)
	db, err := sql.Open("sqlite3", extendedsqlite.ConnectionParameters(filePath).Build())
	if err != nil {
		return fmt.Errorf("opening distributor %s: %w", filePath, err)
	}

	if err = d.plan(ctx, db, filePath); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			slog.ErrorContext(ctx, "err closing distributor",
				"err", closeErr)
		}
		return err
	}

	if err = db.Close(); err != nil {
		return fmt.Errorf("closing database: %w", err)
	}

	if err = d.cfg.VFSClient.Remove(path.Join(d.dir, fileName)); err != nil {
		return fmt.Errorf("removing distributor.db: %w", err)
	}
	return nil
}

func (d *Distributor) plan(ctx context.Context, db *sql.DB, filePath string) error {
	if _, err := db.ExecContext(ctx, tablesSQL); err != nil {
		return fmt.Errorf("creating future_distribution: %w", err)
	}

	addCurrent := fmt.Sprintf(addCurrentSQL, maxLocalPayload)
	for location, wb := range d.blocks {
		_, err := db.ExecContext(ctx, extendedsqlite.ExecuteFromAttachedDatabase(wb.Path(), addCurrent), location)
		if err != nil {
			return fmt.Errorf("adding to current_distribution block (%s): %w", wb.Name(), err)
		}
	}

	starts, err := d.split(ctx, db)
	if err != nil {
		return err
	}

	if err = addFuture(ctx, db, starts); err != nil {
		return err
	}

	moves, err := d.loadMoves(ctx, db)
	if err != nil {
		return err
	}

	if err := d.openNewBlocks(ctx, moves); err != nil {
		return err
	}

	for newLocation, oldLocations := range moves {
		for _, oldLocation := range oldLocations {
			if oldLocation == newLocation {
				continue
			}

			d.touched[oldLocation] = struct{}{}
			d.touched[newLocation] = struct{}{}

			if err := d.blocks[newLocation].MoveFrom(ctx, filePath, d.blocks[oldLocation], oldLocation, newLocation); err != nil {
				return fmt.Errorf("adding to distribution (%d): %w", newLocation, err)
			}
		}
	}
	return nil
}

// split returns the first key of every new block except the first one
func (d *Distributor) split(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT key, value_size, version, expires_at_size, vectors FROM current_distribution ORDER BY key")
	if err != nil {
		return nil, fmt.Errorf("listing current_distribution: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing rows",
				"err", err)
		}
	}()

	s := newSplitter(d.cfg.BlockSize)

	// this runs for every key, so only the driver allocates per row: the variables are reused, the key is not copied,
	// and an int64 is scanned as it is, while any other integer type is converted through a string
	var key sql.RawBytes
	var valueSize, expiresAtSize int64
	var version sql.NullInt64
	var vectors sql.RawBytes
	dest := []any{&key, &valueSize, &version, &expiresAtSize, &vectors}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scanning current_distribution: %w", err)
		}

		versionSize := largeRowVersionSize
		if version.Valid {
			versionSize = integerSize(version.Int64)
		}
		s.add(key, rowSize{
			key:       len(key),
			value:     int(valueSize),
			version:   versionSize,
			expiresAt: int(expiresAtSize),
			vectors:   parseVectorSizes(primitive.BytesToString(vectors)),
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating current_distribution: %w", err)
	}
	return s.finish(), nil
}

// parseVectorSizes reads the vectors column of current_distribution
func parseVectorSizes(text string) []vectorSize {
	if text == "" {
		return nil
	}

	var sizes []vectorSize
	for item := range strings.SplitSeq(text, ",") {
		pathLength, vectorLength, ok := strings.Cut(item, ":")
		if !ok {
			log.Panicf("BUG: invalid sizes of vectors: %q", text)
		}
		sizes = append(sizes, vectorSize{
			path:   int(primitive.MustUint64(pathLength)),
			vector: int(primitive.MustUint64(vectorLength)),
		})
	}
	return sizes
}

// addFuture assigns every key to its new location, the new locations are in key order from 1
func addFuture(ctx context.Context, db *sql.DB, starts []string) error {
	low := ""
	for i := range len(starts) + 1 {
		query := `INSERT INTO future_distribution (key, old_location, new_location)
SELECT key, location, ?
FROM current_distribution
WHERE key >= ?`
		args := []any{i + 1, low}

		// the last block has no end
		if i < len(starts) {
			query += " AND key < ?"
			args = append(args, starts[i])
			low = starts[i]
		}

		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("adding to future_distribution (%d): %w", i+1, err)
		}
	}
	return nil
}

// loadMoves returns the old locations of the keys of every new location
func (d *Distributor) loadMoves(ctx context.Context, db *sql.DB) (map[int][]int, error) {
	rows, err := db.QueryContext(ctx, `SELECT
  new_location,
  old_location
FROM future_distribution
GROUP BY new_location, old_location;`)
	if err != nil {
		return nil, fmt.Errorf("listing future_distribution: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			slog.ErrorContext(ctx, "err closing rows",
				"err", err)
		}
	}()

	moves := make(map[int][]int)
	for rows.Next() {
		var newLocation int
		var oldLocation int
		if err := rows.Scan(&newLocation, &oldLocation); err != nil {
			return nil, fmt.Errorf("scanning future_distribution: %w", err)
		}
		moves[newLocation] = append(moves[newLocation], oldLocation)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating future_distribution: %w", err)
	}
	return moves, nil
}

func (d *Distributor) openNewBlocks(ctx context.Context, moves map[int][]int) error {
	for newLocation := range moves {
		if _, ok := d.blocks[newLocation]; ok {
			continue
		}

		blockFilePath := d.cfg.VFSClient.Resolve(d.dir, strconv.Itoa(newLocation)+block.FileExtension)

		wb, err := writeblock.Load(ctx, d.cfg.Tracer, blockFilePath, nil)
		if err != nil {
			return fmt.Errorf("opening write block (%d): %w", newLocation, err)
		}
		d.blocks[newLocation] = wb
	}
	return nil
}

// finish closes every block and returns the block files of the keyspace
func (d *Distributor) finish(ctx context.Context) ([]storage.BlockFile, error) {
	sg := slicegroup.New[storage.BlockFile](ctx, slicegroup.WithLimit(runtime.NumCPU()))
	for location, wb := range d.blocks {
		sg.GoMany(func(ctx context.Context) ([]storage.BlockFile, error) {
			blockFile, err := d.finishBlock(ctx, location, wb)
			if err != nil || blockFile == nil {
				return nil, err
			}
			return []storage.BlockFile{*blockFile}, nil
		})
	}

	blockFiles, err := sg.Wait()
	if err != nil {
		return nil, fmt.Errorf("getting block files: %w", err)
	}
	return blockFiles, nil
}

// finishBlock returns nil for a block which was emptied
func (d *Distributor) finishBlock(ctx context.Context, location int, wb *writeblock.Block) (*storage.BlockFile, error) {
	keyCount, expiringCount, err := wb.CountKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("checking empty block: %w", err)
	}

	if keyCount == 0 {
		wb.CloseDB(ctx)

		// the emptied block is not part of the new blocks, if it is left in the compaction directory
		// it is skipped when moved (the old block with the same name is still in the blocks),
		// so the compaction directory is not empty and removing it fails
		if err = d.removeBlockFiles(wb); err != nil {
			return nil, fmt.Errorf("removing emptied block (%d): %w", location, err)
		}
		return nil, nil
	}

	low, high, err := wb.LowHighKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting low and high keys: %w", err)
	}

	_, isTouched := d.touched[location]
	unchanged, err := wb.Unchanged(*low, *high, keyCount, isTouched)
	if err != nil {
		return nil, fmt.Errorf("checking unchanged block (%d): %w", location, err)
	}

	if unchanged {
		blockFile, keepErr := d.keepBlock(ctx, wb, keyCount)
		if keepErr != nil {
			return nil, fmt.Errorf("keeping unchanged block (%d): %w", location, keepErr)
		}
		return blockFile, nil
	}

	if err = wb.Close(ctx, true); err != nil {
		return nil, fmt.Errorf("closing block (%d): %w", location, err)
	}

	blockFile, err := d.uploadBlock(ctx, wb, keyCount)
	if err != nil {
		return nil, fmt.Errorf("uploading block (%d): %w", location, err)
	}

	blockFile.Count = keyCount
	blockFile.ExpiringCount = expiringCount
	blockFile.Low = *low
	blockFile.High = *high
	return blockFile, nil
}

// keepBlock keeps the block it was copied from, which is already uploaded, building its index if it has none
func (d *Distributor) keepBlock(ctx context.Context, wb *writeblock.Block, keyCount uint64) (*storage.BlockFile, error) {
	if err := wb.Close(ctx, false); err != nil {
		return nil, fmt.Errorf("closing block: %w", err)
	}

	previous := wb.Previous()

	if d.cfg.BlockIndex && previous.IndexChecksum == nil {
		indexChecksum, err := d.index.BuildUpload(ctx, wb.Name(), keyCount)
		if err != nil {
			return nil, fmt.Errorf("building block index: %w", err)
		}
		previous.IndexChecksum = indexChecksum
	}

	if err := d.removeBlockFiles(wb); err != nil {
		return nil, fmt.Errorf("removing old block: %w", err)
	}

	// it is moved with the others, so it is where a new block of the keyspace would be
	previous.KeyspacePath = block.KeyspaceDir(d.cfg.Keyspace)
	return previous, nil
}

// uploadBlock uploads the closed block under a new name; the returned block file has no counts or low and high keys
func (d *Distributor) uploadBlock(ctx context.Context, wb *writeblock.Block, keyCount uint64) (*storage.BlockFile, error) {
	vfsClient := d.cfg.VFSClient

	name := writeblock.NewName(d.cfg.TakenBlockNames)

	newPath := path.Join(d.dir, name) + block.FileExtension
	if err := vfsClient.Move(path.Join(d.dir, wb.Name())+block.FileExtension, newPath); err != nil {
		return nil, fmt.Errorf("renaming new block (%s): %w", wb.Name(), err)
	}

	fileChecksum, err := checksum.Generate(vfsClient.Resolve(newPath))
	if err != nil {
		return nil, fmt.Errorf("generating new checksum: %w", err)
	}

	var indexChecksum *string
	if d.cfg.BlockIndex {
		indexChecksum, err = d.index.BuildUpload(ctx, name, keyCount)
		if err != nil {
			return nil, fmt.Errorf("building block index: %w", err)
		}
	}

	reader, err := vfsClient.Reader(newPath)
	if err != nil {
		return nil, fmt.Errorf("opening reader for block %s: %w", name, err)
	}

	stat, err := vfsClient.Stat(newPath)
	if err != nil {
		return nil, fmt.Errorf("getting stat for file %s: %w", newPath, err)
	}

	keyspacePath := block.KeyspaceDir(d.cfg.Keyspace)

	err = d.cfg.Budget.Do(ctx, membudget.UploadCost(stat.Size()), func() error {
		return d.cfg.ObjectStorageClient.PutObject(ctx, block.BasePath(keyspacePath, name)+block.FileExtension,
			reader, uint64(stat.Size()), objectstorage.PutObjectOptions{
				UseMultipart: true,
				UserMetadata: map[string]string{
					"checksum": *fileChecksum,
				},
				ContentType: "application/vnd.sqlite3",
			})
	})
	if err != nil {
		return nil, fmt.Errorf("uploading block: %w", err)
	}

	if err = reader.Close(); err != nil {
		return nil, fmt.Errorf("closing reader for block index (%s): %w", name, err)
	}

	return &storage.BlockFile{
		Name:          name,
		KeyspacePath:  keyspacePath,
		Keyspace:      d.cfg.Keyspace,
		Checksum:      *fileChecksum,
		IndexChecksum: indexChecksum,
	}, nil
}

// removeBlockFiles removes the block and its index from the compaction directory
func (d *Distributor) removeBlockFiles(wb *writeblock.Block) error {
	basePath := path.Join(d.dir, wb.Name())

	if err := d.cfg.VFSClient.Remove(basePath + block.FileExtension); err != nil {
		return fmt.Errorf("removing block: %w", err)
	}
	if err := d.cfg.VFSClient.Remove(basePath + block.IndexFileExtension); err != nil {
		return fmt.Errorf("removing block idx: %w", err)
	}
	return nil
}
