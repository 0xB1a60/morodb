package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/caarlos0/env/v11"
	"github.com/google/uuid"
	"github.com/moby/go-archive"
	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.uber.org/goleak"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

var (
	firstHttpServerEndpoint  string
	secondHttpServerEndpoint string

	firstGrpcServerEndpoint  string
	secondGrpcServerEndpoint string

	dockerNetworkName string
)

// startupTimeout is generous, as several instances are built and started while the other tests run
const startupTimeout = 2 * time.Minute

// sendTimeout is the one of the watchers of all instances
const sendTimeout = time.Minute

type serverInstance int

const (
	firstInstance serverInstance = iota
	secondInstance
)

type LogConsumer struct {
	Origin string
}

func (lc *LogConsumer) Accept(l testcontainers.Log) {
	fmt.Printf("[%s]: %s", lc.Origin, string(l.Content))
}

type TestConfig struct {
	ShowSiloLogs bool `env:"SHOW_SILO_LOGS" envDefault:"false"`
	ShowAppLogs  bool `env:"SHOW_APP_LOGS" envDefault:"true"`
}

var currentConfig TestConfig

func TestMain(m *testing.M) {
	c, err := env.ParseAsWithOptions[TestConfig](env.Options{
		Prefix: "E2E_TESTS_",
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "err parsing config: %v\n", err)
		os.Exit(1)
	}
	currentConfig = c

	ctx, cleanupProc := signal.NotifyContext(context.Background(), os.Interrupt, os.Kill)
	defer cleanupProc()

	dockerNetwork, err := network.New(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "err creating docker network: %v\n", err)
		os.Exit(1) //nolint:gocritic // the signal handler ends with the process
	}

	siloReq := testcontainers.ContainerRequest{
		Name:         "e2e-silo",
		Image:        "pgsty/silo",
		ExposedPorts: []string{"9000/tcp"},
		Cmd:          []string{"server", "/data"},
		Networks:     []string{dockerNetwork.Name},
		Env: map[string]string{
			"MINIO_ROOT_USER":     "minioadmin",
			"MINIO_ROOT_PASSWORD": "minioadmin",
		},
		WaitingFor: wait.ForListeningPort("9000/tcp").WithStartupTimeout(startupTimeout),
	}

	if currentConfig.ShowSiloLogs {
		siloReq.LogConsumerCfg = &testcontainers.LogConsumerConfig{
			Consumers: []testcontainers.LogConsumer{
				&LogConsumer{
					Origin: "silo",
				},
			},
		}
	}

	siloC, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: siloReq,
		Started:          true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not create silo container: %v\n", err)
		os.Exit(1)
	}

	dockerNetworkName = dockerNetwork.Name

	firstAppC, endpoint, err := startApp(ctx, "first", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not start first app: %v\n", err)
		os.Exit(1)
	}
	firstHttpServerEndpoint = endpoint

	firstGrpcServerEndpoint, err = grpcEndpoint(ctx, firstAppC)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not get grpc endpoint of first app: %v\n", err)
		os.Exit(1)
	}

	secondAppC, endpoint, err := startApp(ctx, "second", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not start second app: %v\n", err)
		os.Exit(1)
	}
	secondHttpServerEndpoint = endpoint

	secondGrpcServerEndpoint, err = grpcEndpoint(ctx, secondAppC)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not get grpc endpoint of second app: %v\n", err)
		os.Exit(1)
	}

	exitCode := m.Run()

	if err = firstAppC.Terminate(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "err terminating first app container: %v\n", err)
		os.Exit(1)
	}

	if err = secondAppC.Terminate(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "err terminating second app container: %v\n", err)
		os.Exit(1)
	}

	if err = siloC.Terminate(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "err terminating silo container: %v\n", err)
		os.Exit(1)
	}

	if err = dockerNetwork.Remove(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "err removing docker network: %v\n", err)
		os.Exit(1)
	}

	cleanupProc()

	if exitCode == 0 {
		err = goleak.Find(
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

// startApp builds the app image from the Dockerfile and runs it on the shared network.
// envOverrides overrides the default configuration. Returns the container and its HTTP endpoint
func startApp(ctx context.Context, name string, envOverrides map[string]string) (testcontainers.Container, string, error) {
	appEnv := map[string]string{
		"MORODB_OBJECT_STORAGE_TYPE":              "generic",
		"MORODB_OBJECT_STORAGE_ENDPOINT":          "http://e2e-silo:9000",
		"MORODB_OBJECT_STORAGE_REGION":            "eu01",
		"MORODB_OBJECT_STORAGE_ACCESS_KEY_ID":     "minioadmin",
		"MORODB_OBJECT_STORAGE_SECRET_ACCESS_KEY": "minioadmin",
		"MORODB_OBJECT_STORAGE_BUCKET_NAME":       "testbucket",
		"MORODB_OBJECT_STORAGE_USE_PATH_STYLE":    "true",
		"MORODB_LOG_LEVEL":                        "debug",
		"MORODB_SET_RETRY_ATTEMPTS":               "100000",
		// a slow client must be dropped for having too many changes waiting, however long it takes to write them
		"MORODB_WATCHER_SEND_TIMEOUT": sendTimeout.String(),
	}
	maps.Copy(appEnv, envOverrides)

	var waitingFor wait.Strategy = wait.ForHTTP("/readyz").WithPort("8080/tcp").WithStartupTimeout(startupTimeout)
	if appEnv["MORODB_HTTP_ENABLED"] == "false" {
		// the image has no shell for the internal check
		waitingFor = wait.ForListeningPort("50051/tcp").SkipInternalCheck().WithStartupTimeout(startupTimeout)
	}

	// testcontainers closes a streamed build context as soon as the daemon responds,
	// BuildKit responds before it has read the context, so it is passed in memory
	buildContext, err := archive.TarWithOptions("../../", &archive.TarOptions{})
	if err != nil {
		return nil, "", fmt.Errorf("creating build context: %w", err)
	}

	buildContextBytes, err := io.ReadAll(buildContext)
	_ = buildContext.Close()
	if err != nil {
		return nil, "", fmt.Errorf("reading build context: %w", err)
	}

	req := testcontainers.ContainerRequest{
		Name: fmt.Sprintf("e2e-%s-morodb", name),
		FromDockerfile: testcontainers.FromDockerfile{
			ContextArchive: bytes.NewReader(buildContextBytes),
			BuildLogWriter: os.Stderr,
			KeepImage:      true,
			BuildOptionsModifier: func(opts *client.ImageBuildOptions) {
				opts.Version = build.BuilderBuildKit
			},
		},
		Env:          appEnv,
		ExposedPorts: []string{"8080/tcp", "50051/tcp"},
		WaitingFor:   waitingFor,
		Networks:     []string{dockerNetworkName},
	}
	if currentConfig.ShowAppLogs {
		req.LogConsumerCfg = &testcontainers.LogConsumerConfig{
			Consumers: []testcontainers.LogConsumer{
				&LogConsumer{
					Origin: name + "-app",
				},
			},
		}
	}

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		return container, "", fmt.Errorf("creating container: %w", err)
	}

	host, err := container.Host(ctx)
	if err != nil {
		return container, "", fmt.Errorf("getting host: %w", err)
	}

	port, err := container.MappedPort(ctx, "8080/tcp")
	if err != nil {
		return container, "", fmt.Errorf("getting port: %w", err)
	}
	return container, fmt.Sprintf("http://%s:%s", host, port.Port()), nil
}

func grpcEndpoint(ctx context.Context, container testcontainers.Container) (string, error) {
	host, err := container.Host(ctx)
	if err != nil {
		return "", fmt.Errorf("getting host: %w", err)
	}

	port, err := container.MappedPort(ctx, "50051/tcp")
	if err != nil {
		return "", fmt.Errorf("getting port: %w", err)
	}
	return net.JoinHostPort(host, port.Port()), nil
}

func instanceEndpoint(si serverInstance) string {
	if si == secondInstance {
		return secondHttpServerEndpoint
	}
	return firstHttpServerEndpoint
}

func newHeadRequest(t *testing.T, si serverInstance, url string) *http.Response {
	return newRequest(t, si, http.MethodHead, url, nil, nil)
}

func newGetRequest(t *testing.T, si serverInstance, url string) *http.Response {
	return newRequest(t, si, http.MethodGet, url, nil, nil)
}

func newDeleteRequest(t *testing.T, si serverInstance, url string) *http.Response {
	return newRequest(t, si, http.MethodDelete, url, nil, nil)
}

func newPostRequest(t *testing.T, si serverInstance, url string, body []byte) *http.Response {
	return newRequest(t, si, http.MethodPost, url, body, nil)
}

func newPatchRequest(t *testing.T, si serverInstance, url string, body []byte) *http.Response { //nolint:unparam // same parameters as the other request helpers
	return newRequest(t, si, http.MethodPatch, url, body, nil)
}

func newJSONPostRequest(t *testing.T, si serverInstance, url string, v any) *http.Response {
	return newRequest(t, si, http.MethodPost, url, toJson(t, v), map[string]string{"Content-Type": "application/json"})
}

func newRequest(t *testing.T, si serverInstance, method string, url string, body []byte, headers map[string]string) *http.Response {
	t.Helper()
	return newEndpointRequest(t, instanceEndpoint(si), method, url, body, headers)
}

func newEndpointRequest(t *testing.T, endpoint string, method string, url string, body []byte, headers map[string]string) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, endpoint+url, bytes.NewReader(body))
	require.NoError(t, err)

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, res.Body.Close())
	})

	return res
}

// postConcurrently sends all requests at the same time, alternating between the instances.
// The status codes and bodies are in the order of urls
func postConcurrently(t *testing.T, urls []string, body []byte, headers map[string]string) ([]int, [][]byte) {
	t.Helper()

	statuses := make([]int, len(urls))
	bodies := make([][]byte, len(urls))
	errs := make([]error, len(urls))

	var wg sync.WaitGroup
	for i, url := range urls {
		wg.Go(func() {
			// require must not be used outside the test goroutine
			errs[i] = func() error {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, instanceEndpoint(serverInstance(i%2))+url, bytes.NewReader(body))
				if err != nil {
					return err
				}
				for k, v := range headers {
					req.Header.Set(k, v)
				}

				res, err := http.DefaultClient.Do(req)
				if err != nil {
					return err
				}
				defer func() { _ = res.Body.Close() }()

				statuses[i] = res.StatusCode
				bodies[i], err = io.ReadAll(res.Body)
				return err
			}()
		})
	}
	wg.Wait()

	require.NoError(t, errors.Join(errs...))
	return statuses, bodies
}

func requireStatus(t *testing.T, httpRes *http.Response, status int) {
	t.Helper()
	if httpRes.StatusCode != status {
		require.Equal(t, status, httpRes.StatusCode, dumpBody(t, httpRes))
	}
}

// requireError checks the status and that the body is an error containing the text
func requireError(t *testing.T, httpRes *http.Response, status int, contains string) {
	t.Helper()
	requireStatus(t, httpRes, status)

	body := bodyAsT[endpoints.ErrorResponse](t, httpRes)
	require.NotEmpty(t, body.Error)
	require.Contains(t, body.Error, contains)
}

func bodyAsT[T any](t *testing.T, httpRes *http.Response) T {
	t.Helper()
	return fromJson[T](t, httpRes.Body)
}

func kvPath(t *testing.T, op string, key string) string {
	return fmt.Sprintf("/kvs/%s/%s/%s", op, keyspaceName(t), key)
}

func setKV(t *testing.T, si serverInstance, key string, value any) uint64 {
	t.Helper()
	return setKVWithParams(t, si, key, value, "")
}

func setConditionalKV(t *testing.T, si serverInstance, key string, value any, expectVersion uint64) uint64 {
	t.Helper()
	return setKVWithParams(t, si, key, value, fmt.Sprintf("?expect-version=%d", expectVersion))
}

func setKVWithParams(t *testing.T, si serverInstance, key string, value any, params string) uint64 {
	t.Helper()
	httpRes := newPostRequest(t, si, kvPath(t, "set", key)+params, toJson(t, value))
	requireStatus(t, httpRes, http.StatusOK)
	return bodyAsT[endpoints.SetVersion](t, httpRes).Version
}

func deleteKV(t *testing.T, si serverInstance, key string) uint64 {
	t.Helper()
	httpRes := newPostRequest(t, si, kvPath(t, "set", key)+"?delete=true", nil)
	requireStatus(t, httpRes, http.StatusOK)
	return bodyAsT[endpoints.SetVersion](t, httpRes).Version
}

func requireKV(t *testing.T, si serverInstance, key string, version uint64, value string) {
	t.Helper()
	httpRes := newGetRequest(t, si, kvPath(t, "get", key))
	requireStatus(t, httpRes, http.StatusOK)
	require.Equal(t, strconv.FormatUint(version, 10), httpRes.Header.Get(endpoints.VersionHeader))
	require.Equal(t, value, dumpBody(t, httpRes))
}

func listPath(t *testing.T, query string) string {
	return fmt.Sprintf("/kvs/list/%s?%s", keyspaceName(t), query)
}

func listKVs(t *testing.T, si serverInstance, query string) endpoints.ListResponse {
	t.Helper()
	httpRes := newGetRequest(t, si, listPath(t, query))
	requireStatus(t, httpRes, http.StatusOK)
	return bodyAsT[endpoints.ListResponse](t, httpRes)
}

func generateKeyName() string {
	return uuid.NewString()
}

func toJson(t *testing.T, v any) []byte {
	b, err := sonic.Marshal(v)
	require.NoError(t, err)
	return b
}

func fromJson[T any](t *testing.T, r io.Reader) T {
	val, err := io.ReadAll(r)
	require.NoError(t, err)

	var res T
	require.NoError(t, sonic.Unmarshal(val, &res))
	return res
}

func keyspaceName(t *testing.T) string {
	return strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_"))
}

func dumpBody(t *testing.T, httpRes *http.Response) string {
	body, err := io.ReadAll(httpRes.Body)
	require.NoError(t, err)

	return string(body)
}
