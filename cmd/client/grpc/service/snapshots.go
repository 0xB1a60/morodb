package service

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

func (s *Service) NewSnapshotRead(ctx context.Context, _ *morodbv1.NewSnapshotReadRequest) (*morodbv1.NewSnapshotReadResponse, error) {
	_, id, err := s.db.NewSnapshotRead(ctx)
	if err != nil {
		return nil, err
	}
	return &morodbv1.NewSnapshotReadResponse{Snapshot: toSnapshot(*id, false)}, nil
}

func (s *Service) GetSnapshotRead(ctx context.Context, req *morodbv1.GetSnapshotReadRequest) (*morodbv1.GetSnapshotReadResponse, error) {
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id must not be empty")
	}

	if _, err := s.db.GetSnapshotRead(ctx, req.GetId()); err != nil {
		return nil, err
	}
	return &morodbv1.GetSnapshotReadResponse{Snapshot: toSnapshot(req.GetId(), false)}, nil
}

func (s *Service) NewSnapshotFreeze(ctx context.Context, _ *morodbv1.NewSnapshotFreezeRequest) (*morodbv1.NewSnapshotFreezeResponse, error) {
	_, id, err := s.db.NewSnapshotFreeze(ctx)
	if err != nil {
		return nil, err
	}
	return &morodbv1.NewSnapshotFreezeResponse{Snapshot: toSnapshot(*id, true)}, nil
}

func (s *Service) GetSnapshotFreeze(ctx context.Context, req *morodbv1.GetSnapshotFreezeRequest) (*morodbv1.GetSnapshotFreezeResponse, error) {
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "id must not be empty")
	}

	if _, err := s.db.GetSnapshotFreeze(ctx, req.GetId()); err != nil {
		return nil, err
	}
	return &morodbv1.GetSnapshotFreezeResponse{Snapshot: toSnapshot(req.GetId(), true)}, nil
}

func (s *Service) RemoveSnapshotFreeze(ctx context.Context, req *morodbv1.RemoveSnapshotFreezeRequest) (*morodbv1.RemoveSnapshotFreezeResponse, error) {
	if err := s.db.RemoveSnapshotFreeze(ctx, req.GetId()); err != nil {
		return nil, err
	}
	return &morodbv1.RemoveSnapshotFreezeResponse{}, nil
}

// resolveSnapshot checks that a snapshot provided by the client is still usable
func (s *Service) resolveSnapshot(ctx context.Context, snapshot *morodbv1.Snapshot) (*morodb.SnapshotRead, error) {
	if snapshot.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "snapshot id must not be empty")
	}

	// the id already contains the version and the server time
	if snapshot.GetFrozen() {
		return s.db.GetSnapshotFreeze(ctx, snapshot.GetId())
	}
	return s.db.GetSnapshotRead(ctx, snapshot.GetId())
}

func toSnapshot(id string, frozen bool) *morodbv1.Snapshot {
	return &morodbv1.Snapshot{
		Id:     id,
		Frozen: frozen,
	}
}
