package service

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type watchDb struct {
	morodb.Database

	results []types.WatchResult
}

func (d *watchDb) WatchKVs(context.Context, types.WatchFilter, ...morodb.WatchOption) (<-chan types.WatchResult, error) {
	ch := make(chan types.WatchResult, len(d.results))
	for _, result := range d.results {
		ch <- result
	}
	close(ch)
	return ch, nil
}

// watchWithDefaultClient returns the responses received by a client with the default size limit
func watchWithDefaultClient(t *testing.T, results ...types.WatchResult) []*morodbv1.WatchKVsResponse {
	t.Helper()

	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	morodbv1.RegisterMoroDBServer(server, New(t.Context(), &watchDb{results: results}))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufconn", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	stream, err := morodbv1.NewMoroDBClient(conn).WatchKVs(t.Context(), &morodbv1.WatchKVsRequest{})
	require.NoError(t, err)

	var responses []*morodbv1.WatchKVsResponse
	for {
		res, err := stream.Recv()
		if err != nil {
			require.ErrorContains(t, err, "the database is closing")
			return responses
		}
		responses = append(responses, res)
	}
}

func TestWatchKVs_BigResultIsSplit(t *testing.T) {
	t.Parallel()

	const defaultMaxSize = 4 << 20

	snapshot := types.NewSnapshotRead(9, time.Now().UTC())
	text, err := types.EncodeSnapshotRead(snapshot)
	require.NoError(t, err)

	valuesOf := func(sizes ...int) []types.WatchedKV {
		values := make([]types.WatchedKV, 0, len(sizes))
		for i, size := range sizes {
			values = append(values, types.WatchedKV{
				Keyspace: "default", Key: "key", Version: uint64(i + 1), Value: []byte(strings.Repeat("a", size)),
			})
		}
		return values
	}

	for name, tc := range map[string]struct {
		values    []types.WatchedKV
		responses int
	}{
		"small":         {valuesOf(1, 2, 3), 1},
		"only snapshot": {nil, 1},
		"big":           {valuesOf(3<<20, 2<<20, 1<<20, 3<<20), 3},
		"many":          {valuesOf(make([]int, 300_000)...), 2},
		// it fits, but not together with the snapshot
		"barely fits": {valuesOf(defaultMaxSize - 50), 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			responses := watchWithDefaultClient(t, types.WatchResult{Values: tc.values, Snapshot: &snapshot})
			require.Len(t, responses, tc.responses)

			var version uint64
			for i, res := range responses {
				for _, kv := range res.GetValues() {
					version++
					require.Equal(t, version, kv.GetVersion())
				}

				if i == len(responses)-1 {
					require.Equal(t, text, res.GetSnapshot())
				} else {
					require.Nil(t, res.Snapshot, "a client would miss the rest of the values")
				}
			}
			require.Len(t, tc.values, int(version))
		})
	}
}

func TestWatchKVs_NoSnapshot(t *testing.T) {
	t.Parallel()

	responses := watchWithDefaultClient(t, types.WatchResult{Values: []types.WatchedKV{{Keyspace: "default", Key: "key", Version: 1}}})
	require.Len(t, responses, 1)
	require.Len(t, responses[0].GetValues(), 1)
	require.Nil(t, responses[0].Snapshot)
}
