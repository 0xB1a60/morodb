package types

import (
	"fmt"

	"github.com/0xB1a60/morodb/internal/json"
	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
)

type KVSet struct {
	Keyspace string
	Key      string

	Value     JSON
	IsDeleted bool

	// ExpectedVersion is the version the key must currently have, 0 means the key should not exist.
	// At most 10240 values in a single set can have it or ExpectedPrecondition.
	ExpectedVersion *uint64

	// ExpectedPrecondition is a filter the current value of the key must match. It never matches a key that does not
	// exist or has expired, not even with a "not present" condition. Cannot be combined with ExpectedVersion.
	ExpectedPrecondition *jqf.Filter

	ExpiresAt *expiremarker.ExpireMarker
}

// KVCompareAndSet is a KVSet without ExpectedVersion and ExpectedPrecondition, as compare and set
// already guarantees that nothing has changed since the keys were read.
type KVCompareAndSet struct {
	Keyspace string
	Key      string

	Value     JSON
	IsDeleted bool

	ExpiresAt *expiremarker.ExpireMarker
}

type BlockFileSet struct {
	Keyspace     string
	Name         string
	KeyspacePath string
	Checksum     string

	IndexChecksum *string

	Count         uint64
	ExpiringCount uint64

	Low  string
	High string
}

type BlockSet struct {
	Version uint64

	Blocks []BlockFileSet
}

// MaxSetRequestSize is the upper bound for the total size of a single set request.
const MaxSetRequestSize = 512 << 20 // 512 MiB

func ValidateKVSet(values []KVSet) error {
	if len(values) == 0 {
		return fmt.Errorf("at least one key must be specified")
	}

	size := 0
	for _, value := range values {
		size += len(value.Keyspace)
		size += len(value.Key)
		size += len(value.Value)
	}

	if size > MaxSetRequestSize {
		return fmt.Errorf("request size must not exceed %d (got %d)", MaxSetRequestSize, size)
	}

	idx := make(map[KVGet]struct{}, len(values))
	for _, value := range values {
		if err := ValidateKeyspace(value.Keyspace); err != nil {
			return err
		}

		if err := ValidateKey(value.Key); err != nil {
			return err
		}

		ck := KVGet{Keyspace: value.Keyspace, Key: value.Key}
		if _, ok := idx[ck]; ok {
			return fmt.Errorf("duplicate key detected: %s/%s", value.Keyspace, value.Key)
		}
		idx[ck] = struct{}{}

		if value.ExpectedPrecondition != nil {
			if value.ExpectedPrecondition.Raw == "" {
				return fmt.Errorf("expected precondition must not be empty for key: %s", value.Key)
			}

			if value.ExpectedVersion != nil {
				return fmt.Errorf("either expected version or expected precondition must be specified, not both, for key: %s", value.Key)
			}
		}

		if value.IsDeleted {
			if value.ExpectedVersion != nil && *value.ExpectedVersion == 0 {
				return fmt.Errorf("expected version must be greater than zero when deleting key: %s", value.Key)
			}

			if len(value.Value) != 0 {
				return fmt.Errorf("value must not be set when deleting key: %s", value.Key)
			}

			if value.ExpiresAt != nil {
				return fmt.Errorf("expires at must not be set when deleting key: %s", value.Key)
			}
		} else {
			if err := validateValue(value.Value); err != nil {
				return err
			}
		}

		if value.ExpiresAt != nil {
			if err := expiremarker.Validate(*value.ExpiresAt); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateValue(value JSON) error {
	const maxValueSize = 16 << 20 // 16MB

	if len(value) > maxValueSize {
		return fmt.Errorf("value too large")
	}

	if !json.IsValid(value) {
		return fmt.Errorf("invalid value")
	}
	return nil
}
