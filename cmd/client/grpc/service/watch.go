package service

import (
	"errors"

	"github.com/samber/lo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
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
				return status.Error(codes.Unavailable, "watch was closed, the client is too slow or the database is closing")
			}

			if change.Err != nil {
				if errors.Is(change.Err, morodb.ErrCannotKeepUp) {
					return status.Error(codes.Unavailable, "watch was closed, the client is too slow")
				}
				return change.Err
			}

			if err = stream.Send(&morodbv1.WatchKVsResponse{
				Values: lo.Map(change.Values, func(item types.WatchedKV, _ int) *morodbv1.WatchedKV {
					return &morodbv1.WatchedKV{
						Keyspace:  item.Keyspace,
						Key:       item.Key,
						Value:     item.Value,
						Version:   item.Version,
						IsDeleted: item.IsDeleted,
						ExpiresAt: toTimestamp(item.ExpiresAt),
					}
				}),
			}); err != nil {
				return err
			}
		}
	}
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
