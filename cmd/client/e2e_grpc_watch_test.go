package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func watchKeyspaceRequest(t *testing.T) *morodbv1.WatchKVsRequest {
	return &morodbv1.WatchKVsRequest{Target: &morodbv1.WatchKVsRequest_Keyspace{Keyspace: keyspaceName(t)}}
}

func TestGrpc_Watch_Keyspace(t *testing.T) {
	t.Parallel()

	clients := []morodbv1.MoroDBClient{newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)}
	w := newGrpcWatch(t, clients[0], watchKeyspaceRequest(t))

	versions := make(map[string]uint64, 10)
	for i := range 10 {
		key := fmt.Sprintf("key%d", i)
		// both the changes of this instance and of others are received
		versions[key] = grpcSetKey(t, clients[i%2], key, fmt.Sprintf(`{"key":"%s"}`, key))

		// spread the changes over multiple messages
		if i%4 == 0 {
			time.Sleep(time.Second)
		}
	}

	for key, change := range w.take(t, 10) {
		requireGrpcChange(t, change, versions[key], fmt.Sprintf(`{"key":"%s"}`, key))
		require.Nil(t, change.GetExpiresAt())
	}

	for i := range 5 {
		key := fmt.Sprintf("key%d", i)
		versions[key] = grpcDeleteKey(t, clients[1], key)
	}
	for key, change := range w.take(t, 5) {
		requireGrpcDeleted(t, change, versions[key])
	}
}

func TestGrpc_Watch_Keys(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	w := newGrpcWatch(t, first, &morodbv1.WatchKVsRequest{
		Target: &morodbv1.WatchKVsRequest_Keys{Keys: &morodbv1.WatchKeys{Keys: grpcKeys(t, "a", "b")}},
	})

	// written before the others, so it would be received with or before them
	grpcSetKey(t, first, "other", `{"n":3}`)
	a := grpcSetKey(t, second, "a", `{"n":1}`)
	b := grpcSetKey(t, first, "b", `{"n":2}`)

	changes := w.take(t, 2)
	requireGrpcChange(t, changes["a"], a, `{"n":1}`)
	requireGrpcChange(t, changes["b"], b, `{"n":2}`)

	a = grpcDeleteKey(t, second, "a")
	requireGrpcDeleted(t, w.take(t, 1)["a"], a)
}

func TestGrpc_Watch_IncludeInitial(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)
	b := grpcSetKey(t, client, "b", `{"n":2}`)
	a := grpcSetKey(t, client, "a", `{"n":1}`)

	w := newGrpcWatch(t, client, &morodbv1.WatchKVsRequest{
		Target:         &morodbv1.WatchKVsRequest_Keys{Keys: &morodbv1.WatchKeys{Keys: grpcKeys(t, "b", "missing", "a")}},
		IncludeInitial: new(true),
	})

	initial, err := w.stream.Recv()
	require.NoError(t, err)
	require.Len(t, initial.GetValues(), 2)
	requireGrpcChange(t, initial.GetValues()[0], a, `{"n":1}`)
	requireGrpcChange(t, initial.GetValues()[1], b, `{"n":2}`)

	missing := grpcSetKey(t, client, "missing", `{"n":3}`)
	requireGrpcChange(t, w.take(t, 1)["missing"], missing, `{"n":3}`)
}

func TestGrpc_Watch_Resume(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	target := &morodbv1.WatchKVsRequest_Keys{Keys: &morodbv1.WatchKeys{Keys: grpcKeys(t, "a", "b")}}
	w := newGrpcWatch(t, first, &morodbv1.WatchKVsRequest{Target: target, IncludeInitial: new(true)})

	initial, err := w.stream.Recv()
	require.NoError(t, err)
	require.Empty(t, initial.GetValues())
	require.NotEmpty(t, initial.GetSnapshot())
	w.cancel()

	a := grpcSetKey(t, first, "a", `{"n":1}`)
	grpcSetKey(t, first, "other", `{"n":1}`)
	b := grpcSetKey(t, second, "b", `{"n":2}`)

	resumed := newGrpcWatch(t, second, &morodbv1.WatchKVsRequest{Target: target, Snapshot: initial.Snapshot})
	changes := resumed.take(t, 2)
	requireGrpcChange(t, changes["a"], a, `{"n":1}`)
	requireGrpcChange(t, changes["b"], b, `{"n":2}`)

	a = grpcDeleteKey(t, first, "a")
	requireGrpcDeleted(t, resumed.take(t, 1)["a"], a)
}

func TestGrpc_Watch_Filter(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	req := watchKeyspaceRequest(t)
	req.Filter = new("n > 10")
	w := newGrpcWatch(t, first, req)

	grpcSetKey(t, first, "low", `{"n":10}`)
	version := grpcSetKey(t, first, "high", `{"n":11}`)
	requireGrpcChange(t, w.take(t, 1)["high"], version, `{"n":11}`)

	// the filter is on the new value, not on the previous one
	grpcSetKey(t, first, "high", `{"n":1}`)
	version = grpcSetKey(t, second, "low", `{"n":12}`)
	requireGrpcChange(t, w.take(t, 1)["low"], version, `{"n":12}`)
}

// not parallel: it receives the changes of every test, the floods of the slow client tests would drop it as too slow
func TestGrpc_Watch_All(t *testing.T) {
	client := newGrpcClient(t, secondInstance)
	marker := generateKeyName()
	w := newGrpcWatch(t, client, &morodbv1.WatchKVsRequest{})
	filtered := newGrpcWatch(t, client, &morodbv1.WatchKVsRequest{Filter: new(fmt.Sprintf(`marker = "%s"`, marker))})

	// without the marker it is received only by the first one
	ignored := grpcSetKey(t, client, "ignored", `{"n":1}`)
	requireGrpcChange(t, w.take(t, 1)["ignored"], ignored, `{"n":1}`)

	value := fmt.Sprintf(`{"marker":"%s"}`, marker)
	version := grpcSetKey(t, client, "key", value)
	requireGrpcChange(t, w.take(t, 1)["key"], version, value)
	requireGrpcChange(t, filtered.take(t, 1)["key"], version, value)
}

func TestGrpc_Watch_ExpiresAt(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)
	w := newGrpcWatch(t, client, watchKeyspaceRequest(t))

	version := grpcSet(t, client, &morodbv1.KVSet{
		Key: "key", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":1}`)}, Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 3600},
	})
	change := w.take(t, 1)["key"]
	requireGrpcChange(t, change, version, `{"n":1}`)
	requireWithinHour(t, change.GetExpiresAt().AsTime())
}

func TestGrpc_Watch_KeyExpires(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	// long enough for the watch to start before the key expires, as nothing is sent for one that already has
	version := grpcSet(t, second, &morodbv1.KVSet{
		Key: "key", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":1}`)}, Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 20},
	})

	// expires without being changed after the watch has started
	w := newGrpcWatch(t, first, &morodbv1.WatchKVsRequest{
		Target: &morodbv1.WatchKVsRequest_Keys{Keys: &morodbv1.WatchKeys{Keys: grpcKeys(t, "key")}},
	})
	requireGrpcDeleted(t, w.take(t, 1)["key"], version)
}

// a client that leaves must not affect the others
func TestGrpc_Watch_Disconnect(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)
	staying := newGrpcWatch(t, client, watchKeyspaceRequest(t))
	leaving := newGrpcWatch(t, client, watchKeyspaceRequest(t))

	version := grpcSetKey(t, client, "key", `{"n":1}`)
	requireGrpcChange(t, staying.take(t, 1)["key"], version, `{"n":1}`)
	requireGrpcChange(t, leaving.take(t, 1)["key"], version, `{"n":1}`)

	leaving.cancel()
	_, err := leaving.stream.Recv()
	requireGrpcError(t, err, codes.Canceled, "")

	version = grpcSetKey(t, client, "key", `{"n":2}`)
	requireGrpcChange(t, staying.take(t, 1)["key"], version, `{"n":2}`)
}

// A client that does not take its changes quickly enough is dropped by the watcher with ErrCannotKeepUp.
// It is returned to the client as an Internal error (and logged as one), it must be Unavailable like
// the other "the client is too slow" case
func TestGrpc_Watch_SlowClient(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)

	// a fixed flow control window, so the server cannot send much more than the client has read
	conn, err := grpc.NewClient(firstGrpcServerEndpoint, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithInitialWindowSize(64<<10), grpc.WithInitialConnWindowSize(64<<10))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	w := newGrpcWatch(t, morodbv1.NewMoroDBClient(conn), watchKeyspaceRequest(t))

	// nothing is read while more changes are written than the connection can hold,
	// all of them sooner than the send timeout, so the watch is dropped by the watcher and not by the timeout
	start := time.Now()
	value := fmt.Sprintf(`{"v":"%s"}`, strings.Repeat("a", 2<<20))
	for i := range 20 {
		grpcSetKey(t, client, fmt.Sprintf("key%d", i), value)
	}
	require.Less(t, time.Since(start), sendTimeout, "the changes were written slower than the send timeout")

	for {
		_, err = w.stream.Recv()
		if err != nil {
			requireGrpcError(t, err, codes.Unavailable, "too slow")
			return
		}
	}
}
