package types

import (
	"context"
	"time"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

type JSON []byte

type KeyVersioned struct {
	Keyspace string
	Key      string

	Version uint64

	ExpiresAt *time.Time
}

type KV struct {
	Keyspace string
	Key      string

	Version uint64

	Value JSON

	ExpiresAt *time.Time
}

type TracedKV struct {
	Keyspace string
	Key      string

	Version uint64

	Value JSON

	ExpiresAt *time.Time

	Trace jqf.Trace
}

type LazyKV struct {
	Key string

	Version uint64

	ExpiresAt *time.Time

	// ValueFunc loads the value. It must be called only during the iteration, before moving
	// to the next item, as it uses the iterator. Calling it later can panic.
	ValueFunc func(ctx context.Context) (JSON, error)
}

type WatchedKV struct {
	Keyspace string
	Key      string

	Version   uint64
	IsDeleted bool

	// Value is nil when IsDeleted is true
	Value JSON

	// ExpiresAt is nil when the key does not expire. Once it expires, a delete with the same Version is sent,
	// only when specific keys are watched (WatchFilter.Keys)
	ExpiresAt *time.Time
}

type ActiveKeyspace struct {
	Name string

	HasExpiring bool
}

type KeyspaceStatus struct {
	Name string

	DeletedCount uint64
	HasDeleted   bool

	HasExpiring bool
}
