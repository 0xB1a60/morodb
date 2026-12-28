package types

import (
	"fmt"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

// KVCheck is a condition on the current state of a key, which does not have to be one of the written keys.
// It must have exactly one of ExpectedVersion, ExpectedPrecondition and MustExist.
type KVCheck struct {
	Keyspace string
	Key      string

	// ExpectedVersion is the version the key must currently have, 0 means that the key must not exist
	ExpectedVersion *uint64

	// ExpectedPrecondition is a filter the current value of the key must match. It never matches a key that does not
	// exist or has expired, not even with a "not present" condition.
	ExpectedPrecondition *jqf.Filter

	// MustExist requires the key to exist, with any version and value
	MustExist bool
}

// KVWrite is a KVSet without conditions, those are given as KVCheck
type KVWrite struct {
	Keyspace string
	Key      string

	Value     JSON
	IsDeleted bool

	ExpiresAt *expiremarker.ExpireMarker
}

// ValidateTransaction does not validate the writes on their own, they follow the rules of ValidateKVSet. The paths of
// the patches are validated when they are parsed
func ValidateTransaction(checks []KVCheck, writes []KVWrite, patches []KVPatchWrite) error {
	if len(checks) == 0 {
		return fmt.Errorf("at least one check must be specified")
	}

	if len(writes) == 0 && len(patches) == 0 {
		return fmt.Errorf("at least one write or patch must be specified")
	}

	if len(checks) > maxKeys {
		return fmt.Errorf("specify at most %d checks", maxKeys)
	}

	idx := make(map[KVGet]KVCheck, len(checks))
	for _, check := range checks {
		if err := validateKVCheck(check); err != nil {
			return err
		}

		ck := KVGet{Keyspace: check.Keyspace, Key: check.Key}
		if _, ok := idx[ck]; ok {
			return fmt.Errorf("duplicate check detected: %s/%s", check.Keyspace, check.Key)
		}
		idx[ck] = check
	}

	for _, write := range writes {
		if !write.IsDeleted {
			continue
		}

		check, ok := idx[KVGet{Keyspace: write.Keyspace, Key: write.Key}]
		if ok && check.ExpectedVersion != nil && *check.ExpectedVersion == 0 {
			return fmt.Errorf("expected version must be greater than zero when deleting key: %s", write.Key)
		}
	}

	if len(patches) == 0 {
		return nil
	}
	return validatePatchWrites(writes, patches)
}

func validatePatchWrites(writes []KVWrite, patches []KVPatchWrite) error {
	size := 0
	written := make(map[KVGet]struct{}, len(writes))
	for _, write := range writes {
		size += len(write.Keyspace) + len(write.Key) + len(write.Value)
		written[KVGet{Keyspace: write.Keyspace, Key: write.Key}] = struct{}{}
	}

	keys := make([]KVGet, 0, len(patches))
	for _, patch := range patches {
		size += patchSize(patch.Keyspace, patch.Key, patch.Ops)

		key := KVGet{Keyspace: patch.Keyspace, Key: patch.Key}
		if _, ok := written[key]; ok {
			return fmt.Errorf("a key can be either written or patched, not both: %s/%s", key.Keyspace, key.Key)
		}
		keys = append(keys, key)
	}

	if size > MaxSetRequestSize {
		return fmt.Errorf("request size must not exceed %d (got %d)", MaxSetRequestSize, size)
	}

	if err := ValidateKeys(keys); err != nil {
		return err
	}

	for _, patch := range patches {
		if err := validatePatch(patch.Key, patch.Ops); err != nil {
			return err
		}
	}
	return nil
}

func validateKVCheck(check KVCheck) error {
	if err := ValidateKeyspace(check.Keyspace); err != nil {
		return err
	}

	if err := ValidateKey(check.Key); err != nil {
		return err
	}

	conditions := 0
	if check.ExpectedVersion != nil {
		conditions++
	}
	if check.ExpectedPrecondition != nil {
		conditions++
	}
	if check.MustExist {
		conditions++
	}
	if conditions != 1 {
		return fmt.Errorf("exactly one of expected version, expected precondition and must exist must be specified for the check of key: %s", check.Key)
	}

	if check.ExpectedPrecondition != nil && check.ExpectedPrecondition.Raw == "" {
		return fmt.Errorf("expected precondition must not be empty for key: %s", check.Key)
	}
	return nil
}
