package service

import (
	"context"
	"strings"

	"github.com/samber/lo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/cmd/client/listing"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func (s *Service) ListKeyspaces(ctx context.Context, req *morodbv1.ListKeyspacesRequest) (*morodbv1.ListKeyspacesResponse, error) {
	var opts []morodb.ListKeyspacesOption
	if req.GetReVerifyLatest() {
		opts = append(opts, morodb.WithListKeyspacesReVerifyLatest())
	}

	keyspaces, err := s.db.ListKeyspaces(ctx, opts...)
	if err != nil {
		return nil, err
	}

	return &morodbv1.ListKeyspacesResponse{
		Keyspaces: lo.Map(keyspaces, func(item morodb.Keyspace, _ int) *morodbv1.Keyspace {
			return &morodbv1.Keyspace{Name: item.Name}
		}),
	}, nil
}

func (s *Service) ExistKVs(ctx context.Context, req *morodbv1.ExistKVsRequest) (*morodbv1.ExistKVsResponse, error) {
	var opts []morodb.ExistOption
	if req.GetReVerifyLatest() {
		opts = append(opts, morodb.WithExistReVerifyLatest())
	}

	keys, err := s.db.ExistKVs(ctx, toKVGets(req.GetKeys()), opts...)
	if err != nil {
		return nil, err
	}

	return &morodbv1.ExistKVsResponse{
		Keys: lo.Map(keys, func(item types.KeyVersioned, _ int) *morodbv1.ExistingKey {
			return &morodbv1.ExistingKey{
				Keyspace:  item.Keyspace,
				Key:       item.Key,
				Version:   item.Version,
				ExpiresAt: toTimestamp(item.ExpiresAt),
			}
		}),
	}, nil
}

func (s *Service) GetKVs(ctx context.Context, req *morodbv1.GetKVsRequest) (*morodbv1.GetKVsResponse, error) {
	var opts []morodb.GetOption
	if req.GetReVerifyLatest() {
		opts = append(opts, morodb.WithGetReVerifyLatest())
	}

	kvs, err := s.db.GetKVs(ctx, toKVGets(req.GetKeys()), opts...)
	if err != nil {
		return nil, err
	}

	return &morodbv1.GetKVsResponse{
		Values: toKVs(kvs),
	}, nil
}

func toKVs(kvs []types.KV) []*morodbv1.KV {
	return lo.Map(kvs, func(item types.KV, _ int) *morodbv1.KV {
		return &morodbv1.KV{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     item.Value,
			Version:   item.Version,
			ExpiresAt: toTimestamp(item.ExpiresAt),
		}
	})
}

func (s *Service) ListKVs(req *morodbv1.ListKVsRequest, stream grpc.ServerStreamingServer[morodbv1.ListKVsResponse]) error {
	if req.StartKey != nil && req.ContinuationToken != nil {
		return status.Error(codes.InvalidArgument, "start_key cannot be combined with continuation_token")
	}

	snapshotMode, err := toSnapshotMode(req.GetSnapshotMode())
	if err != nil {
		return err
	}

	pageReq, err := listing.Parse(snapshotMode, req.ContinuationToken)
	if err != nil {
		return err
	}

	var opts []morodb.ListKVOption
	if req.StartKey != nil {
		opts = append(opts, morodb.WithListKVStartKey(req.GetStartKey()))
	}

	if req.Filter != nil {
		filter, filterErr := parseFilter(req.GetFilter())
		if filterErr != nil {
			return filterErr
		}
		opts = append(opts, morodb.WithListKVValueFilter(*filter))
	}

	ctx := stream.Context()
	page, err := pageReq.Begin(ctx, s.db)
	if err != nil {
		return err
	}

	if err = s.sendPage(req, stream, page, append(opts, page.Options()...)); err != nil {
		page.Abort(ctx)
		return err
	}
	return nil
}

func (s *Service) sendPage(req *morodbv1.ListKVsRequest, stream grpc.ServerStreamingServer[morodbv1.ListKVsResponse], page *listing.Page, opts []morodb.ListKVOption) error {
	var sent uint64
	for kv, err := range s.db.ListKVs(stream.Context(), req.GetKeyspace(), opts...) {
		if err != nil {
			return err
		}

		res := &morodbv1.ListKVsResponse{
			Value: &morodbv1.KV{
				Keyspace:  kv.Keyspace,
				Key:       kv.Key,
				Value:     kv.Value,
				Version:   kv.Version,
				ExpiresAt: toTimestamp(kv.ExpiresAt),
			},
		}

		sent++
		// a limit of 0 is never reached, so it means no limit
		if sent != req.GetLimit() {
			if err = stream.Send(res); err != nil {
				return err
			}
			continue
		}

		next, err := page.EndFull(kv.Key)
		if err != nil {
			return err
		}
		res.ContinuationToken = &next.ContinuationToken
		res.FrozenSnapshot = next.FrozenSnapshot
		return stream.Send(res)
	}
	return page.EndLast(stream.Context())
}

func toSnapshotMode(mode morodbv1.SnapshotMode) (*string, error) {
	switch mode {
	case morodbv1.SnapshotMode_SNAPSHOT_MODE_UNSPECIFIED:
		return nil, nil
	case morodbv1.SnapshotMode_SNAPSHOT_MODE_READ:
		return new(listing.SnapshotRead), nil
	case morodbv1.SnapshotMode_SNAPSHOT_MODE_FREEZE:
		return new(listing.SnapshotFreeze), nil
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unknown snapshot_mode: %d", mode)
	}
}

func (s *Service) SetKVs(ctx context.Context, req *morodbv1.SetKVsRequest) (*morodbv1.SetKVsResponse, error) {
	values := make([]types.KVSet, 0, len(req.GetValues()))
	for _, item := range req.GetValues() {
		expiresAt, err := toExpireMarker(item)
		if err != nil {
			return nil, err
		}

		var value types.JSON
		isDeleted := false
		switch change := item.GetChange().(type) {
		case *morodbv1.KVSet_Value:
			value = change.Value
		case *morodbv1.KVSet_IsDeleted:
			if !change.IsDeleted {
				return nil, status.Errorf(codes.InvalidArgument, "is_deleted must be true for key: %s", item.GetKey())
			}
			isDeleted = true
		default:
			return nil, status.Errorf(codes.InvalidArgument, "either value or is_deleted must be set for key: %s", item.GetKey())
		}

		var expectedVersion *uint64
		var expectedPrecondition *jqf.Filter
		switch expected := item.GetExpected().(type) {
		case *morodbv1.KVSet_ExpectedVersion:
			expectedVersion = &expected.ExpectedVersion
		case *morodbv1.KVSet_ExpectedPrecondition:
			expectedPrecondition, err = jqf.Parse(expected.ExpectedPrecondition)
			if err != nil {
				return nil, status.Errorf(codes.InvalidArgument, "invalid expected_precondition for key: %s: %v", item.GetKey(), err)
			}
		}

		values = append(values, types.KVSet{
			Keyspace:             item.GetKeyspace(),
			Key:                  item.GetKey(),
			Value:                value,
			IsDeleted:            isDeleted,
			ExpectedVersion:      expectedVersion,
			ExpectedPrecondition: expectedPrecondition,
			ExpiresAt:            expiresAt,
		})
	}

	var opts []morodb.SetOption
	if req.GetBatch() {
		opts = append(opts, morodb.WithSetBatch())
	}

	res, err := s.db.SetKVs(ctx, values, opts...)
	if err != nil {
		return nil, err
	}
	return &morodbv1.SetKVsResponse{Version: res.Version}, nil
}

func toExpireMarker(kv *morodbv1.KVSet) (*expiremarker.ExpireMarker, error) {
	switch expires := kv.GetExpires().(type) {
	case *morodbv1.KVSet_ExpiresAt:
		return toExpireTime(kv.GetKey(), expires.ExpiresAt)
	case *morodbv1.KVSet_TtlSeconds:
		return &expiremarker.ExpireMarker{TTL: &expires.TtlSeconds}, nil
	default:
		return nil, nil
	}
}

func (s *Service) ExplainFilterKVs(ctx context.Context, req *morodbv1.ExplainFilterKVsRequest) (*morodbv1.ExplainFilterKVsResponse, error) {
	filter, err := parseFilter(req.GetFilter())
	if err != nil {
		return nil, err
	}

	var opts []morodb.ExplainFilterOption
	if req.GetReVerifyLatest() {
		opts = append(opts, morodb.WithExplainFilterReVerifyLatest())
	}

	kvs, err := s.db.ExplainFilterKVs(ctx, *filter, toKVGets(req.GetKeys()), opts...)
	if err != nil {
		return nil, err
	}

	return &morodbv1.ExplainFilterKVsResponse{
		Values: lo.Map(kvs, func(item types.TracedKV, _ int) *morodbv1.TracedKV {
			return &morodbv1.TracedKV{
				Value: &morodbv1.KV{
					Keyspace:  item.Keyspace,
					Key:       item.Key,
					Value:     item.Value,
					Version:   item.Version,
					ExpiresAt: toTimestamp(item.ExpiresAt),
				},
				Trace: toTrace(item.Trace),
			}
		}),
	}, nil
}

func toTrace(original jqf.Trace) *morodbv1.Trace {
	return &morodbv1.Trace{
		Label: original.Label,
		Pass:  original.Pass,
		Props: lo.Map(original.Props, func(item string, _ int) string {
			// parts of a stored value, which are not always valid UTF-8 as protobuf requires
			return strings.ToValidUTF8(jqf.StripColors(item), "\uFFFD")
		}),
		Children: lo.Map(original.Children, func(item jqf.Trace, _ int) *morodbv1.Trace {
			return toTrace(item)
		}),
	}
}

func toExpireTime(key string, expiresAt *timestamppb.Timestamp) (*expiremarker.ExpireMarker, error) {
	if err := expiresAt.CheckValid(); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid expires_at for key: %s: %v", key, err)
	}
	return &expiremarker.ExpireMarker{Time: new(expiresAt.AsTime())}, nil
}
