package morodb

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/caarlos0/env/v11"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/goleak"

	"github.com/0xB1a60/morodb/internal/locker"
	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/internal/objectstorage"
)

var (
	objectStorageURL *string

	defaultCompactionConfig = maintenance.CompactionConfig{
		MinSize:   100, // small size for faster tests
		BlockSize: 24 * 1024 * 1024,
	}
)

type TestConfig struct {
	DeployObjectStorage bool `env:"DEPLOY_OBJECT_STORAGE" envDefault:"false"`

	ChaosMode bool `env:"CHAOS_MODE" envDefault:"false"`

	ModelCheckSeed uint64 `env:"MODEL_CHECK_SEED" envDefault:"0"`
}

var currentConfig TestConfig

// eventTimeout is how long to wait for something that must happen. It is far longer than it takes even in the chaos mode,
// where a single call to the object storage can be delayed by up to 10 seconds
const eventTimeout = 2 * time.Minute

// chaosWait returns a wait that is longer than the delays of the object storage in the chaos mode
func chaosWait(duration time.Duration) time.Duration {
	if currentConfig.ChaosMode {
		return duration + 25*time.Second
	}
	return duration
}

// ttlSeconds returns the TTL to use in a test. In the chaos mode it is longer than the delays of the object storage,
// so a key does not expire before the test has done what it needs
func ttlSeconds(ttl uint64) uint64 {
	return uint64(chaosWait(time.Duration(ttl)*time.Second) / time.Second)
}

// sleepUntilExpired waits for a key that was set with ttlSeconds(ttl) to expire
func sleepUntilExpired(ttl uint64) {
	time.Sleep(time.Duration(ttlSeconds(ttl)+2) * time.Second)
}

func TestMain(m *testing.M) {
	purgeOldContainers(context.Background())

	c, err := env.ParseAsWithOptions[TestConfig](env.Options{
		Prefix: "TESTS_",
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "err parsing config: %v\n", err)
		os.Exit(1)
	}
	currentConfig = c

	ctx, cleanupProc := signal.NotifyContext(context.Background(), os.Interrupt, os.Kill)
	defer cleanupProc()

	var siloC testcontainers.Container
	if currentConfig.DeployObjectStorage {
		siloReq := testcontainers.ContainerRequest{
			Name:         "integration-silo",
			Image:        "pgsty/silo",
			ExposedPorts: []string{"9000/tcp"},
			Cmd:          []string{"server", "/data"},
			Env: map[string]string{
				"MINIO_ROOT_USER":     "minioadmin",
				"MINIO_ROOT_PASSWORD": "minioadmin",
			},
			WaitingFor: wait.ForListeningPort("9000/tcp").WithStartupTimeout(15 * time.Second),
			Labels: map[string]string{
				"app": "morodb",
			},
		}

		// Start silo
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: siloReq,
			Started:          true,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "could not create silo container: %v\n", err)
			os.Exit(1) //nolint:gocritic // the signal handler ends with the process
		}
		siloC = c

		host, err := siloC.Host(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "could not get silo host container: %v\n", err)
			os.Exit(1)
		}
		port, err := siloC.MappedPort(ctx, "9000/tcp")
		if err != nil {
			fmt.Fprintf(os.Stderr, "could not get silo port container: %v\n", err)
			os.Exit(1)
		}

		objectStorageURL = new(fmt.Sprintf("http://%s:%s", host, port.Port()))
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelWarn,
	}))
	slog.SetDefault(logger)

	exitCode := m.Run()

	if siloC != nil {
		if err := siloC.Terminate(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "err terminating silo container: %v\n", err)
			os.Exit(1)
		}
	}

	if exitCode == 0 {
		cleanupProc()
		err := goleak.Find(
			// fasttime starts a background goroutine in its init() that periodically
			// refreshes a cached timestamp. It runs for the lifetime of the process and
			// is intentionally never stopped, so goleak would otherwise report it as a leak.
			goleak.IgnoreAnyFunction("github.com/0xB1a60/morodb/pkg/fasttime.init.0.func1"),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "goleak: Errors on successful test run: %v\n", err)
			exitCode = 1
		}
	}

	os.Exit(exitCode)
}

type TestDatabaseOptions struct {
	verbose       bool
	skipClose     bool
	steadyStorage bool
	openOpts      []OpenOption
}

type TestDatabaseOption func(*TestDatabaseOptions)

func WithDisableVerbose() TestDatabaseOption {
	return func(s *TestDatabaseOptions) {
		s.verbose = false
	}
}

func WithSkipClose() TestDatabaseOption {
	return func(s *TestDatabaseOptions) {
		s.skipClose = true
	}
}

// WithSteadyStorage does not delay the object storage in the chaos mode, for a test that has to do something
// while something else is still running
func WithSteadyStorage() TestDatabaseOption {
	return func(s *TestDatabaseOptions) {
		s.steadyStorage = true
	}
}

func WithTestOpenOptions(opts ...OpenOption) TestDatabaseOption {
	return func(s *TestDatabaseOptions) {
		s.openOpts = append(s.openOpts, opts...)
	}
}

type DatabaseTestImpl struct {
	*DatabaseImpl

	Dir string

	Reopen  func()
	OpenNew func()
}

// chaosConfig returns random settings that only change how the work is done, not its results
func chaosConfig(t testing.TB) []OpenOption {
	if !currentConfig.ChaosMode {
		return nil
	}

	// blocks are closed and opened again all the time
	blockOpenAllowed := uint32(rand.Intn(3) + 1)
	// the database syncs while the test is using it
	syncInterval := time.Duration(rand.Intn(50)+1) * time.Millisecond
	isSyncing := rand.Intn(2) == 0

	t.Logf("chaos config: block open allowed: %d, periodic sync: %t, every %s", blockOpenAllowed, isSyncing, syncInterval)

	return []OpenOption{
		WithLocalStorage(LocalStorageConfig{
			BlockOpenAllowed:     blockOpenAllowed,
			ReplayUpkeepInterval: 10 * time.Minute,
		}),
		WithPeriodicSyncer(PeriodicSyncerConfig{
			Enabled:  isSyncing,
			Interval: syncInterval,
		}),
	}
}

func NewDatabases(t testing.TB, count uint64, opts ...TestDatabaseOption) []*DatabaseTestImpl {
	require.NotZero(t, count)

	s := &TestDatabaseOptions{
		verbose: true,
	}

	for _, opt := range opts {
		opt(s)
	}

	var testReader = metric.NewManualReader()
	openOpts := append([]OpenOption{withCustomMetricProvider(metric.NewMeterProvider(metric.WithReader(testReader)))}, s.openOpts...)

	var memoryStorage *memoryObjectStorage

	var objectStorageCfg ObjectStorageConfig
	if objectStorageURL != nil {
		if currentConfig.ChaosMode {
			t.Errorf("chaos mode cannot be enabled for real object storage")
		}

		objectStorageCfg = ObjectStorageConfig{
			Type:            objectstorage.Generic,
			Endpoint:        *objectStorageURL,
			Region:          "eu01",
			AccessKeyId:     "minioadmin",
			SecretAccessKey: "minioadmin",
			BucketName:      uuid.NewString(),
			UsePathStyle:    true,
		}
	} else {
		memoryStorage = NewMemoryObjectStorage(currentConfig.ChaosMode && !s.steadyStorage)

		if s.verbose {
			t.Cleanup(func() {
				stats := memoryStorage.statistic()

				t.Logf(`object storage stats, estimates based on S3:
create bucket: %d ($%.6f)
list objects: %d ($%.6f)
stat object: %d ($%.6f)
get object: %d ($%.6f)
put object: %d ($%.6f)
remove objects: %d ($%.6f)
total cost: $%.6f
`,
					stats.createBucketCounter, stats.createBucketCost,
					stats.listObjectsCounter, stats.listObjectsCost,
					stats.statObjectCounter, stats.statObjectCost,
					stats.getObjectCounter, stats.getObjectCost,
					stats.putObjectCounter, stats.putObjectCost,
					stats.removeObjectsCounter, stats.removeObjectsCost,
					stats.totalCost)

				printMetrics(t, testReader)
			})
		}
		openOpts = append(openOpts, withCustomObjectStorageClient(memoryStorage))
	}

	initDb := func(prevDir *string) *DatabaseTestImpl {
		var dataDir string

		if prevDir == nil {
			dataDir = t.TempDir()

			if s.verbose {
				t.Logf("data: %s", dataDir)
			}
		} else {
			dataDir = *prevDir
		}

		db, err := Open(t.Context(), objectStorageCfg,
			append([]OpenOption{
				WithDataDirectory(dataDir),
				WithSetRetry(SetRetryConfig{
					Attempts: uint(65535), // for compare and set, and transactions
					Delay:    time.Millisecond,
					MaxDelay: time.Millisecond,
				}),
				WithPeriodicSyncer(PeriodicSyncerConfig{
					Enabled:  false,
					Interval: 15 * time.Minute,
				})}, append(chaosConfig(t), openOpts...)...)...)
		require.NoError(t, err)
		require.NotNil(t, db)

		return &DatabaseTestImpl{
			DatabaseImpl: db.(*DatabaseImpl),
			Dir:          dataDir,
		}
	}

	databases := make([]*DatabaseTestImpl, 0, count)
	for range count {
		db := initDb(nil)
		db.Reopen = func() {
			err := db.Close(t.Context())
			require.NoError(t, err)

			impl := initDb(&db.Dir)
			db.DatabaseImpl = impl.DatabaseImpl
		}
		db.OpenNew = func() {
			err := db.Close(t.Context())
			require.NoError(t, err)

			impl := initDb(nil)
			db.DatabaseImpl = impl.DatabaseImpl
			db.Dir = impl.Dir
		}

		databases = append(databases, db)
	}

	if !s.skipClose {
		t.Cleanup(func() {
			start := time.Now()

			var wg sync.WaitGroup
			for _, db := range databases {
				wg.Go(func() {
					err := db.Close(context.Background())
					require.NoError(t, err)
				})
			}
			wg.Wait()

			if memoryStorage != nil {
				memoryStorage.dropAll()
			} else {
				removeAllObjects(t, databases[0].objectStorageClient)
			}

			elapsed := time.Since(start)
			if s.verbose {
				t.Logf("Close took: %s", elapsed)
			}
		})
	}
	return databases
}

// removeAllObjects empties the bucket, so the benchmarks do not fill the disk
func removeAllObjects(t testing.TB, objectStorageClient objectstorage.Client) {
	t.Helper()

	var names []string
	for object, err := range objectStorageClient.ListObjects(context.Background(), objectstorage.ListObjectsOptions{}) {
		require.NoError(t, err)
		names = append(names, object.Key)
	}

	if len(names) != 0 {
		require.NoError(t, objectStorageClient.RemoveObjects(context.Background(), names))
	}
}

func sample(attrs attribute.Set, v float64) string {
	val := strconv.FormatFloat(v, 'f', -1, 64)
	enc := attrs.Encoded(attribute.DefaultEncoder())
	if enc == "" {
		return val
	}
	return "{" + enc + "} " + val
}

func printMetrics(t testing.TB, testReader *metric.ManualReader) {
	var rm metricdata.ResourceMetrics
	if err := testReader.Collect(context.Background(), &rm); err != nil {
		panic(err)
	}

	samples := make(map[string][]string)
	add := func(name string, attrs attribute.Set, v float64) {
		samples[name] = append(samples[name], sample(attrs, v))
	}

	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, float64(dp.Value))
				}
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, dp.Value)
				}
			case metricdata.Gauge[int64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, float64(dp.Value))
				}
			case metricdata.Gauge[float64]:
				for _, dp := range d.DataPoints {
					add(m.Name, dp.Attributes, dp.Value)
				}
			case metricdata.Histogram[int64]:
				for _, dp := range d.DataPoints {
					add(m.Name+".sum", dp.Attributes, float64(dp.Sum))
					add(m.Name+".count", dp.Attributes, float64(dp.Count))
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					add(m.Name+".sum", dp.Attributes, dp.Sum)
					add(m.Name+".count", dp.Attributes, float64(dp.Count))
				}
			default:
				t.FailNow()
			}
		}
	}

	out := make(map[string]string, len(samples))
	names := make([]string, 0, len(samples))
	for name, ss := range samples {
		sort.Strings(ss) // stable order across runs
		out[name] = strings.Join(ss, "; ")
		names = append(names, name)
	}

	sort.Strings(names)
	joined := make([]string, 0, len(names))
	joined = append(joined, "metrics:")
	for _, name := range names {
		joined = append(joined, fmt.Sprintf("%s = %s", name, out[name]))
	}

	t.Log(strings.Join(joined, "\n"))
}

func purgeOldContainers(ctx context.Context) {
	cli, err := client.New(
		client.FromEnv,
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not create client: %v\n", err)
		os.Exit(1)
	}

	containers, err := cli.ContainerList(context.Background(), client.ContainerListOptions{
		All:     true, // include stopped containers
		Filters: client.Filters{}.Add("label", "app=morodb"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not list all containers: %v\n", err)
		os.Exit(1)
	}

	for _, c := range containers.Items {
		_, err = cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{
			Force:         true, // kill if running, then remove
			RemoveVolumes: true, // also remove anonymous volumes attached to it
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "could not remove old container: %v\n", err)
			os.Exit(1)
		}
	}

	if err = cli.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "could not close client: %v\n", err)
		os.Exit(1)
	}
}

// requireLocker checks the locker in the object storage once the instances have written to it, which they do in the
// background. In the chaos mode the writes are delayed, so the check is repeated until it passes
func requireLocker(t *testing.T, db *DatabaseTestImpl, check func(t require.TestingT, l locker.Locker)) {
	t.Helper()

	checkCurrent := func(rt require.TestingT) {
		object, err := db.objectStorageClient.GetObject(t.Context(), "locker.json")
		require.NoError(rt, err)

		raw, err := io.ReadAll(object.Body)
		require.NoError(rt, err)
		require.NoError(rt, object.Body.Close())

		var l locker.Locker
		require.NoError(rt, sonic.Unmarshal(raw, &l))
		check(rt, l)
	}

	if currentConfig.ChaosMode {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			checkCurrent(c)
		}, eventTimeout, 200*time.Millisecond)
		return
	}

	time.Sleep(5 * time.Second)
	checkCurrent(t)
}

func requireNoSnapshotFreezes(t *testing.T, db *DatabaseTestImpl) {
	t.Helper()

	requireLocker(t, db, func(t require.TestingT, l locker.Locker) {
		require.Empty(t, l.SnapshotFreezes)
	})
}

func toJson(t testing.TB, v any) []byte {
	b, err := sonic.Marshal(v)
	require.NoError(t, err)
	return b
}

func fromJson[T any](t testing.TB, v []byte) T {
	var typ T
	err := sonic.Unmarshal(v, &typ)
	require.NoError(t, err)
	return typ
}

func isValidRFC3339(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}
