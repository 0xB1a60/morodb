package morodb

import (
	"bytes"
	"context"
	"io"
	"iter"
	"log"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/internal/primitive"
)

var _ objectstorage.Client = (*memoryObjectStorage)(nil)

type objectNode struct {
	Body []byte

	Info objectstorage.DetailedObjectInfo
}

type memoryObjectStorage struct {
	chaosMode bool

	mu      sync.RWMutex
	objects map[string]*objectNode

	createBucketCounter  atomic.Uint64
	listObjectsCounter   atomic.Uint64
	statObjectCounter    atomic.Uint64
	getObjectCounter     atomic.Uint64
	putObjectCounter     atomic.Uint64
	removeObjectsCounter atomic.Uint64
}

func NewMemoryObjectStorage(chaosMode bool) *memoryObjectStorage {
	return &memoryObjectStorage{
		chaosMode: chaosMode,
		objects:   make(map[string]*objectNode),
	}
}

func (m *memoryObjectStorage) Server() objectstorage.ServerInfo {
	return objectstorage.ServerInfo{}
}

// chaos delays the call at random, and fails it when its context ends before or during the delay
func (m *memoryObjectStorage) chaos(ctx context.Context) error {
	if !m.chaosMode {
		return nil
	}

	// 10% of the calls are delayed by up to a second, 1% by up to 10 seconds
	var delay time.Duration
	n := rand.Intn(100)
	if n < 10 {
		delay = time.Duration(rand.Intn(1000)+1) * time.Millisecond
	}

	if n == 10 {
		delay = time.Duration(rand.Intn(10000)+1) * time.Millisecond
	}

	if delay != 0 {
		primitive.WaitOr(ctx, delay)
	}
	return ctx.Err()
}

// shortReader returns less than asked for, as a network connection does: a random part of what is left, at times after
// a pause, and the end of the body either with the last bytes or after them
type shortReader struct {
	reader *bytes.Reader
}

func (s *shortReader) Read(p []byte) (int, error) {
	if s.reader.Len() == 0 {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	if rand.Intn(100) == 0 {
		time.Sleep(time.Duration(rand.Intn(20)+1) * time.Millisecond)
	}

	// a tenth of a big body, so that it does not take forever
	limit := min(len(p), max(16, s.reader.Len()/10))
	n, err := s.reader.Read(p[:rand.Intn(limit)+1])
	if err == nil && s.reader.Len() == 0 && rand.Intn(2) == 0 {
		err = io.EOF
	}
	return n, err
}

func (m *memoryObjectStorage) body(object *objectNode) io.ReadCloser {
	reader := bytes.NewReader(object.Body)
	if m.chaosMode {
		return io.NopCloser(&shortReader{reader: reader})
	}
	return io.NopCloser(reader)
}

func (m *memoryObjectStorage) ServerTime() time.Time {
	return time.Now().UTC().Truncate(time.Second)
}

func (m *memoryObjectStorage) CreateBucket(ctx context.Context) error {
	if err := m.chaos(ctx); err != nil {
		return err
	}

	m.createBucketCounter.Add(1)

	return nil
}

func (m *memoryObjectStorage) ListObjects(ctx context.Context, opts objectstorage.ListObjectsOptions) iter.Seq2[*objectstorage.ObjectInfo, error] {
	if err := m.chaos(ctx); err != nil {
		return func(yield func(*objectstorage.ObjectInfo, error) bool) {
			yield(nil, err)
		}
	}

	m.listObjectsCounter.Add(1)

	m.mu.RLock()
	objs := make(map[string]*objectNode)
	for objectPath, object := range m.objects {
		if opts.Prefix != nil && !strings.HasPrefix(objectPath, *opts.Prefix) {
			continue
		}

		if opts.StartAfter != nil && (*opts.StartAfter == objectPath || *opts.StartAfter > objectPath) {
			continue
		}
		objs[objectPath] = object
	}
	m.mu.RUnlock()

	objsKeys := slices.Sorted(maps.Keys(objs))

	var counter int
	return func(yield func(*objectstorage.ObjectInfo, error) bool) {
		for _, objectPath := range objsKeys {
			object := objs[objectPath]

			counter++
			if counter == 1_000 {
				m.listObjectsCounter.Add(1)
				counter = 0
			}

			objectInfo := &objectstorage.ObjectInfo{
				ETag:         object.Info.ETag,
				Key:          objectPath,
				LastModified: object.Info.LastModified,
			}
			if !yield(objectInfo, nil) {
				break
			}
		}
	}
}

func (m *memoryObjectStorage) StatObject(ctx context.Context, objectName string) (*objectstorage.DetailedObjectInfo, error) {
	if err := m.chaos(ctx); err != nil {
		return nil, err
	}

	m.statObjectCounter.Add(1)

	m.mu.RLock()
	object, ok := m.objects[objectName]
	m.mu.RUnlock()

	if !ok {
		return nil, objectstorage.ErrNoSuchKey
	}
	return toObjectNode(objectName, *object), nil
}

func (m *memoryObjectStorage) GetObject(ctx context.Context, objectName string) (*objectstorage.ObjectWithBody, error) {
	if err := m.chaos(ctx); err != nil {
		return nil, err
	}

	m.getObjectCounter.Add(1)

	m.mu.RLock()
	object, ok := m.objects[objectName]
	m.mu.RUnlock()

	if !ok {
		return nil, objectstorage.ErrNoSuchKey
	}

	res := &objectstorage.ObjectWithBody{
		Body: m.body(object),
		Info: *toObjectNode(objectName, *object),
	}
	return res, nil
}

func (m *memoryObjectStorage) PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts objectstorage.PutObjectOptions) error {
	if err := m.chaos(ctx); err != nil {
		return err
	}

	m.putObjectCounter.Add(1)

	m.mu.Lock()
	defer m.mu.Unlock()

	object, ok := m.objects[objectName]
	if opts.IfNoneMatch != nil && ok {
		return objectstorage.ErrPreconditionFailed
	}

	if opts.IfMatch != nil && ok && object.Info.ETag != *opts.IfMatch {
		return objectstorage.ErrPreconditionFailed
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		log.Panicf("err while reading reader: %v", err)
	}

	parts := strings.Split(objectName, "/")

	m.objects[objectName] = &objectNode{
		Body: body,
		Info: objectstorage.DetailedObjectInfo{
			ETag:         uuid.NewString(),
			Key:          parts[len(parts)-1],
			Size:         int64(size),
			LastModified: time.Now().UTC().Truncate(time.Millisecond),
			Metadata:     opts.UserMetadata,
		},
	}
	return nil
}

func (m *memoryObjectStorage) RemoveObjects(ctx context.Context, objectNames []string) error {
	if err := m.chaos(ctx); err != nil {
		return err
	}

	m.removeObjectsCounter.Add(max(uint64(len(objectNames)/1000), 1))

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, objectName := range objectNames {
		if _, ok := m.objects[objectName]; !ok {
			log.Fatalf("object %s not found in objectStorage", objectName) //nolint:gocritic // the lock ends with the process
		}
		delete(m.objects, objectName)
	}
	return nil
}

type usageStatistics struct {
	createBucketCounter uint64
	createBucketCost    float64

	listObjectsCounter uint64
	listObjectsCost    float64

	statObjectCounter uint64
	statObjectCost    float64

	getObjectCounter uint64
	getObjectCost    float64

	putObjectCounter uint64
	putObjectCost    float64

	removeObjectsCounter uint64
	removeObjectsCost    float64

	totalCost float64
}

func (m *memoryObjectStorage) statistic() usageStatistics {
	const (
		createBucketPrice = 0.005 // treated as PUT
		listObjectsPrice  = 0.005
		putObjectPrice    = 0.005
		deleteObjectPrice = 0.000

		getObjectPrice  = 0.0004
		statObjectPrice = 0.0004
	)

	createBucketCounter := m.createBucketCounter.Load()
	listObjectsCounter := m.listObjectsCounter.Load()
	statObjectCounter := m.statObjectCounter.Load()
	getObjectCounter := m.getObjectCounter.Load()
	putObjectCounter := m.putObjectCounter.Load()
	removeObjectsCounter := m.removeObjectsCounter.Load()

	createBucketCost :=
		float64(createBucketCounter) / 1000.0 * createBucketPrice

	listObjectsCost :=
		float64(listObjectsCounter) / 1000.0 * listObjectsPrice

	putObjectCost :=
		float64(putObjectCounter) / 1000.0 * putObjectPrice

	getObjectCost :=
		float64(getObjectCounter) / 1000.0 * getObjectPrice

	statObjectCost :=
		float64(statObjectCounter) / 1000.0 * statObjectPrice

	removeObjectsCost :=
		float64(removeObjectsCounter) / 1000.0 * deleteObjectPrice

	return usageStatistics{
		createBucketCounter:  createBucketCounter,
		createBucketCost:     createBucketCost,
		listObjectsCounter:   listObjectsCounter,
		listObjectsCost:      listObjectsCost,
		statObjectCounter:    statObjectCounter,
		statObjectCost:       statObjectCost,
		getObjectCounter:     getObjectCounter,
		getObjectCost:        getObjectCost,
		putObjectCounter:     putObjectCounter,
		putObjectCost:        putObjectCost,
		removeObjectsCounter: removeObjectsCounter,
		removeObjectsCost:    removeObjectsCost,
		totalCost:            createBucketCost + listObjectsCost + putObjectCost + getObjectCost + statObjectCost + removeObjectsCost,
	}
}

func (m *memoryObjectStorage) dropAll() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.objects = make(map[string]*objectNode)
}

func toObjectNode(objectPath string, node objectNode) *objectstorage.DetailedObjectInfo {
	return &objectstorage.DetailedObjectInfo{
		ETag:         node.Info.ETag,
		Key:          objectPath,
		Size:         int64(len(node.Body)),
		LastModified: node.Info.LastModified,
		Metadata:     node.Info.Metadata,
	}
}
