package service

import (
	"context"
	"strings"

	"github.com/samber/lo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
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
		Values: lo.Map(kvs, func(item types.KV, _ int) *morodbv1.KV {
			return &morodbv1.KV{
				Keyspace:  item.Keyspace,
				Key:       item.Key,
				Value:     item.Value,
				Version:   item.Version,
				ExpiresAt: toTimestamp(item.ExpiresAt),
			}
		}),
	}, nil
}

func (s *Service) ListKVs(req *morodbv1.ListKVsRequest, stream grpc.ServerStreamingServer[morodbv1.ListKVsResponse]) error {
	ctx := stream.Context()

	var opts []morodb.ListKVOption
	if req.StartKey != nil {
		opts = append(opts, morodb.WithListKVStartKey(req.GetStartKey()))
	}

	if req.Filter != nil {
		filter, err := parseFilter(req.GetFilter())
		if err != nil {
			return err
		}
		opts = append(opts, morodb.WithListKVValueFilter(*filter))
	}

	if req.GetSnapshot() != nil {
		sr, err := s.resolveSnapshot(ctx, req.GetSnapshot())
		if err != nil {
			return err
		}
		opts = append(opts, morodb.WithListKVSnapshot(*sr))
	}

	var sent uint64
	for kv, err := range s.db.ListKVs(ctx, req.GetKeyspace(), opts...) {
		if err != nil {
			return err
		}

		value, err := kv.ValueFunc(ctx)
		if err != nil {
			return err
		}

		if err = stream.Send(&morodbv1.ListKVsResponse{
			Value: &morodbv1.KV{
				Keyspace:  req.GetKeyspace(),
				Key:       kv.Key,
				Value:     value,
				Version:   kv.Version,
				ExpiresAt: toTimestamp(kv.ExpiresAt),
			},
		}); err != nil {
			return err
		}

		sent++
		// a limit of 0 is never reached, so it means no limit
		if sent == req.GetLimit() {
			break
		}
	}
	return nil
}

func (s *Service) SetKVs(ctx context.Context, req *morodbv1.SetKVsRequest) (*morodbv1.SetKVsResponse, error) {
	values := make([]types.KVSet, 0, len(req.GetValues()))
	for _, item := range req.GetValues() {
		expiresAt, err := toExpireMarker(item)
		if err != nil {
			return nil, err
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
			Value:                item.GetValue(),
			IsDeleted:            item.GetIsDeleted(),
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
		if err := expires.ExpiresAt.CheckValid(); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "invalid expires_at for key: %s: %v", kv.GetKey(), err)
		}
		return &expiremarker.ExpireMarker{Time: new(expires.ExpiresAt.AsTime())}, nil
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
