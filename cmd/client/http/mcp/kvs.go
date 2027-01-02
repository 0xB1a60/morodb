package mcp

import (
	"context"
	"time"

	"github.com/bytedance/sonic"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/cmd/client/listing"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type Key struct {
	Keyspace string `json:"keyspace" jsonschema:"keyspace containing the key"`
	Key      string `json:"key"`
}

type KV struct {
	Keyspace  string                 `json:"keyspace"`
	Key       string                 `json:"key"`
	Value     sonic.NoCopyRawMessage `json:"value"`
	Version   uint64                 `json:"version"`
	ExpiresAt *time.Time             `json:"expires_at,omitempty"`
}

type ListKeyspacesInput struct {
	ReVerifyLatest bool `json:"re_verify_latest,omitempty" jsonschema:"re-check after reading that the result is the latest state, can be slow while there are many writes"`
}

type ListKeyspacesOutput struct {
	Keyspaces []string `json:"keyspaces"`
}

func (t *tools) listKeyspaces(ctx context.Context, in ListKeyspacesInput) (*ListKeyspacesOutput, error) {
	var opts []morodb.ListKeyspacesOption
	if in.ReVerifyLatest {
		opts = append(opts, morodb.WithListKeyspacesReVerifyLatest())
	}

	keyspaces, err := t.db.ListKeyspaces(ctx, opts...)
	if err != nil {
		return nil, err
	}

	return &ListKeyspacesOutput{
		Keyspaces: lo.Map(keyspaces, func(item morodb.Keyspace, _ int) string {
			return item.Name
		}),
	}, nil
}

type KeysInput struct {
	Keys           []Key `json:"keys" jsonschema:"keys to read, at least one and without duplicates"`
	ReVerifyLatest bool  `json:"re_verify_latest,omitempty" jsonschema:"re-check after reading that the result is the latest state, can be slow while there are many writes"`
}

type ExistingKey struct {
	Keyspace  string     `json:"keyspace"`
	Key       string     `json:"key"`
	Version   uint64     `json:"version"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type ExistKVsOutput struct {
	Keys []ExistingKey `json:"keys"`
}

func (t *tools) existKVs(ctx context.Context, in KeysInput) (*ExistKVsOutput, error) {
	var opts []morodb.ExistOption
	if in.ReVerifyLatest {
		opts = append(opts, morodb.WithExistReVerifyLatest())
	}

	keys, err := t.db.ExistKVs(ctx, toKVGets(in.Keys), opts...)
	if err != nil {
		return nil, err
	}

	return &ExistKVsOutput{
		Keys: lo.Map(keys, func(item types.KeyVersioned, _ int) ExistingKey {
			return ExistingKey{
				Keyspace:  item.Keyspace,
				Key:       item.Key,
				Version:   item.Version,
				ExpiresAt: item.ExpiresAt,
			}
		}),
	}, nil
}

type GetKVsOutput struct {
	Values []KV `json:"values"`
}

func (t *tools) getKVs(ctx context.Context, in KeysInput) (*GetKVsOutput, error) {
	var opts []morodb.GetOption
	if in.ReVerifyLatest {
		opts = append(opts, morodb.WithGetReVerifyLatest())
	}

	kvs, err := t.db.GetKVs(ctx, toKVGets(in.Keys), opts...)
	if err != nil {
		return nil, err
	}

	return &GetKVsOutput{
		Values: toKVs(kvs),
	}, nil
}

type ListKVsInput struct {
	Keyspace          string `json:"keyspace"`
	Limit             int    `json:"limit,omitempty" jsonschema:"maximum number of keys to return, 100 by default and at most 1000. Fewer are returned when the values are large"`
	StartKey          string `json:"start_key,omitempty" jsonschema:"return only keys after this one (exclusive), cannot be combined with continuation_token"`
	Filter            string `json:"filter,omitempty" jsonschema:"jqf expression that values must match. Operators: = != > < >= <=, and present, includes, starts, ends, contains, within (each can be prefixed with not). Combine with AND / OR, parentheses are required when mixing them. Strings are double quoted, dates are not. Examples: age > 30 AND roles includes \"admin\"; orders[].price >= 10; profile.avatar not present; created_at > 2025-01-01; created_at within 24 hours. A vector is compared with a query vector by its cosine or euclidean distance, with one or two limits: embedding cosine(< 0.3) [0.12, -0.5]"`
	Snapshot          string `json:"snapshot,omitempty" jsonschema:"makes all pages observe the same state: read takes a snapshot with the first page, which becomes too old once a compaction runs. freeze also holds compaction back until the last page is read. Must be passed again with a continuation_token of a snapshot listing"`
	ContinuationToken string `json:"continuation_token,omitempty" jsonschema:"return the page after the one that returned this token"`
}

type ListedKV struct {
	Key       string                 `json:"key"`
	Value     sonic.NoCopyRawMessage `json:"value"`
	Version   uint64                 `json:"version"`
	ExpiresAt *time.Time             `json:"expires_at,omitempty"`
}

type ListKVsOutput struct {
	Values            []ListedKV `json:"values"`
	ContinuationToken *string    `json:"continuation_token,omitempty" jsonschema:"pass it back to get the next page, missing when there are no more results"`
	FrozenSnapshot    *string    `json:"frozen_snapshot,omitempty" jsonschema:"only for snapshot freeze: pass it to remove_snapshot_freeze when not reading further"`
}

func (t *tools) listKVs(ctx context.Context, in ListKVsInput) (*ListKVsOutput, error) {
	limit := in.Limit
	if limit == 0 {
		// smaller than the HTTP API default, as the results end up in the context of a model
		const defaultListLimit = 100
		limit = defaultListLimit
	}
	const maxListLimit = 1_000
	if limit < 0 || limit > maxListLimit {
		return nil, invalidInput("limit must be between 1 and %d, got %d", maxListLimit, limit)
	}

	if in.StartKey != "" && in.ContinuationToken != "" {
		return nil, invalidInput("start_key cannot be combined with continuation_token")
	}

	req, err := listing.Parse(lo.EmptyableToPtr(in.Snapshot), lo.EmptyableToPtr(in.ContinuationToken))
	if err != nil {
		return nil, err
	}

	var opts []morodb.ListKVOption
	if in.StartKey != "" {
		opts = append(opts, morodb.WithListKVStartKey(in.StartKey))
	}

	if in.Filter != "" {
		filter, filterErr := jqf.Parse(in.Filter)
		if filterErr != nil {
			return nil, invalidInput("invalid filter: %w", filterErr)
		}
		opts = append(opts, morodb.WithListKVValueFilter(*filter))
	}

	page, err := req.Begin(ctx, t.db)
	if err != nil {
		return nil, err
	}

	out, err := t.readPage(ctx, in.Keyspace, limit, page, append(opts, page.Options()...))
	if err != nil {
		page.Abort(ctx)
		return nil, err
	}
	return out, nil
}

func (t *tools) readPage(ctx context.Context, keyspace string, limit int, page *listing.Page, opts []morodb.ListKVOption) (*ListKVsOutput, error) {
	out := &ListKVsOutput{
		Values: make([]ListedKV, 0),
	}
	size := 0
	for kv, err := range t.db.ListKVs(ctx, keyspace, opts...) {
		if err != nil {
			return nil, err
		}

		out.Values = append(out.Values, ListedKV{
			Key:       kv.Key,
			Value:     sonic.NoCopyRawMessage(kv.Value),
			Version:   kv.Version,
			ExpiresAt: kv.ExpiresAt,
		})

		size += len(kv.Value)
		// a page ends early once its values reach this size, a single value can still be bigger
		const maxListSize = 1 << 20 // 1MB
		if len(out.Values) == limit || size >= maxListSize {
			next, err := page.EndFull(kv.Key)
			if err != nil {
				return nil, err
			}
			out.ContinuationToken = &next.ContinuationToken
			out.FrozenSnapshot = next.FrozenSnapshot
			return out, nil
		}
	}

	if err := page.EndLast(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

type ExpiresAt struct {
	Time *time.Time `json:"time,omitempty" jsonschema:"expire at this time, RFC3339 in UTC with a precision of seconds"`
	TTL  *uint64    `json:"ttl,omitempty" jsonschema:"expire this many seconds after the write, must be greater than 0"`
}

type KVSet struct {
	Keyspace             string                 `json:"keyspace" jsonschema:"keyspace to write to, created if it does not exist"`
	Key                  string                 `json:"key"`
	Value                sonic.NoCopyRawMessage `json:"value,omitempty" jsonschema:"JSON object to store, required unless is_deleted is true. An object {\"morodb_internal\": true, \"type\": \"write_timestamp\"} inside it (not the whole value) is replaced by the time of the write, as an RFC3339 string in UTC, and {\"morodb_internal\": true, \"type\": \"write_version\"} by the version of the write, as a number. {\"morodb_internal\": true, \"type\": \"vector\", \"value\": [0.12, -0.5]} is replaced by the array, which cosine and euclidean filters then find. A value that is read has only the array, so writing it back needs the object again, or use patch_kvs"`
	IsDeleted            bool                   `json:"is_deleted,omitempty" jsonschema:"delete the key, value and expires_at must be omitted"`
	ExpectedVersion      *uint64                `json:"expected_version,omitempty" jsonschema:"only write if this is the current version of the key, 0 means the key must not exist. If any key does not match nothing is written. At most 10240 values in a single call can have it or expected_precondition"`
	ExpectedPrecondition *string                `json:"expected_precondition,omitempty" jsonschema:"jqf expression, see the filter of list_kvs. Only write if the current value of the key matches it, a key that does not exist never matches. Cannot be combined with expected_version. If any key does not match nothing is written"`
	ExpiresAt            *ExpiresAt             `json:"expires_at,omitempty" jsonschema:"when the key expires, set either time or ttl. Without it the key never expires"`
}

type SetKVsInput struct {
	Values []KVSet `json:"values" jsonschema:"changes to apply, at least one and without duplicate keys"`
	Batch  bool    `json:"batch,omitempty" jsonschema:"group with concurrent writes: higher throughput, but the call takes longer. If concurrent writes have the same key only the last one is stored, the earlier ones are dropped but their calls still succeed. Cannot be used with expected_version or expected_precondition"`
}

type VersionOutput struct {
	Version uint64 `json:"version" jsonschema:"version assigned to the change"`
}

func (t *tools) setKVs(ctx context.Context, in SetKVsInput) (*VersionOutput, error) {
	values := make([]types.KVSet, 0, len(in.Values))
	for _, item := range in.Values {
		expiresAt, err := toExpireMarker(item.Key, item.ExpiresAt)
		if err != nil {
			return nil, err
		}

		var expectedPrecondition *jqf.Filter
		if item.ExpectedPrecondition != nil {
			expectedPrecondition, err = jqf.Parse(*item.ExpectedPrecondition)
			if err != nil {
				return nil, invalidInput("invalid expected_precondition for key: %s: %w", item.Key, err)
			}
		}

		values = append(values, types.KVSet{
			Keyspace:             item.Keyspace,
			Key:                  item.Key,
			Value:                types.JSON(item.Value),
			IsDeleted:            item.IsDeleted,
			ExpectedVersion:      item.ExpectedVersion,
			ExpectedPrecondition: expectedPrecondition,
			ExpiresAt:            expiresAt,
		})
	}

	var opts []morodb.SetOption
	if in.Batch {
		opts = append(opts, morodb.WithSetBatch())
	}

	res, err := t.db.SetKVs(ctx, values, opts...)
	if err != nil {
		return nil, err
	}
	return &VersionOutput{Version: res.Version}, nil
}

func toExpireMarker(key string, expiresAt *ExpiresAt) (*expiremarker.ExpireMarker, error) {
	if expiresAt == nil {
		return nil, nil
	}

	if expiresAt.Time != nil && expiresAt.TTL != nil {
		return nil, invalidInput("expires_at must have either time or ttl, got both for key: %s", key)
	}
	return &expiremarker.ExpireMarker{
		Time: expiresAt.Time,
		TTL:  expiresAt.TTL,
	}, nil
}

type KVCheck struct {
	Keyspace             string  `json:"keyspace" jsonschema:"keyspace containing the key"`
	Key                  string  `json:"key" jsonschema:"key to check, it does not have to be one of the written keys"`
	ExpectedVersion      *uint64 `json:"expected_version,omitempty" jsonschema:"the key must currently have this version, 0 means the key must not exist. Cannot be 0 when the same call deletes the key"`
	ExpectedPrecondition *string `json:"expected_precondition,omitempty" jsonschema:"jqf expression, see the filter of list_kvs. The current value of the key must match it, a key that does not exist never matches"`
	MustExist            bool    `json:"must_exist,omitempty" jsonschema:"the key must exist, with any version and value"`
}

type KVWrite struct {
	Keyspace  string                 `json:"keyspace" jsonschema:"keyspace to write to, created if it does not exist"`
	Key       string                 `json:"key"`
	Value     sonic.NoCopyRawMessage `json:"value,omitempty" jsonschema:"JSON object to store, required unless is_deleted is true. An object {\"morodb_internal\": true, \"type\": \"write_timestamp\"} inside it (not the whole value) is replaced by the time of the write, as an RFC3339 string in UTC, and {\"morodb_internal\": true, \"type\": \"write_version\"} by the version of the write, as a number. {\"morodb_internal\": true, \"type\": \"vector\", \"value\": [0.12, -0.5]} is replaced by the array, which cosine and euclidean filters then find. A value that is read has only the array, so writing it back needs the object again, or use patch_kvs"`
	IsDeleted bool                   `json:"is_deleted,omitempty" jsonschema:"delete the key, value and expires_at must be omitted"`
	ExpiresAt *ExpiresAt             `json:"expires_at,omitempty" jsonschema:"when the key expires, set either time or ttl. Without it the key never expires"`
}

type TransactKVsInput struct {
	Checks       []KVCheck      `json:"checks" jsonschema:"conditions that must all hold, between 1 and 10240 and without duplicate keys. Each must have exactly one of expected_version, expected_precondition and must_exist"`
	Writes       []KVWrite      `json:"writes,omitempty" jsonschema:"keys to write as a whole or to delete, without duplicate keys. Can include keys that are also in checks. At least one write or patch is required"`
	Patches      []KVPatchWrite `json:"patches,omitempty" jsonschema:"keys to change in part, with the operations of patch_kvs. Without duplicate keys, and without keys that are also in writes. Can include keys that are also in checks, which see the value before the patch. A patched key keeps its expiry, and a new one never expires"`
	ReturnValues bool           `json:"return_values,omitempty" jsonschema:"also return the new documents of the writes and patches. They are returned as a whole, which can be large"`
}

func (t *tools) transactKVs(ctx context.Context, in TransactKVsInput) (*VersionWithValuesOutput, error) {
	checks, err := lo.MapErr(in.Checks, func(item KVCheck, _ int) (types.KVCheck, error) {
		var expectedPrecondition *jqf.Filter
		if item.ExpectedPrecondition != nil {
			filter, err := jqf.Parse(*item.ExpectedPrecondition)
			if err != nil {
				return types.KVCheck{}, invalidInput("invalid expected_precondition for key: %s: %w", item.Key, err)
			}
			expectedPrecondition = filter
		}

		return types.KVCheck{
			Keyspace:             item.Keyspace,
			Key:                  item.Key,
			ExpectedVersion:      item.ExpectedVersion,
			ExpectedPrecondition: expectedPrecondition,
			MustExist:            item.MustExist,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	writes, err := lo.MapErr(in.Writes, func(item KVWrite, _ int) (types.KVWrite, error) {
		expiresAt, markerErr := toExpireMarker(item.Key, item.ExpiresAt)
		if markerErr != nil {
			return types.KVWrite{}, markerErr
		}

		return types.KVWrite{
			Keyspace:  item.Keyspace,
			Key:       item.Key,
			Value:     types.JSON(item.Value),
			IsDeleted: item.IsDeleted,
			ExpiresAt: expiresAt,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	patches := lo.Map(in.Patches, func(item KVPatchWrite, _ int) types.KVPatchWrite {
		return types.KVPatchWrite{
			Keyspace: item.Keyspace,
			Key:      item.Key,
			Ops:      toPatchOps(item.Ops),
		}
	})

	var opts []morodb.TransactOption
	if in.ReturnValues {
		opts = append(opts, morodb.WithTransactReturnValues())
	}

	res, err := t.db.TransactKVs(ctx, checks, writes, patches, opts...)
	if err != nil {
		return nil, err
	}
	return &VersionWithValuesOutput{Version: res.Version, Values: toKVs(res.Values)}, nil
}

type ExplainFilterKVsInput struct {
	Filter         string `json:"filter" jsonschema:"jqf expression, see the filter of list_kvs"`
	Keys           []Key  `json:"keys" jsonschema:"keys to evaluate the filter against, at least one and without duplicates"`
	ReVerifyLatest bool   `json:"re_verify_latest,omitempty" jsonschema:"re-check after reading that the result is the latest state, can be slow while there are many writes"`
}

// Trace is an almost 1-1 copy of jqf but with json tags
type Trace struct {
	Label    string   `json:"label"`
	Pass     bool     `json:"pass"`
	Props    []string `json:"props,omitempty"`
	Children []Trace  `json:"children,omitempty"`
}

type TracedKV struct {
	KV

	Trace Trace `json:"trace" jsonschema:"evaluation tree: label, pass, props (details, including expected and actual values) and nested children"`
}

type ExplainFilterKVsOutput struct {
	Values []TracedKV `json:"values"`
}

func (t *tools) explainFilterKVs(ctx context.Context, in ExplainFilterKVsInput) (*ExplainFilterKVsOutput, error) {
	filter, err := jqf.Parse(in.Filter)
	if err != nil {
		return nil, invalidInput("invalid filter: %w", err)
	}

	var opts []morodb.ExplainFilterOption
	if in.ReVerifyLatest {
		opts = append(opts, morodb.WithExplainFilterReVerifyLatest())
	}

	kvs, err := t.db.ExplainFilterKVs(ctx, *filter, toKVGets(in.Keys), opts...)
	if err != nil {
		return nil, err
	}

	return &ExplainFilterKVsOutput{
		Values: lo.Map(kvs, func(item types.TracedKV, _ int) TracedKV {
			return TracedKV{
				Keyspace:  item.Keyspace,
				Key:       item.Key,
				Value:     sonic.NoCopyRawMessage(item.Value),
				Version:   item.Version,
				ExpiresAt: item.ExpiresAt,
				Trace:     convertTrace(item.Trace),
			}
		}),
	}, nil
}

func convertTrace(original jqf.Trace) Trace {
	return Trace{
		Label: original.Label,
		Pass:  original.Pass,
		Props: lo.Map(original.Props, func(item string, _ int) string {
			return jqf.StripColors(item)
		}),
		Children: lo.Map(original.Children, func(item jqf.Trace, _ int) Trace {
			return convertTrace(item)
		}),
	}
}

func toKVGets(keys []Key) []types.KVGet {
	return lo.Map(keys, func(item Key, _ int) types.KVGet {
		return types.KVGet{
			Keyspace: item.Keyspace,
			Key:      item.Key,
		}
	})
}
