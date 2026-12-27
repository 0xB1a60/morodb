package service

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func (s *Service) TransactKVs(ctx context.Context, req *morodbv1.TransactKVsRequest) (*morodbv1.TransactKVsResponse, error) {
	checks := make([]types.KVCheck, 0, len(req.GetChecks()))
	for _, item := range req.GetChecks() {
		check, err := toKVCheck(item)
		if err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}

	writes := make([]types.KVWrite, 0, len(req.GetWrites()))
	for _, item := range req.GetWrites() {
		write, err := toKVWrite(item)
		if err != nil {
			return nil, err
		}
		writes = append(writes, write)
	}

	res, err := s.db.TransactKVs(ctx, checks, writes)
	if err != nil {
		return nil, err
	}
	return &morodbv1.TransactKVsResponse{Version: res.Version}, nil
}

func toKVCheck(item *morodbv1.KVCheck) (types.KVCheck, error) {
	check := types.KVCheck{
		Keyspace: item.GetKeyspace(),
		Key:      item.GetKey(),
	}

	switch expected := item.GetExpected().(type) {
	case *morodbv1.KVCheck_ExpectedVersion:
		check.ExpectedVersion = &expected.ExpectedVersion
	case *morodbv1.KVCheck_ExpectedPrecondition:
		filter, err := jqf.Parse(expected.ExpectedPrecondition)
		if err != nil {
			return types.KVCheck{}, status.Errorf(codes.InvalidArgument, "invalid expected_precondition for key: %s: %v", item.GetKey(), err)
		}
		check.ExpectedPrecondition = filter
	case *morodbv1.KVCheck_MustExist:
		if !expected.MustExist {
			return types.KVCheck{}, status.Errorf(codes.InvalidArgument, "must_exist must be true for key: %s", item.GetKey())
		}
		check.MustExist = true
	}
	return check, nil
}

func toKVWrite(item *morodbv1.KVWrite) (types.KVWrite, error) {
	write := types.KVWrite{
		Keyspace: item.GetKeyspace(),
		Key:      item.GetKey(),
	}

	switch change := item.GetChange().(type) {
	case *morodbv1.KVWrite_Value:
		write.Value = change.Value
	case *morodbv1.KVWrite_IsDeleted:
		if !change.IsDeleted {
			return types.KVWrite{}, status.Errorf(codes.InvalidArgument, "is_deleted must be true for key: %s", item.GetKey())
		}
		write.IsDeleted = true
	default:
		return types.KVWrite{}, status.Errorf(codes.InvalidArgument, "either value or is_deleted must be set for key: %s", item.GetKey())
	}

	switch expires := item.GetExpires().(type) {
	case *morodbv1.KVWrite_ExpiresAt:
		if err := expires.ExpiresAt.CheckValid(); err != nil {
			return types.KVWrite{}, status.Errorf(codes.InvalidArgument, "invalid expires_at for key: %s: %v", item.GetKey(), err)
		}
		write.ExpiresAt = &expiremarker.ExpireMarker{Time: new(expires.ExpiresAt.AsTime())}
	case *morodbv1.KVWrite_TtlSeconds:
		write.ExpiresAt = &expiremarker.ExpireMarker{TTL: &expires.TtlSeconds}
	}
	return write, nil
}
