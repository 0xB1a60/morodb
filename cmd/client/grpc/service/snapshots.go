package service

import (
	"context"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/cmd/client/listing"
)

func (s *Service) RemoveSnapshotFreeze(ctx context.Context, req *morodbv1.RemoveSnapshotFreezeRequest) (*morodbv1.RemoveSnapshotFreezeResponse, error) {
	snapshot, err := listing.ParseSnapshot(req.GetSnapshot())
	if err != nil {
		return nil, err
	}

	if err = s.db.RemoveSnapshotFreeze(ctx, *snapshot); err != nil {
		return nil, err
	}
	return &morodbv1.RemoveSnapshotFreezeResponse{}, nil
}
