package mcp

import (
	"context"
	"fmt"

	"github.com/bytedance/sonic"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// AnyValue is a raw JSON value of any type, while the schema of sonic.NoCopyRawMessage only allows an object
type AnyValue []byte

func (v AnyValue) MarshalJSON() ([]byte, error) {
	return v, nil
}

func (v *AnyValue) UnmarshalJSON(data []byte) error {
	if v == nil {
		return fmt.Errorf("AnyValue: UnmarshalJSON on nil pointer")
	}
	*v = append((*v)[:0], data...)
	return nil
}

type PatchOp struct {
	Op    string   `json:"op" jsonschema:"set, remove or increment. set creates any missing parents, and replaces a parent of another type. remove does nothing when the target is missing. increment adds to a number, which can be negative, and creates it when it is missing"`
	Path  string   `json:"path" jsonschema:"what to change, a path as in the filter of list_kvs but without []: address.city, orders[0].price or \"zip.code\" with the quotes for a name with special characters. The index can be the length of the array to add an element with set"`
	Value AnyValue `json:"value,omitempty" jsonschema:"any JSON value for set, a number for increment, omitted for remove. An object {\"morodb_internal\": true, \"type\": \"write_timestamp\"} is replaced by the time of the write, as an RFC3339 string in UTC, and {\"morodb_internal\": true, \"type\": \"write_version\"} by the version of the write, as a number. {\"morodb_internal\": true, \"type\": \"vector\", \"value\": [0.12, -0.5]} is replaced by the array, which cosine and euclidean filters then find. A vector can only be set as a whole"`
}

type KVPatch struct {
	Keyspace             string    `json:"keyspace" jsonschema:"keyspace of the key, created if it does not exist"`
	Key                  string    `json:"key" jsonschema:"key to patch, it starts from {} if it does not exist"`
	Ops                  []PatchOp `json:"ops" jsonschema:"between 1 and 1024 operations, applied in order: each one sees the result of those before it"`
	ExpectedVersion      *uint64   `json:"expected_version,omitempty" jsonschema:"only patch if this is the current version of the key, 0 means the key must not exist"`
	ExpectedPrecondition *string   `json:"expected_precondition,omitempty" jsonschema:"jqf expression, see the filter of list_kvs. Only patch if the value before the patch matches it, a key that does not exist never matches. Cannot be combined with expected_version. Use it when a path has an array index, to check that the element is still the expected one"`
}

type KVPatchWrite struct {
	Keyspace string    `json:"keyspace" jsonschema:"keyspace of the key, created if it does not exist"`
	Key      string    `json:"key" jsonschema:"key to patch, it starts from {} if it does not exist"`
	Ops      []PatchOp `json:"ops" jsonschema:"between 1 and 1024 operations, applied in order: each one sees the result of those before it"`
}

type PatchKVsInput struct {
	Patches []KVPatch `json:"patches" jsonschema:"keys to patch, between 1 and 10240 and without duplicates"`
}

type VersionWithValuesOutput struct {
	Version uint64 `json:"version" jsonschema:"version assigned to the change"`
	Values  []KV   `json:"values,omitempty" jsonschema:"the new documents as a whole, for transact_kvs only with return_values. Can be missing although the change is stored"`
}

func (t *tools) patchKVs(ctx context.Context, in PatchKVsInput) (*VersionWithValuesOutput, error) {
	patches := make([]types.KVPatch, 0, len(in.Patches))
	for _, item := range in.Patches {
		var expectedPrecondition *jqf.Filter
		if item.ExpectedPrecondition != nil {
			filter, err := jqf.Parse(*item.ExpectedPrecondition)
			if err != nil {
				return nil, invalidInput("invalid expected_precondition for key: %s: %w", item.Key, err)
			}
			expectedPrecondition = filter
		}

		patches = append(patches, types.KVPatch{
			Keyspace:             item.Keyspace,
			Key:                  item.Key,
			Ops:                  toPatchOps(item.Ops),
			ExpectedVersion:      item.ExpectedVersion,
			ExpectedPrecondition: expectedPrecondition,
		})
	}

	res, err := t.db.PatchKVs(ctx, patches)
	if err != nil {
		return nil, err
	}
	return &VersionWithValuesOutput{Version: res.Version, Values: toKVs(res.Values)}, nil
}

func toPatchOps(ops []PatchOp) []types.PatchOp {
	return lo.Map(ops, func(item PatchOp, _ int) types.PatchOp {
		return types.PatchOp{
			Op:    types.PatchOpType(item.Op),
			Path:  item.Path,
			Value: types.JSON(item.Value),
		}
	})
}

func toKVs(kvs []types.KV) []KV {
	return lo.Map(kvs, func(item types.KV, _ int) KV {
		return KV{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     sonic.NoCopyRawMessage(item.Value),
			Version:   item.Version,
			ExpiresAt: item.ExpiresAt,
		}
	})
}
