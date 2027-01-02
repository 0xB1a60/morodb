package morodb

import (
	"fmt"
	"strings"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// PreconditionFailure is a key whose current state does not match what is expected of it
type PreconditionFailure struct {
	Keyspace string
	Key      string

	// CurrentVersion is 0 when the key does not exist
	CurrentVersion uint64
	Reason         string
}

// PreconditionError has every key that did not match, in the order they were given
type PreconditionError struct {
	Failures []PreconditionFailure
}

func (e *PreconditionError) Error() string {
	var sb strings.Builder
	sb.WriteString("precondition failed for ")
	for i, failure := range e.Failures {
		if i != 0 {
			sb.WriteString("; ")
		}
		fmt.Fprintf(&sb, "%s/%s: %s", failure.Keyspace, failure.Key, failure.Reason)
	}
	return sb.String()
}

// preconditions are what the current state of the keys must match, for a write to be allowed
type preconditions struct {
	checks []types.KVCheck
	// filters has an entry only for the checks with an ExpectedPrecondition
	filters map[types.KVGet]jqf.CompiledFilter
}

func newPreconditions(checks []types.KVCheck) preconditions {
	p := preconditions{
		checks:  checks,
		filters: make(map[types.KVGet]jqf.CompiledFilter),
	}
	for _, check := range checks {
		if check.ExpectedPrecondition != nil {
			p.filters[types.KVGet{Keyspace: check.Keyspace, Key: check.Key}] = jqf.Compile(*check.ExpectedPrecondition)
		}
	}
	return p
}

// checksOf returns the conditions that the values of a set have on their own keys
func checksOf(values []types.KVSet) []types.KVCheck {
	var checks []types.KVCheck
	for _, value := range values {
		if value.ExpectedVersion == nil && value.ExpectedPrecondition == nil {
			continue
		}
		checks = append(checks, types.KVCheck{
			Keyspace:             value.Keyspace,
			Key:                  value.Key,
			ExpectedVersion:      value.ExpectedVersion,
			ExpectedPrecondition: value.ExpectedPrecondition,
		})
	}
	return checks
}

func (p preconditions) keys() []types.KVGet {
	return lo.Map(p.checks, func(item types.KVCheck, _ int) types.KVGet {
		return types.KVGet{Keyspace: item.Keyspace, Key: item.Key}
	})
}

// needVectors reports whether a filter compares a vector
func (p preconditions) needVectors() bool {
	return lo.SomeBy(lo.Values(p.filters), func(filter jqf.CompiledFilter) bool {
		return len(filter.VectorConditions()) != 0
	})
}

// check returns an error of KindPreconditionFailed when a key does not match, current are the existing keys and
// vectors has theirs
func (p preconditions) check(current []types.KV, vectors vectorsByKey, evalCtx jqf.EvalContext) error {
	currentKVs := kvsByKey(current)

	var failures []PreconditionFailure
	for _, check := range p.checks {
		key := types.KVGet{Keyspace: check.Keyspace, Key: check.Key}

		// the version is 0 when the key does not exist
		kv, exist := currentKVs[key]

		evalCtx.Vectors = vectors.of(kv)
		reason := p.mismatch(check, kv, exist, evalCtx)
		if reason == "" {
			continue
		}
		failures = append(failures, PreconditionFailure{
			Keyspace:       check.Keyspace,
			Key:            check.Key,
			CurrentVersion: kv.Version,
			Reason:         reason,
		})
	}

	if len(failures) == 0 {
		return nil
	}
	return &Error{Kind: KindPreconditionFailed, Err: &PreconditionError{Failures: failures}}
}

// mismatch returns why the check does not hold, empty when it does
func (p preconditions) mismatch(check types.KVCheck, kv types.KV, exist bool, evalCtx jqf.EvalContext) string {
	if check.MustExist && !exist {
		return "expected an existing key, but the key does not exist"
	}

	if check.ExpectedVersion != nil {
		expected := *check.ExpectedVersion
		switch {
		case expected == 0 && exist:
			return fmt.Sprintf("expected a new key, but it already exists at version %d", kv.Version)
		case expected != 0 && !exist:
			return fmt.Sprintf("expected version %d, but the key does not exist", expected)
		case expected != kv.Version:
			return fmt.Sprintf("expected version %d differs from the current version %d", expected, kv.Version)
		}
	}

	if check.ExpectedPrecondition != nil {
		if !exist {
			return "expected precondition cannot match, as the key does not exist"
		}

		filter := p.filters[types.KVGet{Keyspace: check.Keyspace, Key: check.Key}]
		if !filter.Apply(gjson.Parse(primitive.BytesToString(kv.Value)), evalCtx) {
			return fmt.Sprintf("the value at version %d does not match the expected precondition", kv.Version)
		}
	}
	return ""
}
