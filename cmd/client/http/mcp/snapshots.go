package mcp

import (
	"context"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

type Snapshot struct {
	Id     string `json:"id" jsonschema:"identifies the whole snapshot, it contains the version and the server time"`
	Frozen bool   `json:"frozen" jsonschema:"true for snapshots from new_snapshot_freeze and get_snapshot_freeze, a listing then keeps the snapshot frozen"`
}

type SnapshotIdInput struct {
	Id string `json:"id"`
}

func (t *tools) newSnapshotRead(ctx context.Context, _ EmptyInput) (*Snapshot, error) {
	_, id, err := t.db.NewSnapshotRead(ctx)
	if err != nil {
		return nil, err
	}
	return toSnapshot(*id, false), nil
}

func (t *tools) getSnapshotRead(ctx context.Context, in SnapshotIdInput) (*Snapshot, error) {
	if in.Id == "" {
		return nil, invalidInput("id must not be empty")
	}

	if _, err := t.db.GetSnapshotRead(ctx, in.Id); err != nil {
		return nil, err
	}
	return toSnapshot(in.Id, false), nil
}

func (t *tools) newSnapshotFreeze(ctx context.Context, _ EmptyInput) (*Snapshot, error) {
	_, id, err := t.db.NewSnapshotFreeze(ctx)
	if err != nil {
		return nil, err
	}
	return toSnapshot(*id, true), nil
}

func (t *tools) getSnapshotFreeze(ctx context.Context, in SnapshotIdInput) (*Snapshot, error) {
	if in.Id == "" {
		return nil, invalidInput("id must not be empty")
	}

	if _, err := t.db.GetSnapshotFreeze(ctx, in.Id); err != nil {
		return nil, err
	}
	return toSnapshot(in.Id, true), nil
}

func (t *tools) removeSnapshotFreeze(ctx context.Context, in SnapshotIdInput) (*EmptyOutput, error) {
	if err := t.db.RemoveSnapshotFreeze(ctx, in.Id); err != nil {
		return nil, err
	}
	return &EmptyOutput{}, nil
}

// resolveSnapshot checks that a snapshot provided by the client is still usable
func (t *tools) resolveSnapshot(ctx context.Context, s Snapshot) (*morodb.SnapshotRead, error) {
	if s.Id == "" {
		return nil, invalidInput("snapshot id must not be empty")
	}

	// the id already contains the version and the server time
	if s.Frozen {
		return t.db.GetSnapshotFreeze(ctx, s.Id)
	}
	return t.db.GetSnapshotRead(ctx, s.Id)
}

func toSnapshot(id string, frozen bool) *Snapshot {
	return &Snapshot{
		Id:     id,
		Frozen: frozen,
	}
}
