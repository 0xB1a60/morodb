package types

import (
	"fmt"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/json"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

// KVPatch changes the current value of a key, starting from {} when the key does not exist. It cannot change the expiry:
// an existing key keeps the one it has, and a new key never expires
type KVPatch struct {
	Keyspace string
	Key      string

	// Ops are applied in order, there must be between 1 and 1024
	Ops []PatchOp

	// ExpectedVersion is the version the key must have before the patch, 0 means the key should not exist
	ExpectedVersion *uint64

	// ExpectedPrecondition is a filter the value before the patch must match. It never matches a key that does not
	// exist or has expired, not even with a "not present" condition. Cannot be combined with ExpectedVersion.
	ExpectedPrecondition *jqf.Filter
}

// KVPatchWrite is a KVPatch without conditions, those are given as KVCheck
type KVPatchWrite struct {
	Keyspace string
	Key      string

	// Ops are applied in order, there must be between 1 and 1024
	Ops []PatchOp
}

type PatchOp struct {
	Op PatchOpType

	// Path is a jqf path without fan-out, such as orders[0].price
	Path string

	// Value is any JSON value, not used by PatchRemove
	Value JSON
}

type PatchOpType string

const (
	// PatchSet sets a field or an array element, with any missing parents. A parent of another type is replaced
	PatchSet PatchOpType = "set"
	// PatchRemove removes a field or an array element, and does nothing when it is missing
	PatchRemove PatchOpType = "remove"
	// PatchIncrement adds to a number. A missing one is created with the amount, any other type fails
	PatchIncrement PatchOpType = "increment"
)

// maxPatchOps is how many operations a single key can have
const maxPatchOps = 1024

// ValidatePatches does not validate the paths, they are validated when they are parsed
func ValidatePatches(patches []KVPatch) error {
	if len(patches) == 0 {
		return fmt.Errorf("at least one patch must be specified")
	}

	size := 0
	for _, patch := range patches {
		size += patchSize(patch.Keyspace, patch.Key, patch.Ops)
	}
	if size > MaxSetRequestSize {
		return fmt.Errorf("request size must not exceed %d (got %d)", MaxSetRequestSize, size)
	}

	keys := lo.Map(patches, func(item KVPatch, _ int) KVGet {
		return KVGet{Keyspace: item.Keyspace, Key: item.Key}
	})
	if err := ValidateKeys(keys); err != nil {
		return err
	}

	for _, patch := range patches {
		if patch.ExpectedPrecondition != nil {
			if patch.ExpectedPrecondition.Raw == "" {
				return fmt.Errorf("expected precondition must not be empty for key: %s", patch.Key)
			}

			if patch.ExpectedVersion != nil {
				return fmt.Errorf("either expected version or expected precondition must be specified, not both, for key: %s", patch.Key)
			}
		}

		if err := validatePatch(patch.Key, patch.Ops); err != nil {
			return err
		}
	}
	return nil
}

func patchSize(keyspace, key string, ops []PatchOp) int {
	size := len(keyspace) + len(key)
	for _, op := range ops {
		size += len(op.Path) + len(op.Value)
	}
	return size
}

func validatePatch(key string, ops []PatchOp) error {
	if len(ops) == 0 {
		return fmt.Errorf("at least one operation must be specified for key: %s", key)
	}

	if len(ops) > maxPatchOps {
		return fmt.Errorf("specify at most %d operations for key: %s", maxPatchOps, key)
	}

	for i, op := range ops {
		if err := validatePatchOp(op); err != nil {
			return fmt.Errorf("invalid operation %d for key: %s: %w", i, key, err)
		}
	}
	return nil
}

func validatePatchOp(op PatchOp) error {
	switch op.Op {
	case PatchRemove:
		return nil
	case PatchSet, PatchIncrement:
	case "":
		return fmt.Errorf("op must be specified")
	default:
		return fmt.Errorf("unknown op: %q", op.Op)
	}

	if len(op.Value) == 0 {
		return fmt.Errorf("value must be specified")
	}

	if len(op.Value) > maxValueSize {
		return fmt.Errorf("value too large")
	}

	if !json.IsValidAny(op.Value) {
		return fmt.Errorf("invalid value")
	}

	if _, err := json.Analyze(op.Value); err != nil {
		return fmt.Errorf("invalid value: %w", err)
	}

	if op.Op == PatchIncrement {
		if err := json.ValidateAmount(op.Value); err != nil {
			return fmt.Errorf("invalid value: %w", err)
		}
	}
	return nil
}
