package morodb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"sync"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/json"
	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/internal/vector"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type PatchResult struct {
	Version uint64

	// Values are the new documents as they were stored, in the order of the patches. Empty when the time of the write is
	// needed for them and could not be read: the patches are stored in that case as well
	Values []types.KV
}

// PatchKVs changes parts of the current values, all of them together under one version. A key that does not exist starts
// from {}. The expiry cannot be changed: an existing key keeps the one it has, and a new key never expires. When an
// expectation or a patch does not match the current value nothing is written, and the error is a PreconditionError with
// every key that failed. Calling it again after an unknown outcome can apply a patch twice.
// The new documents are returned. When one of them has a write timestamp, this takes one more request to the object
// storage.
func (d *DatabaseImpl) PatchKVs(ctx context.Context, patches []types.KVPatch) (*PatchResult, error) {
	if d.isClosed() {
		return nil, userErr(ErrClosed)
	}

	if err := types.ValidatePatches(patches); err != nil {
		return nil, userErr(err)
	}

	var checks []types.KVCheck
	for _, patch := range patches {
		if patch.ExpectedVersion != nil || patch.ExpectedPrecondition != nil {
			checks = append(checks, types.KVCheck{
				Keyspace:             patch.Keyspace,
				Key:                  patch.Key,
				ExpectedVersion:      patch.ExpectedVersion,
				ExpectedPrecondition: patch.ExpectedPrecondition,
			})
		}
	}

	parsed, err := parsePatches(patches)
	if err != nil {
		return nil, userErr(err)
	}

	ctx, span := d.tracer.Start(ctx, "PatchKVs")
	defer span.End()

	d.inflightCounter.Add(1)
	defer d.inflightCounter.Add(-1)

	stored, err := d.setConditionally(ctx, nil, parsed, newPreconditions(checks))
	if err != nil {
		if errors.Is(err, changelog.ErrConflict) {
			return nil, retriesExhaustedErr()
		}
		return nil, primitive.ReportSpan(span, err)
	}

	d.changeWatcherClient.NotifyChange()

	return &PatchResult{
		Version: stored.version,
		Values:  d.storedKVs(ctx, stored),
	}, nil
}

// patch is a types.KVPatch with its paths parsed
type patch struct {
	types.KVPatch

	ops []json.PatchOp
}

func (p patch) key() types.KVGet {
	return types.KVGet{Keyspace: p.Keyspace, Key: p.Key}
}

// parsePatches expects patches that are already validated
func parsePatches(items []types.KVPatch) ([]patch, error) {
	// the parts of a value are read again for each part of a path, so it cannot be unlimited
	const maxPathParts = 100

	patches := make([]patch, 0, len(items))
	for _, item := range items {
		ops := make([]json.PatchOp, 0, len(item.Ops))
		for i, op := range item.Ops {
			path, err := jqf.ParsePath(op.Path)
			if err != nil {
				return nil, fmt.Errorf("invalid path of operation %d for key: %s: %w", i, item.Key, err)
			}
			if len(path) > maxPathParts {
				return nil, fmt.Errorf("the path of operation %d has more than %d parts for key: %s", i, maxPathParts, item.Key)
			}

			if op.Op == types.PatchSet {
				if _, err = json.AnalyzePart(op.Value, path); err != nil {
					return nil, fmt.Errorf("invalid operation %d for key: %s: invalid value: %w", i, item.Key, err)
				}
			}

			ops = append(ops, json.PatchOp{Type: toPatchType(op.Op), Path: path, Value: op.Value})
		}
		patches = append(patches, patch{KVPatch: item, ops: ops})
	}
	return patches, nil
}

func toPatchType(op types.PatchOpType) json.PatchType {
	switch op {
	case types.PatchRemove:
		return json.PatchRemove
	case types.PatchIncrement:
		return json.PatchIncrement
	case types.PatchSet:
		return json.PatchSet
	default:
		// not reachable, as the patches are validated
		panic(fmt.Sprintf("BUG: unknown patch operation: %q", op))
	}
}

// applyPatches returns the values to write, current are the existing keys and vectors has theirs. A vector in them is a
// marker again, also one that is not patched, so the write stores it like any other. The size is that of the other values of the
// same write. Returns an error of KindPreconditionFailed with every patch that does not fit the current value.
func applyPatches(ctx context.Context, patches []patch, current []types.KV, vectors vectorsByKey, size int) ([]types.KVSet, error) {
	currentKVs := kvsByKey(current)

	var failures []PreconditionFailure
	values := make([]types.KVSet, 0, len(patches))
	for _, p := range patches {
		// a large document takes a while
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// the version is 0 when the key does not exist
		kv, exist := currentKVs[p.key()]
		document := kv.Value
		if !exist {
			document = types.JSON("{}")
		} else if ofKey := vectors[p.key()]; len(ofKey) != 0 {
			wrapped, err := json.WrapVectors(document, lo.Map(lo.Keys(ofKey), func(path string, _ int) []string {
				return vector.ParsePath(path)
			}))
			if err != nil {
				log.Panicf("BUG: the vectors of %s/%s at version %d are not in its value: %v", p.Keyspace, p.Key, kv.Version, err)
			}
			document = wrapped
		}

		result, err := json.ApplyPatch(document, p.ops)
		if err == nil {
			err = types.ValidateValueSize(result)
		}
		if err == nil {
			// several operations together can build a marker that is not valid
			_, err = json.Analyze(result)
		}
		if err != nil {
			reason := err.Error()
			if patchErr, ok := errors.AsType[*json.PatchError](err); ok {
				op := p.Ops[patchErr.Op]
				reason = fmt.Sprintf("operation %d (%s %s) does not fit: %s", patchErr.Op, op.Op, op.Path, patchErr.Err)
			}
			failures = append(failures, PreconditionFailure{
				Keyspace:       p.Keyspace,
				Key:            p.Key,
				CurrentVersion: kv.Version,
				Reason:         reason,
			})
			continue
		}
		if !json.IsValid(result) {
			log.Panicf("BUG: patching %s/%s at version %d results in an invalid value", p.Keyspace, p.Key, kv.Version)
		}

		size += len(p.Keyspace) + len(p.Key) + len(result)
		if size > types.MaxSetRequestSize {
			return nil, userErrFmt("the size of all values together must not exceed %d", types.MaxSetRequestSize)
		}

		// the time and not the TTL, so a patch does not extend it
		var expiresAt *expiremarker.ExpireMarker
		if kv.ExpiresAt != nil {
			expiresAt = &expiremarker.ExpireMarker{Time: kv.ExpiresAt}
		}
		values = append(values, types.KVSet{
			Keyspace:  p.Keyspace,
			Key:       p.Key,
			Value:     result,
			ExpiresAt: expiresAt,
		})
	}

	if len(failures) != 0 {
		return nil, &Error{Kind: KindPreconditionFailed, Err: &PreconditionError{Failures: failures}}
	}
	return values, nil
}

func kvsByKey(kvs []types.KV) map[types.KVGet]types.KV {
	return lo.SliceToMap(kvs, func(kv types.KV) (types.KVGet, types.KV) {
		return types.KVGet{Keyspace: kv.Keyspace, Key: kv.Key}, kv
	})
}

// storedKVs returns the documents of a write as a get would. The write is already stored, so instead of an error none
// are returned
func (d *DatabaseImpl) storedKVs(ctx context.Context, stored *storedSet) []types.KV {
	// the time of the write is read from its log
	defer d.vtrackerClient.Add(stored.version)()

	writeTimestamp := sync.OnceValues(func() (*time.Time, error) {
		return d.changelogClient.GetWriteTimestampByVersion(ctx, stored.version)
	})

	kvs := make([]types.KV, 0, len(stored.values))
	for _, value := range stored.values {
		if value.IsDeleted {
			continue
		}

		kv, err := storedKV(value, stored.version, writeTimestamp)
		if err != nil {
			slog.ErrorContext(ctx, "err building the values of a stored write, they are not returned",
				"version", stored.version,
				"err", err)
			return nil
		}
		kvs = append(kvs, kv)
	}
	return kvs
}

func storedKV(value types.KVSet, version uint64, writeTimestamp func() (*time.Time, error)) (types.KV, error) {
	kv := types.KV{
		Keyspace: value.Keyspace,
		Key:      value.Key,
		Version:  version,
		Value:    value.Value,
	}

	analysis, err := json.Analyze(value.Value)
	if err != nil {
		log.Panicf("BUG: the markers in the value of %s/%s are not validated: %v", value.Keyspace, value.Key, err)
	}

	kv.Value, err = json.SetWriteVersion(value.Value, analysis.WriteVersionPaths, version)
	if err != nil {
		log.Panicf("BUG: setting write version in the value of %s/%s: %v", value.Keyspace, value.Key, err)
	}

	kv.Value, err = json.SetVectors(kv.Value, analysis.Vectors)
	if err != nil {
		log.Panicf("BUG: setting vectors in the value of %s/%s: %v", value.Keyspace, value.Key, err)
	}

	if len(analysis.WriteTimestampPaths) != 0 {
		t, err := writeTimestamp()
		if err != nil {
			return types.KV{}, err
		}

		kv.Value, err = json.SetWriteTimestamp(kv.Value, analysis.WriteTimestampPaths, *t)
		if err != nil {
			log.Panicf("BUG: setting write timestamps in the value of %s/%s: %v", value.Keyspace, value.Key, err)
		}
	}

	if value.ExpiresAt != nil {
		expiresAt, err := expiremarker.FromStorage(expiremarker.ToStorage(*value.ExpiresAt), writeTimestamp)
		if err != nil {
			return types.KV{}, err
		}
		kv.ExpiresAt = expiresAt
	}
	return kv, nil
}
