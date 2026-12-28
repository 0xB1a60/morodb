package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func TestGrpc_Patch(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	ks := keyspaceName(t)
	existing := grpcSetKey(t, second, "existing", `{"n":1,"legacy":true}`)

	req := &morodbv1.PatchKVsRequest{
		Patches: []*morodbv1.KVPatch{
			{Keyspace: ks, Key: "existing", Expected: &morodbv1.KVPatch_ExpectedVersion{ExpectedVersion: existing}, Ops: []*morodbv1.PatchOp{
				{Type: morodbv1.PatchOp_TYPE_INCREMENT, Path: "n", Value: []byte(`-5`)},
				{Type: morodbv1.PatchOp_TYPE_REMOVE, Path: "legacy"},
				{Type: morodbv1.PatchOp_TYPE_SET, Path: "phone", Value: []byte(`null`)},
			}},
			{Keyspace: ks, Key: "new", Ops: []*morodbv1.PatchOp{
				{Type: morodbv1.PatchOp_TYPE_SET, Path: "tags[0]", Value: []byte(`"a"`)},
			}},
		},
	}
	res, err := first.PatchKVs(t.Context(), req)
	require.NoError(t, err)
	require.Greater(t, res.GetVersion(), existing)
	require.Len(t, res.GetValues(), 2)
	requireGrpcKV(t, res.GetValues()[0], "existing", res.GetVersion(), `{"n":-4,"phone":null}`)
	require.JSONEq(t, `{"tags":["a"]}`, string(res.GetValues()[1].GetValue()))
	require.Nil(t, res.GetValues()[1].GetExpiresAt())
	requireGrpcKV(t, grpcGet(t, second, "existing")[0], "existing", res.GetVersion(), `{"n":-4,"phone":null}`)

	_, err = first.PatchKVs(t.Context(), req)
	requireGrpcError(t, err, codes.FailedPrecondition, "differs from the current version")

	_, err = first.PatchKVs(t.Context(), &morodbv1.PatchKVsRequest{Patches: []*morodbv1.KVPatch{
		{Keyspace: ks, Key: "new", Ops: []*morodbv1.PatchOp{{Type: morodbv1.PatchOp_TYPE_INCREMENT, Path: "tags", Value: []byte(`1`)}}},
	}})
	requireGrpcError(t, err, codes.FailedPrecondition, "does not fit")
}

func TestGrpc_TransactPatches(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	ks := keyspaceName(t)
	grpcSet(t, second, &morodbv1.KVSet{
		Key: "stock", Change: &morodbv1.KVSet_Value{Value: []byte(`{"left":1}`)}, Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 3600},
	})

	req := &morodbv1.TransactKVsRequest{
		Checks: []*morodbv1.KVCheck{
			{Keyspace: ks, Key: "stock", Expected: &morodbv1.KVCheck_ExpectedPrecondition{ExpectedPrecondition: "left > 0"}},
		},
		Writes: []*morodbv1.KVWrite{
			{Keyspace: ks, Key: "order", Change: &morodbv1.KVWrite_Value{Value: []byte(`{"item":"book"}`)}},
		},
		Patches: []*morodbv1.KVPatchWrite{
			{Keyspace: ks, Key: "stock", Ops: []*morodbv1.PatchOp{{Type: morodbv1.PatchOp_TYPE_INCREMENT, Path: "left", Value: []byte(`-1`)}}},
		},
		ReturnValues: true,
	}
	res, err := first.TransactKVs(t.Context(), req)
	require.NoError(t, err)
	require.Len(t, res.GetValues(), 2)
	requireGrpcKV(t, res.GetValues()[0], "order", res.GetVersion(), `{"item":"book"}`)
	require.Equal(t, `{"left":0}`, string(res.GetValues()[1].GetValue()))
	requireWithinHour(t, res.GetValues()[1].GetExpiresAt().AsTime()) // the patch keeps the expiry

	_, err = first.TransactKVs(t.Context(), req)
	requireGrpcError(t, err, codes.FailedPrecondition, "does not match")
}
