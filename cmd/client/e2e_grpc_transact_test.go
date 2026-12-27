package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func TestGrpc_Transact(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	ks := keyspaceName(t)

	req := &morodbv1.TransactKVsRequest{
		Checks: []*morodbv1.KVCheck{
			{Keyspace: ks, Key: "customer", Expected: &morodbv1.KVCheck_ExpectedPrecondition{ExpectedPrecondition: `status = "active"`}},
			{Keyspace: ks, Key: "team", Expected: &morodbv1.KVCheck_MustExist{MustExist: true}},
			{Keyspace: ks, Key: "order", Expected: &morodbv1.KVCheck_ExpectedVersion{ExpectedVersion: 0}},
		},
		Writes: []*morodbv1.KVWrite{
			{Keyspace: ks, Key: "order", Change: &morodbv1.KVWrite_Value{Value: []byte(`{"customer":"alice"}`)},
				Expires: &morodbv1.KVWrite_TtlSeconds{TtlSeconds: 3600}},
			{Keyspace: ks, Key: "draft", Change: &morodbv1.KVWrite_IsDeleted{IsDeleted: true}},
		},
	}

	grpcSetKey(t, second, "customer", `{"status":"inactive"}`)
	draft := grpcSetKey(t, second, "draft", `{"n":1}`)

	_, err := first.TransactKVs(t.Context(), req)
	requireGrpcError(t, err, codes.FailedPrecondition, "/customer: ")
	requireGrpcError(t, err, codes.FailedPrecondition, "/team: ")

	// nothing was written
	kvs := grpcGet(t, second, "order", "draft")
	require.Len(t, kvs, 1)
	requireGrpcKV(t, kvs[0], "draft", draft, `{"n":1}`)

	customer := grpcSetKey(t, second, "customer", `{"status":"active"}`)
	grpcSetKey(t, second, "team", `{"n":1}`)

	res, err := first.TransactKVs(t.Context(), req)
	require.NoError(t, err)
	require.Greater(t, res.GetVersion(), customer)

	// a key that is only checked is not written
	kvs = grpcGet(t, second, "customer", "order", "draft")
	require.Len(t, kvs, 2)
	requireGrpcKV(t, kvs[0], "customer", customer, `{"status":"active"}`)
	require.Equal(t, "order", kvs[1].GetKey())
	require.Equal(t, res.GetVersion(), kvs[1].GetVersion())
	require.JSONEq(t, `{"customer":"alice"}`, string(kvs[1].GetValue()))
	requireWithinHour(t, kvs[1].GetExpiresAt().AsTime())

	_, err = first.TransactKVs(t.Context(), req)
	requireGrpcError(t, err, codes.FailedPrecondition, "already exists")
}
