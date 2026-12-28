package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

// grpcSetConcurrently sends all requests at the same time, alternating between the clients
func grpcSetConcurrently(t *testing.T, requests []*morodbv1.SetKVsRequest, clients ...morodbv1.MoroDBClient) ([]uint64, []error) {
	t.Helper()

	versions := make([]uint64, len(requests))
	errs := make([]error, len(requests))

	var wg sync.WaitGroup
	for i, req := range requests {
		wg.Go(func() {
			res, err := clients[i%len(clients)].SetKVs(t.Context(), req)
			versions[i], errs[i] = res.GetVersion(), err
		})
	}
	wg.Wait()
	return versions, errs
}

func TestGrpc_Set_MultipleKeyspaces(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	other := keyspaceName(t) + "_plus"

	// larger than what float64 can represent
	value := `{"big":9007199254740993}`
	existing := grpcSetKey(t, first, "existing", `{"n":1}`)
	version := grpcSet(t, second,
		&morodbv1.KVSet{Key: "new", Change: &morodbv1.KVSet_Value{Value: []byte(value)}},
		&morodbv1.KVSet{Key: "existing", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":2}`)}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: existing}},
		&morodbv1.KVSet{Keyspace: other, Key: "new", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":3}`)}},
	)
	require.Greater(t, version, existing)

	kvs := grpcGet(t, first, "new", "existing")
	require.Len(t, kvs, 2)
	requireGrpcKV(t, kvs[0], "existing", version, `{"n":2}`)
	requireGrpcKV(t, kvs[1], "new", version, value)

	res, err := first.GetKVs(t.Context(), &morodbv1.GetKVsRequest{Keys: []*morodbv1.Key{{Keyspace: other, Key: "new"}}})
	require.NoError(t, err)
	require.Len(t, res.GetValues(), 1)
	require.Equal(t, version, res.GetValues()[0].GetVersion())
	require.Equal(t, `{"n":3}`, string(res.GetValues()[0].GetValue()))
}

func TestGrpc_Set_VersionMismatch(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	set := func(expected uint64, isDeleted bool) error {
		kv := &morodbv1.KVSet{Keyspace: keyspaceName(t), Key: "key", Change: &morodbv1.KVSet_IsDeleted{IsDeleted: true}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: expected}}
		if !isDeleted {
			kv.Change = &morodbv1.KVSet_Value{Value: []byte(`{"n":2}`)}
		}
		_, err := second.SetKVs(t.Context(), &morodbv1.SetKVsRequest{Values: []*morodbv1.KVSet{kv}})
		return err
	}

	requireGrpcError(t, set(1, false), codes.FailedPrecondition, "does not exist")

	created := grpcSet(t, first, &morodbv1.KVSet{Key: "key", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":1}`)}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: 0}})
	requireGrpcError(t, set(0, false), codes.FailedPrecondition, "already exists")

	current := grpcSetKey(t, first, "key", `{"n":1}`)
	require.Greater(t, current, created)
	requireGrpcError(t, set(created, false), codes.FailedPrecondition, "differs from the current version")
	requireGrpcError(t, set(created, true), codes.FailedPrecondition, "differs from the current version")

	// nothing was written
	kvs := grpcGet(t, first, "key")
	require.Len(t, kvs, 1)
	requireGrpcKV(t, kvs[0], "key", current, `{"n":1}`)

	// a deleted key can be created again
	require.NoError(t, set(current, true))
	require.Empty(t, grpcGet(t, first, "key"))
	require.NoError(t, set(0, false))
}

func TestGrpc_Set_Atomic(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	existing := grpcSetKey(t, first, "existing", `{"n":1}`)
	removed := grpcSetKey(t, first, "removed", `{"n":1}`)

	ks := keyspaceName(t)
	values := []*morodbv1.KVSet{
		{Keyspace: ks, Key: "new", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":2}`)}},
		{Keyspace: ks, Key: "removed", Change: &morodbv1.KVSet_IsDeleted{IsDeleted: true}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: removed}},
		{Keyspace: ks, Key: "existing", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":2}`)}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: 0}},
	}

	// a single mismatch rejects all changes
	_, err := second.SetKVs(t.Context(), &morodbv1.SetKVsRequest{Values: values})
	requireGrpcError(t, err, codes.FailedPrecondition, "already exists")

	kvs := grpcGet(t, first, "existing", "new", "removed")
	require.Len(t, kvs, 2)
	requireGrpcKV(t, kvs[0], "existing", existing, `{"n":1}`)
	requireGrpcKV(t, kvs[1], "removed", removed, `{"n":1}`)

	values[2].Expected = &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: existing}
	version := grpcSet(t, second, values...)

	kvs = grpcGet(t, first, "existing", "new", "removed")
	require.Len(t, kvs, 2)
	requireGrpcKV(t, kvs[0], "existing", version, `{"n":2}`)
	requireGrpcKV(t, kvs[1], "new", version, `{"n":2}`)
}

// only one of many concurrent writers can create a key, even when they use different instances
func TestGrpc_Set_ConcurrentConditional(t *testing.T) {
	t.Parallel()

	requests := make([]*morodbv1.SetKVsRequest, 10)
	for i := range requests {
		requests[i] = &morodbv1.SetKVsRequest{Values: []*morodbv1.KVSet{
			{Keyspace: keyspaceName(t), Key: "key", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":1}`)}, Expected: &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: 0}},
		}}
	}
	_, errs := grpcSetConcurrently(t, requests, newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance))

	winners := 0
	for _, err := range errs {
		if err == nil {
			winners++
			continue
		}
		requireGrpcError(t, err, codes.FailedPrecondition, "already exists")
	}
	require.Equal(t, 1, winners)
}

// batches are shared by all callers of an instance and fail as a whole, so this has its own one
func TestGrpc_Set_Batch(t *testing.T) {
	t.Parallel()

	_, conn := startIsolatedGrpcApp(t, "grpc-batch")
	requireGrpcHealthy(t, conn)
	client := morodbv1.NewMoroDBClient(conn)

	requests := make([]*morodbv1.SetKVsRequest, 10)
	for i := range requests {
		requests[i] = &morodbv1.SetKVsRequest{
			Batch: true,
			Values: []*morodbv1.KVSet{
				{Keyspace: keyspaceName(t), Key: fmt.Sprintf("key%d", i), Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":1}`)}},
			},
		}
	}
	versions, errs := grpcSetConcurrently(t, requests, client)
	require.NoError(t, errors.Join(errs...))

	kvs := grpcList(t, client, &morodbv1.ListKVsRequest{})
	require.Len(t, kvs, len(requests))
	for i, kv := range kvs {
		requireGrpcKV(t, kv, fmt.Sprintf("key%d", i), versions[i], `{"n":1}`)
	}

	requests[0].Values[0].Expected = &morodbv1.KVSet_ExpectedVersion{ExpectedVersion: 1}
	_, err := client.SetKVs(t.Context(), requests[0])
	requireGrpcError(t, err, codes.InvalidArgument, "batch does not support")
}

func TestGrpc_Set_ExpiresAt(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	value := []byte(`{"n":1}`)

	// the precision is in seconds, so the nanoseconds are dropped
	expiresAt := time.Now().UTC().Add(time.Hour)
	grpcSet(t, first,
		&morodbv1.KVSet{Key: "never", Change: &morodbv1.KVSet_Value{Value: value}},
		&morodbv1.KVSet{Key: "past", Change: &morodbv1.KVSet_Value{Value: value}, Expires: &morodbv1.KVSet_ExpiresAt{ExpiresAt: timestamppb.New(time.Now().Add(-time.Hour))}},
		&morodbv1.KVSet{Key: "time", Change: &morodbv1.KVSet_Value{Value: value}, Expires: &morodbv1.KVSet_ExpiresAt{ExpiresAt: timestamppb.New(expiresAt)}},
		&morodbv1.KVSet{Key: "ttl", Change: &morodbv1.KVSet_Value{Value: value}, Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 3600}},
	)

	// all reads return the same expiry, and omit the expired key
	actual := make(map[string][]*timestamppb.Timestamp)
	keys := []string{"never", "past", "time", "ttl"}
	for _, kv := range grpcGet(t, second, keys...) {
		actual[kv.GetKey()] = append(actual[kv.GetKey()], kv.GetExpiresAt())
	}

	exist, err := second.ExistKVs(t.Context(), &morodbv1.ExistKVsRequest{Keys: grpcKeys(t, keys...)})
	require.NoError(t, err)
	for _, kv := range exist.GetKeys() {
		actual[kv.GetKey()] = append(actual[kv.GetKey()], kv.GetExpiresAt())
	}

	for _, kv := range grpcList(t, second, &morodbv1.ListKVsRequest{}) {
		actual[kv.GetKey()] = append(actual[kv.GetKey()], kv.GetExpiresAt())
	}

	require.Len(t, actual, 3)
	for _, key := range []string{"never", "time", "ttl"} {
		require.Len(t, actual[key], 3, key)
	}
	for i := range 3 {
		require.Nil(t, actual["never"][i])
		require.True(t, expiresAt.Truncate(time.Second).Equal(actual["time"][i].AsTime()))
		requireWithinHour(t, actual["ttl"][i].AsTime())
	}

	// a write without an expiry removes it
	grpcSetKey(t, second, "time", `{"n":2}`)
	require.Nil(t, grpcGet(t, first, "time")[0].GetExpiresAt())
}

func TestGrpc_Set_Expires(t *testing.T) {
	t.Parallel()

	grpcSet(t, newGrpcClient(t, firstInstance), &morodbv1.KVSet{
		Key: "key", Change: &morodbv1.KVSet_Value{Value: []byte(`{"n":1}`)}, Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 2},
	})

	second := newGrpcClient(t, secondInstance)
	deadline := time.Now().Add(time.Minute)
	for len(grpcGet(t, second, "key")) != 0 {
		require.True(t, time.Now().Before(deadline), "the key must expire")
		time.Sleep(500 * time.Millisecond)
	}
}

func TestGrpc_Set_WriteTimestamp(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	grpcSetKey(t, first, "key", string(toJson(t, map[string]any{"at": writetimestamp.Build()})))

	value := grpcGet(t, first, "key")[0].GetValue()
	require.Equal(t, string(value), string(grpcGet(t, second, "key")[0].GetValue()))

	at := fromJson[struct {
		At time.Time `json:"at"`
	}](t, bytes.NewReader(value)).At
	require.WithinDuration(t, time.Now(), at, 5*time.Minute)
}

func TestGrpc_Set_LargeValue(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	value := toJson(t, map[string]any{"v": strings.Repeat("a", 15<<20)})
	grpcSet(t, first, &morodbv1.KVSet{Key: "key", Change: &morodbv1.KVSet_Value{Value: value}})

	// more than what a client accepts by default
	req := &morodbv1.GetKVsRequest{Keys: grpcKeys(t, "key")}
	_, err := second.GetKVs(t.Context(), req)
	requireGrpcError(t, err, codes.ResourceExhausted, "larger than max")

	res, err := second.GetKVs(t.Context(), req, grpc.MaxCallRecvMsgSize(32<<20))
	require.NoError(t, err)
	require.Len(t, res.GetValues(), 1)
	// not require.Equal, as it would print both values
	require.True(t, bytes.Equal(value, res.GetValues()[0].GetValue()))

	_, err = first.SetKVs(t.Context(), &morodbv1.SetKVsRequest{Values: []*morodbv1.KVSet{
		{Keyspace: keyspaceName(t), Key: "key", Change: &morodbv1.KVSet_Value{Value: toJson(t, map[string]any{"v": strings.Repeat("a", 16<<20)})}},
	}})
	requireGrpcError(t, err, codes.InvalidArgument, "value too large")
}

// both APIs are for the same data
func TestGrpc_Set_SharedWithHttp(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)

	version := setKV(t, secondInstance, "http", map[string]any{"n": 1})
	kvs := grpcGet(t, client, "http")
	require.Len(t, kvs, 1)
	requireGrpcKV(t, kvs[0], "http", version, `{"n":1}`)

	grpcSetKey(t, client, "grpc", `{"n":2}`)
	res := newGetRequest(t, secondInstance, kvPath(t, "get", "grpc"))
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, `{"n":2}`, dumpBody(t, res))
}

func TestGrpc_Set_ExpectedPrecondition(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	set := func(value string, precondition string) error {
		_, err := second.SetKVs(t.Context(), &morodbv1.SetKVsRequest{Values: []*morodbv1.KVSet{
			{Keyspace: keyspaceName(t), Key: "key", Change: &morodbv1.KVSet_Value{Value: []byte(value)}, Expected: &morodbv1.KVSet_ExpectedPrecondition{ExpectedPrecondition: precondition}},
		}})
		return err
	}

	requireGrpcError(t, set(`{"n":2}`, "n = 1"), codes.FailedPrecondition, "does not exist")
	current := grpcSetKey(t, first, "key", `{"n":1}`)
	requireGrpcError(t, set(`{"n":2}`, "n = 2"), codes.FailedPrecondition, "does not match")

	kvs := grpcGet(t, first, "key")
	require.Len(t, kvs, 1)
	requireGrpcKV(t, kvs[0], "key", current, `{"n":1}`)

	require.NoError(t, set(`{"n":2}`, "n = 1"))
	require.Equal(t, `{"n":2}`, string(grpcGet(t, first, "key")[0].GetValue()))
}
