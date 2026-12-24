package morodb

import (
	"fmt"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// PreconditionFailure is a key whose current state does not match its ExpectedVersion or ExpectedPrecondition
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

// preconditions are the ExpectedVersion and ExpectedPrecondition of the values of a set
type preconditions struct {
	values  []types.KVSet
	filters map[types.KVGet]jqf.CompiledFilter
}

func hasPrecondition(value types.KVSet) bool {
	return value.ExpectedVersion != nil || value.ExpectedPrecondition != nil
}

func newPreconditions(values []types.KVSet) preconditions {
	p := preconditions{
		filters: make(map[types.KVGet]jqf.CompiledFilter),
	}
	for _, value := range values {
		if !hasPrecondition(value) {
			continue
		}
		p.values = append(p.values, value)

		if value.ExpectedPrecondition != nil {
			p.filters[types.KVGet{Keyspace: value.Keyspace, Key: value.Key}] = jqf.Compile(*value.ExpectedPrecondition)
		}
	}
	return p
}

func (p preconditions) keys() []types.KVGet {
	keys := make([]types.KVGet, 0, len(p.values))
	for _, value := range p.values {
		keys = append(keys, types.KVGet{Keyspace: value.Keyspace, Key: value.Key})
	}
	return keys
}

// check returns an error of KindPreconditionFailed when a value does not match, current are the existing keys
func (p preconditions) check(current []types.KV, evalCtx jqf.EvalContext) error {
	currentKVs := make(map[types.KVGet]types.KV, len(current))
	for _, kv := range current {
		currentKVs[types.KVGet{Keyspace: kv.Keyspace, Key: kv.Key}] = kv
	}

	var failures []PreconditionFailure
	for _, value := range p.values {
		key := types.KVGet{Keyspace: value.Keyspace, Key: value.Key}

		// the version is 0 when the key does not exist
		kv, exist := currentKVs[key]

		reason := p.mismatch(value, kv, exist, evalCtx)
		if reason == "" {
			continue
		}
		failures = append(failures, PreconditionFailure{
			Keyspace:       value.Keyspace,
			Key:            value.Key,
			CurrentVersion: kv.Version,
			Reason:         reason,
		})
	}

	if len(failures) == 0 {
		return nil
	}
	return &Error{Kind: KindPreconditionFailed, Err: &PreconditionError{Failures: failures}}
}

// mismatch returns why the value cannot be written, empty when it can
func (p preconditions) mismatch(value types.KVSet, kv types.KV, exist bool, evalCtx jqf.EvalContext) string {
	if value.ExpectedVersion != nil {
		expected := *value.ExpectedVersion
		switch {
		case expected == 0 && exist:
			return fmt.Sprintf("expected a new key, but it already exists at version %d", kv.Version)
		case expected != 0 && !exist:
			return fmt.Sprintf("expected version %d, but the key does not exist", expected)
		case expected != kv.Version:
			return fmt.Sprintf("expected version %d differs from the current version %d", expected, kv.Version)
		}
	}

	if value.ExpectedPrecondition != nil {
		if !exist {
			return "expected precondition cannot match, as the key does not exist"
		}

		filter := p.filters[types.KVGet{Keyspace: value.Keyspace, Key: value.Key}]
		if !filter.Apply(gjson.Parse(primitive.BytesToString(kv.Value)), evalCtx) {
			return fmt.Sprintf("the value at version %d does not match the expected precondition", kv.Version)
		}
	}
	return ""
}
