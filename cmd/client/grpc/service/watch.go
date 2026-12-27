package service

import (
	"errors"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/cmd/client/listing"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func (s *Service) WatchKVs(req *morodbv1.WatchKVsRequest, stream grpc.ServerStreamingServer[morodbv1.WatchKVsResponse]) error {
	filter, err := toWatchFilter(req)
	if err != nil {
		return err
	}

	ctx := stream.Context()

	var opts []morodb.WatchOption
	if req.GetIncludeInitial() {
		opts = append(opts, morodb.WithWatchIncludeInitial())
	}

	if req.Snapshot != nil {
		snapshot, snapshotErr := listing.ParseSnapshot(req.GetSnapshot())
		if snapshotErr != nil {
			return snapshotErr
		}
		opts = append(opts, morodb.WithWatchSnapshot(*snapshot))
	}

	watchCh, err := s.db.WatchKVs(ctx, *filter, opts...)
	if err != nil {
		return err
	}

	// lets the client know that the watch is active, as there may be no changes for a long time
	if err = stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}

	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case <-s.shutdownCh:
			return status.Error(codes.Unavailable, "server is shutting down")
		case change, open := <-watchCh:
			if !open {
				if ctx.Err() != nil {
					return status.FromContextError(ctx.Err()).Err()
				}
				return status.Error(codes.Unavailable, "watch was closed, the database is closing")
			}

			if change.Err != nil {
				if errors.Is(change.Err, morodb.ErrCannotKeepUp) {
					return status.Error(codes.Unavailable, "watch was closed, the client is too slow")
				}
				return change.Err
			}

			if err = sendWatchResult(change, stream.Send); err != nil {
				return err
			}
		}
	}
}

// maxWatchResponseSize is below the 4 MiB that clients accept by default, with room for the snapshot
const maxWatchResponseSize = 4<<20 - 1<<10

// sendWatchResult splits the result over several responses when it is bigger than clients accept by default.
// Only the last one has the snapshot: a client that disconnects before it receives the values again.
// A value that is bigger by itself is sent alone
func sendWatchResult(result types.WatchResult, send func(*morodbv1.WatchKVsResponse) error) error {
	var snapshot *string
	if result.Snapshot != nil {
		text, err := types.EncodeSnapshotRead(*result.Snapshot)
		if err != nil {
			return fmt.Errorf("encoding snapshot: %w", err)
		}
		snapshot = &text
	}

	res := &morodbv1.WatchKVsResponse{}
	size := 0
	flush := func() error {
		if err := send(res); err != nil {
			return err
		}
		res = &morodbv1.WatchKVsResponse{}
		size = 0
		return nil
	}

	for _, item := range result.Values {
		kv := &morodbv1.WatchedKV{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     item.Value,
			Version:   item.Version,
			IsDeleted: item.IsDeleted,
			ExpiresAt: toTimestamp(item.ExpiresAt),
		}

		// the tag of the field takes one byte
		kvSize := 1 + protowire.SizeBytes(proto.Size(kv))
		if len(res.GetValues()) != 0 && size+kvSize > maxWatchResponseSize {
			if err := flush(); err != nil {
				return err
			}
		}
		res.Values = append(res.Values, kv)
		size += kvSize
	}

	if snapshot != nil && size > maxWatchResponseSize {
		if err := flush(); err != nil {
			return err
		}
	}
	res.Snapshot = snapshot
	return flush()
}

func toWatchFilter(req *morodbv1.WatchKVsRequest) (*types.WatchFilter, error) {
	var filter types.WatchFilter
	switch target := req.GetTarget().(type) {
	case *morodbv1.WatchKVsRequest_Keyspace:
		filter = types.WatchKeyspace(target.Keyspace)
	case *morodbv1.WatchKVsRequest_Keys:
		filter = types.WatchSpecificKeys(toKVGets(target.Keys.GetKeys()))
	default:
		filter = types.WatchAll()
	}

	if req.Filter != nil {
		valueFilter, err := parseFilter(req.GetFilter())
		if err != nil {
			return nil, err
		}
		filter.ValueFilter = valueFilter
	}
	return &filter, nil
}
