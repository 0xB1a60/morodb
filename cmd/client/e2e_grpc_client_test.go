package main

import (
	"context"
	"errors"
	"io"
	"math"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func newGrpcClient(t *testing.T, si serverInstance) morodbv1.MoroDBClient {
	t.Helper()
	if si == secondInstance {
		return morodbv1.NewMoroDBClient(connectGrpc(t, secondGrpcServerEndpoint))
	}
	return morodbv1.NewMoroDBClient(connectGrpc(t, firstGrpcServerEndpoint))
}

func connectGrpc(t *testing.T, endpoint string) *grpc.ClientConn {
	t.Helper()

	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, conn.Close())
	})
	return conn
}

// startIsolatedGrpcApp runs an instance with its own database and without the HTTP API
func startIsolatedGrpcApp(t *testing.T, name string) (testcontainers.Container, *grpc.ClientConn) {
	t.Helper()

	container, _, err := startApp(t.Context(), name, map[string]string{
		"MORODB_HTTP_ENABLED":               "false",
		"MORODB_OBJECT_STORAGE_BUCKET_NAME": "testbucket-" + name,
	})
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err)

	endpoint, err := grpcEndpoint(t.Context(), container)
	require.NoError(t, err)
	return container, connectGrpc(t, endpoint)
}

func requireGrpcError(t *testing.T, err error, code codes.Code, contains string) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, code, status.Code(err), err.Error())
	require.Contains(t, status.Convert(err).Message(), contains)
}

func grpcKeys(t *testing.T, keys ...string) []*morodbv1.Key {
	return lo.Map(keys, func(item string, _ int) *morodbv1.Key {
		return &morodbv1.Key{Keyspace: keyspaceName(t), Key: item}
	})
}

// grpcSet writes one or more keys of the keyspace of the test and returns the version
func grpcSet(t *testing.T, client morodbv1.MoroDBClient, values ...*morodbv1.KVSet) uint64 {
	t.Helper()
	for _, value := range values {
		if value.GetKeyspace() == "" {
			value.Keyspace = keyspaceName(t)
		}
	}

	res, err := client.SetKVs(t.Context(), &morodbv1.SetKVsRequest{Values: values})
	require.NoError(t, err)
	require.NotZero(t, res.GetVersion())
	return res.GetVersion()
}

func grpcSetKey(t *testing.T, client morodbv1.MoroDBClient, key string, value string) uint64 {
	t.Helper()
	return grpcSet(t, client, &morodbv1.KVSet{Key: key, Change: &morodbv1.KVSet_Value{Value: []byte(value)}})
}

func grpcDeleteKey(t *testing.T, client morodbv1.MoroDBClient, key string) uint64 {
	t.Helper()
	return grpcSet(t, client, &morodbv1.KVSet{Key: key, Change: &morodbv1.KVSet_IsDeleted{IsDeleted: true}})
}

func grpcGet(t *testing.T, client morodbv1.MoroDBClient, keys ...string) []*morodbv1.KV {
	t.Helper()
	res, err := client.GetKVs(t.Context(), &morodbv1.GetKVsRequest{Keys: grpcKeys(t, keys...)})
	require.NoError(t, err)
	return res.GetValues()
}

type grpcPage struct {
	kvs               []*morodbv1.KV
	continuationToken *string
	frozenSnapshot    *string
}

func grpcTryListPage(t *testing.T, client morodbv1.MoroDBClient, req *morodbv1.ListKVsRequest) (grpcPage, error) {
	t.Helper()

	stream, err := client.ListKVs(t.Context(), req)
	require.NoError(t, err)

	var page grpcPage
	for {
		res, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return page, nil
		}
		if err != nil {
			return page, err
		}
		require.Nil(t, page.continuationToken, "a value was sent after the token")
		page.kvs = append(page.kvs, res.GetValue())
		page.continuationToken = res.ContinuationToken
		page.frozenSnapshot = res.FrozenSnapshot
	}
}

func grpcListPage(t *testing.T, client morodbv1.MoroDBClient, req *morodbv1.ListKVsRequest) grpcPage {
	t.Helper()
	req.Keyspace = keyspaceName(t)

	page, err := grpcTryListPage(t, client, req)
	require.NoError(t, err)
	return page
}

func grpcTryList(t *testing.T, client morodbv1.MoroDBClient, req *morodbv1.ListKVsRequest) ([]*morodbv1.KV, error) {
	t.Helper()

	page, err := grpcTryListPage(t, client, req)
	return page.kvs, err
}

func grpcList(t *testing.T, client morodbv1.MoroDBClient, req *morodbv1.ListKVsRequest) []*morodbv1.KV {
	t.Helper()
	req.Keyspace = keyspaceName(t)

	kvs, err := grpcTryList(t, client, req)
	require.NoError(t, err)
	return kvs
}

func grpcKeyNames(kvs []*morodbv1.KV) []string {
	return lo.Map(kvs, func(item *morodbv1.KV, _ int) string {
		return item.GetKey()
	})
}

func requireGrpcKV(t *testing.T, kv *morodbv1.KV, key string, version uint64, value string) {
	t.Helper()
	require.Equal(t, keyspaceName(t), kv.GetKeyspace())
	require.Equal(t, key, kv.GetKey())
	require.Equal(t, version, kv.GetVersion())
	require.Equal(t, value, string(kv.GetValue()))
}

type grpcWatch struct {
	stream grpc.ServerStreamingClient[morodbv1.WatchKVsResponse]
	cancel context.CancelFunc
}

// newGrpcWatch returns once the watch is active, which is when the headers are received
func newGrpcWatch(t *testing.T, client morodbv1.MoroDBClient, req *morodbv1.WatchKVsRequest) *grpcWatch {
	t.Helper()

	// so that a missing change fails the test instead of blocking it
	ctx, cancel := context.WithTimeout(t.Context(), 2*watchTimeout)
	t.Cleanup(cancel)

	// a message contains all changes since the last one, so it can be bigger than the default limit
	stream, err := client.WatchKVs(ctx, req, grpc.MaxCallRecvMsgSize(math.MaxInt32))
	require.NoError(t, err)

	header, err := stream.Header()
	require.NoError(t, err)
	require.NotNil(t, header, "the stream ended without headers")
	return &grpcWatch{stream: stream, cancel: cancel}
}

// take waits for the expected number of changes in the keyspace of the test and returns them by key
func (w *grpcWatch) take(t *testing.T, expected int) map[string]*morodbv1.WatchedKV {
	t.Helper()

	result := make(map[string]*morodbv1.WatchedKV, expected)
	for len(result) < expected {
		res, err := w.stream.Recv()
		require.NoError(t, err)
		require.NotEmpty(t, res.GetValues())

		for _, change := range res.GetValues() {
			// watching everything includes the changes of other tests
			if change.GetKeyspace() != keyspaceName(t) {
				continue
			}
			require.NotContains(t, result, change.GetKey())
			result[change.GetKey()] = change
		}
	}
	require.Len(t, result, expected)
	return result
}

func requireGrpcChange(t *testing.T, change *morodbv1.WatchedKV, version uint64, value string) {
	t.Helper()
	require.NotNil(t, change)
	require.Equal(t, version, change.GetVersion())
	require.False(t, change.GetIsDeleted())
	require.Equal(t, value, string(change.GetValue()))
}

func requireGrpcDeleted(t *testing.T, change *morodbv1.WatchedKV, version uint64) {
	t.Helper()
	require.NotNil(t, change)
	require.Equal(t, version, change.GetVersion())
	require.True(t, change.GetIsDeleted())
	require.Empty(t, change.GetValue())
}

func requireWithinHour(t *testing.T, expiresAt time.Time) {
	t.Helper()
	require.WithinDuration(t, time.Now().Add(time.Hour), expiresAt, 5*time.Minute)
}
