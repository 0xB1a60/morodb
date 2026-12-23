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
)

var _ objectstorage.Client = (*memoryObjectStorage)(nil)

type objectNode struct {
	Body []byte

	Info objectstorage.DetailedObjectInfo
}

type memoryObjectStorage struct {
	randomJitter bool

	mu      sync.RWMutex
	objects map[string]*objectNode

	createBucketCounter  atomic.Uint64
	listObjectsCounter   atomic.Uint64
	statObjectCounter    atomic.Uint64
	getObjectCounter     atomic.Uint64
	putObjectCounter     atomic.Uint64
	removeObjectsCounter atomic.Uint64
}

func NewMemoryObjectStorage(randomJitter bool) *memoryObjectStorage {
	return &memoryObjectStorage{
		randomJitter: randomJitter,
		objects:      make(map[string]*objectNode),
	}
}

func (m *memoryObjectStorage) Server() objectstorage.ServerInfo {
	return objectstorage.ServerInfo{}
}

func (m *memoryObjectStorage) doRandomJitter() {
	if !m.randomJitter {
		return
	}

	n := rand.Intn(10)
	if n == 0 {
		sleepMs := rand.Intn(1000) + 1
		time.Sleep(time.Duration(sleepMs) * time.Millisecond)
	}

	if n == 10 {
		sleepMs := rand.Intn(10000) + 1
		time.Sleep(time.Duration(sleepMs) * time.Millisecond)
	}
}

func (m *memoryObjectStorage) ServerTime() time.Time {
	return time.Now().UTC().Truncate(time.Second)
}

func (m *memoryObjectStorage) CreateBucket(_ context.Context) error {
	m.doRandomJitter()

	m.createBucketCounter.Add(1)

	return nil
}

func (m *memoryObjectStorage) ListObjects(_ context.Context, opts objectstorage.ListObjectsOptions) iter.Seq2[*objectstorage.ObjectInfo, error] {
	m.doRandomJitter()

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

func (m *memoryObjectStorage) StatObject(_ context.Context, objectName string) (*objectstorage.DetailedObjectInfo, error) {
	m.doRandomJitter()

	m.statObjectCounter.Add(1)

	m.mu.RLock()
	object, ok := m.objects[objectName]
	m.mu.RUnlock()

	if !ok {
		return nil, objectstorage.ErrNoSuchKey
	}
	return toObjectNode(objectName, *object), nil
}

func (m *memoryObjectStorage) GetObject(_ context.Context, objectName string) (*objectstorage.ObjectWithBody, error) {
	m.doRandomJitter()

	m.getObjectCounter.Add(1)

	m.mu.RLock()
	object, ok := m.objects[objectName]
	m.mu.RUnlock()

	if !ok {
		return nil, objectstorage.ErrNoSuchKey
	}

	res := &objectstorage.ObjectWithBody{
		Body: io.NopCloser(bytes.NewReader(object.Body)),
		Info: *toObjectNode(objectName, *object),
	}
	return res, nil
}

func (m *memoryObjectStorage) PutObject(_ context.Context, objectName string, reader io.ReadSeeker, size uint64, opts objectstorage.PutObjectOptions) error {
	m.doRandomJitter()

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

func (m *memoryObjectStorage) RemoveObjects(_ context.Context, objectNames []string) error {
	m.doRandomJitter()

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
