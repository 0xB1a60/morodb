package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

// requireGrpcSnapshotPages lists in pages of 1, on both instances and with changes in between.
// It returns the frozen snapshot of the first page.
func requireGrpcSnapshotPages(t *testing.T, mode morodbv1.SnapshotMode) string {
	t.Helper()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	for _, key := range []string{"a", "b", "c"} {
		grpcSetKey(t, first, key, `{"n":1}`)
	}

	page := grpcListPage(t, first, &morodbv1.ListKVsRequest{Limit: 1, SnapshotMode: mode})
	require.Equal(t, []string{"a"}, grpcKeyNames(page.kvs))
	require.NotNil(t, page.continuationToken)
	frozenSnapshot := page.frozenSnapshot

	grpcSetKey(t, second, "b", `{"n":2}`)
	grpcDeleteKey(t, second, "c")
	grpcSetKey(t, second, "d", `{"n":2}`)

	// a snapshot is not bound to the instance that created it
	page = grpcListPage(t, second, &morodbv1.ListKVsRequest{Limit: 1, SnapshotMode: mode, ContinuationToken: page.continuationToken})
	require.Equal(t, []string{"b"}, grpcKeyNames(page.kvs))
	require.Equal(t, `{"n":1}`, string(page.kvs[0].GetValue()))
	require.NotNil(t, page.continuationToken)
	require.Equal(t, frozenSnapshot, page.frozenSnapshot)

	page = grpcListPage(t, second, &morodbv1.ListKVsRequest{SnapshotMode: mode, ContinuationToken: page.continuationToken})
	require.Equal(t, []string{"c"}, grpcKeyNames(page.kvs))
	require.Equal(t, `{"n":1}`, string(page.kvs[0].GetValue()))
	require.Nil(t, page.continuationToken)
	require.Nil(t, page.frozenSnapshot)

	kvs := grpcList(t, first, &morodbv1.ListKVsRequest{})
	require.Equal(t, []string{"a", "b", "d"}, grpcKeyNames(kvs))
	require.Equal(t, `{"n":2}`, string(kvs[1].GetValue()))

	if frozenSnapshot == nil {
		return ""
	}
	return *frozenSnapshot
}

func TestGrpc_SnapshotRead(t *testing.T) {
	t.Parallel()

	require.Empty(t, requireGrpcSnapshotPages(t, morodbv1.SnapshotMode_SNAPSHOT_MODE_READ))
}

func TestGrpc_SnapshotFreeze(t *testing.T) {
	t.Parallel()

	snapshot := requireGrpcSnapshotPages(t, morodbv1.SnapshotMode_SNAPSHOT_MODE_FREEZE)
	require.NotEmpty(t, snapshot)

	// the last page released it on the second instance, the first one still holds it
	req := &morodbv1.RemoveSnapshotFreezeRequest{Snapshot: snapshot}
	_, err := newGrpcClient(t, secondInstance).RemoveSnapshotFreeze(t.Context(), req)
	requireGrpcError(t, err, codes.InvalidArgument, "not found")

	first := newGrpcClient(t, firstInstance)
	_, err = first.RemoveSnapshotFreeze(t.Context(), req)
	require.NoError(t, err)
	_, err = first.RemoveSnapshotFreeze(t.Context(), req)
	requireGrpcError(t, err, codes.InvalidArgument, "not found")
}

func TestGrpc_ContinuationToken(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)
	for _, key := range []string{"a", "b", "c"} {
		grpcSetKey(t, client, key, `{"n":1}`)
	}

	page := grpcListPage(t, client, &morodbv1.ListKVsRequest{Limit: 2})
	require.Equal(t, []string{"a", "b"}, grpcKeyNames(page.kvs))
	require.NotNil(t, page.continuationToken)
	require.Nil(t, page.frozenSnapshot)

	// the tokens are the same for all transports
	require.Len(t, listKVs(t, firstInstance, "continuation-token="+*page.continuationToken).Values, 1)

	_, err := grpcTryList(t, client, &morodbv1.ListKVsRequest{
		Keyspace: keyspaceName(t), ContinuationToken: page.continuationToken, SnapshotMode: morodbv1.SnapshotMode_SNAPSHOT_MODE_READ,
	})
	requireGrpcError(t, err, codes.InvalidArgument, "not for a snapshot listing")

	page = grpcListPage(t, client, &morodbv1.ListKVsRequest{Limit: 2, ContinuationToken: page.continuationToken})
	require.Equal(t, []string{"c"}, grpcKeyNames(page.kvs))
	require.Nil(t, page.continuationToken)
}
