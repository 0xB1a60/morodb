package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

// requireSnapshotIsolation checks that changes after the snapshot are visible only without it
func requireSnapshotIsolation(t *testing.T, newSnapshot func(client morodbv1.MoroDBClient) *morodbv1.Snapshot) *morodbv1.Snapshot {
	t.Helper()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	for _, key := range []string{"a", "b", "c"} {
		grpcSetKey(t, first, key, `{"n":1}`)
	}

	snapshot := newSnapshot(first)
	require.NotEmpty(t, snapshot.GetId())

	page := grpcList(t, first, &morodbv1.ListKVsRequest{Limit: 1, Snapshot: snapshot})
	require.Equal(t, []string{"a"}, grpcKeyNames(page))

	grpcSetKey(t, second, "b", `{"n":2}`)
	grpcDeleteKey(t, second, "c")
	grpcSetKey(t, second, "d", `{"n":2}`)

	// a snapshot is not bound to the instance that created it
	for _, client := range []morodbv1.MoroDBClient{first, second} {
		kvs := grpcList(t, client, &morodbv1.ListKVsRequest{StartKey: new("a"), Snapshot: snapshot})
		require.Equal(t, []string{"b", "c"}, grpcKeyNames(kvs))
		for _, kv := range kvs {
			require.Equal(t, `{"n":1}`, string(kv.GetValue()))
		}
	}

	kvs := grpcList(t, first, &morodbv1.ListKVsRequest{})
	require.Equal(t, []string{"a", "b", "d"}, grpcKeyNames(kvs))
	require.Equal(t, `{"n":2}`, string(kvs[1].GetValue()))
	return snapshot
}

func TestGrpc_SnapshotRead(t *testing.T) {
	t.Parallel()

	snapshot := requireSnapshotIsolation(t, func(client morodbv1.MoroDBClient) *morodbv1.Snapshot {
		res, err := client.NewSnapshotRead(t.Context(), &morodbv1.NewSnapshotReadRequest{})
		require.NoError(t, err)
		return res.GetSnapshot()
	})
	require.False(t, snapshot.GetFrozen())

	client := newGrpcClient(t, secondInstance)
	res, err := client.GetSnapshotRead(t.Context(), &morodbv1.GetSnapshotReadRequest{Id: snapshot.GetId()})
	require.NoError(t, err)
	require.Equal(t, snapshot.GetId(), res.GetSnapshot().GetId())
	require.False(t, res.GetSnapshot().GetFrozen())
}

func TestGrpc_SnapshotFreeze(t *testing.T) {
	t.Parallel()

	snapshot := requireSnapshotIsolation(t, func(client morodbv1.MoroDBClient) *morodbv1.Snapshot {
		res, err := client.NewSnapshotFreeze(t.Context(), &morodbv1.NewSnapshotFreezeRequest{})
		require.NoError(t, err)
		return res.GetSnapshot()
	})
	require.True(t, snapshot.GetFrozen())

	for _, si := range []serverInstance{firstInstance, secondInstance} {
		client := newGrpcClient(t, si)

		res, err := client.GetSnapshotFreeze(t.Context(), &morodbv1.GetSnapshotFreezeRequest{Id: snapshot.GetId()})
		require.NoError(t, err)
		require.Equal(t, snapshot.GetId(), res.GetSnapshot().GetId())
		require.True(t, res.GetSnapshot().GetFrozen())

		_, err = client.GetSnapshotRead(t.Context(), &morodbv1.GetSnapshotReadRequest{Id: snapshot.GetId()})
		require.NoError(t, err)

		// it was used on both instances, so both hold it
		req := &morodbv1.RemoveSnapshotFreezeRequest{Id: snapshot.GetId()}
		_, err = client.RemoveSnapshotFreeze(t.Context(), req)
		require.NoError(t, err)

		_, err = client.RemoveSnapshotFreeze(t.Context(), req)
		requireGrpcError(t, err, codes.InvalidArgument, "not found")
	}
}
