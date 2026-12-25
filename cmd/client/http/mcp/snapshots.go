package mcp

import (
	"context"

	"github.com/0xB1a60/morodb/cmd/client/listing"
)

type SnapshotInput struct {
	Snapshot string `json:"snapshot" jsonschema:"the frozen_snapshot returned by list_kvs"`
}

func (t *tools) removeSnapshotFreeze(ctx context.Context, in SnapshotInput) (*EmptyOutput, error) {
	snapshot, err := listing.ParseSnapshot(in.Snapshot)
	if err != nil {
		return nil, err
	}

	if err = t.db.RemoveSnapshotFreeze(ctx, *snapshot); err != nil {
		return nil, err
	}
	return &EmptyOutput{}, nil
}
