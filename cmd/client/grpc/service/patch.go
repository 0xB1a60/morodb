package service

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func (s *Service) PatchKVs(ctx context.Context, req *morodbv1.PatchKVsRequest) (*morodbv1.PatchKVsResponse, error) {
	patches := make([]types.KVPatch, 0, len(req.GetPatches()))
	for _, item := range req.GetPatches() {
		patch, err := toKVPatch(item)
		if err != nil {
			return nil, err
		}
		patches = append(patches, patch)
	}

	res, err := s.db.PatchKVs(ctx, patches)
	if err != nil {
		return nil, err
	}
	return &morodbv1.PatchKVsResponse{
		Version: res.Version,
		Values:  toKVs(res.Values),
	}, nil
}

func toKVPatch(item *morodbv1.KVPatch) (types.KVPatch, error) {
	ops, err := toPatchOps(item.GetKey(), item.GetOps())
	if err != nil {
		return types.KVPatch{}, err
	}

	patch := types.KVPatch{
		Keyspace: item.GetKeyspace(),
		Key:      item.GetKey(),
		Ops:      ops,
	}

	switch expected := item.GetExpected().(type) {
	case *morodbv1.KVPatch_ExpectedVersion:
		patch.ExpectedVersion = &expected.ExpectedVersion
	case *morodbv1.KVPatch_ExpectedPrecondition:
		patch.ExpectedPrecondition, err = jqf.Parse(expected.ExpectedPrecondition)
		if err != nil {
			return types.KVPatch{}, status.Errorf(codes.InvalidArgument, "invalid expected_precondition for key: %s: %v", item.GetKey(), err)
		}
	}
	return patch, nil
}

func toKVPatchWrite(item *morodbv1.KVPatchWrite) (types.KVPatchWrite, error) {
	ops, err := toPatchOps(item.GetKey(), item.GetOps())
	if err != nil {
		return types.KVPatchWrite{}, err
	}

	return types.KVPatchWrite{
		Keyspace: item.GetKeyspace(),
		Key:      item.GetKey(),
		Ops:      ops,
	}, nil
}

func toPatchOps(key string, items []*morodbv1.PatchOp) ([]types.PatchOp, error) {
	ops := make([]types.PatchOp, 0, len(items))
	for i, item := range items {
		op := types.PatchOp{
			Path:  item.GetPath(),
			Value: item.GetValue(),
		}

		switch item.GetType() {
		case morodbv1.PatchOp_TYPE_SET:
			op.Op = types.PatchSet
		case morodbv1.PatchOp_TYPE_REMOVE:
			op.Op = types.PatchRemove
		case morodbv1.PatchOp_TYPE_INCREMENT:
			op.Op = types.PatchIncrement
		case morodbv1.PatchOp_TYPE_UNSPECIFIED:
			return nil, status.Errorf(codes.InvalidArgument, "type must be set for operation %d of key: %s", i, key)
		default:
			return nil, status.Errorf(codes.InvalidArgument, "unknown type of operation %d of key: %s: %d", i, key, item.GetType())
		}
		ops = append(ops, op)
	}
	return ops, nil
}
