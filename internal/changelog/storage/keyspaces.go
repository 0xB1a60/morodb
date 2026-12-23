package storage

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

//go:embed keyspaces_list.sql
var keyspacesListSQL string

//go:embed keyspaces_list_active.sql
var keyspacesListActiveSQL string

func (s *Storage) ListActiveKeyspaces(ctx context.Context, lowVersion uint64, highVersion uint64) ([]types.ActiveKeyspace, error) {
	rows, err := s.db.QueryContext(ctx, keyspacesListActiveSQL, lowVersion, highVersion)
	if err != nil {
		return nil, fmt.Errorf("querying kvs: %w", err)
	}

	values := make([]types.ActiveKeyspace, 0)
	for rows.Next() {
		var keyspace string
		var hasExpiring bool

		if err = rows.Scan(&keyspace, &hasExpiring); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning kvs: %w", err), rows.Close())
		}
		values = append(values, types.ActiveKeyspace{
			Name:        keyspace,
			HasExpiring: hasExpiring,
		})
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating kvs: %w", err)
	}

	if err = rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}
	return values, nil
}

func (s *Storage) ListKeyspaces(ctx context.Context, lowVersion uint64, highVersion uint64) ([]types.KeyspaceStatus, error) {
	rows, err := s.db.QueryContext(ctx, keyspacesListSQL, lowVersion, highVersion)
	if err != nil {
		return nil, fmt.Errorf("querying kvs: %w", err)
	}

	values := make([]types.KeyspaceStatus, 0)
	for rows.Next() {
		var keyspace string
		var isDeleted bool
		var deletedCount uint64
		var hasExpiring bool

		if err = rows.Scan(&keyspace, &isDeleted, &deletedCount, &hasExpiring); err != nil {
			return nil, errors.Join(fmt.Errorf("scanning kvs: %w", err), rows.Close())
		}
		values = append(values, types.KeyspaceStatus{
			Name:         keyspace,
			DeletedCount: deletedCount,
			HasDeleted:   isDeleted,
			HasExpiring:  hasExpiring,
		})
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating kvs: %w", err)
	}

	if err = rows.Close(); err != nil {
		return nil, fmt.Errorf("closing rows: %w", err)
	}
	return values, nil
}
