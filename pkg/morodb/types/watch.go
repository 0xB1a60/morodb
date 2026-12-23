package types

import (
	"fmt"
	"log"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

type WatchFilter struct {
	Keyspace *string

	// Keys is kept by the subscription as given, it must not be modified after WatchKVs
	// (e.g. by reusing the slice), the subscription would watch other keys than it was created for
	Keys []KVGet

	// ValueFilter delivers only the changes whose value matches it. Deletes have no value, so they never match:
	// a consumer is not told that a key it received was deleted, nor that a key changed to no longer match
	ValueFilter *jqf.Filter
}

func (f *WatchFilter) Validate() error {
	if f.ValueFilter != nil && f.ValueFilter.Raw == "" {
		return fmt.Errorf("value filter must be created with jqf.Parse, its expression is empty")
	}

	if f.Keyspace != nil {
		if err := ValidateKeyspace(*f.Keyspace); err != nil {
			return err
		}

		if len(f.Keys) != 0 {
			return fmt.Errorf("when the keyspace filter is used, keys must not be specified")
		}
		return nil
	}

	if f.Keys != nil {
		if len(f.Keys) == 0 {
			return fmt.Errorf("when keys filter type is used, keys must not be empty")
		}

		if f.ValueFilter != nil {
			return fmt.Errorf("when keys filter type is used, value filter must not be specified")
		}

		return ValidateKeys(f.Keys)
	}
	return nil
}

func WatchAll() WatchFilter {
	return WatchFilter{}
}

func WatchKeyspace(keyspace string) WatchFilter {
	return WatchFilter{
		Keyspace: &keyspace,
	}
}

// WatchSpecificKeys watches the changes of values, which must not be modified after WatchKVs (see WatchFilter.Keys)
func WatchSpecificKeys(values []KVGet) WatchFilter {
	if values == nil {
		log.Panic("BUG: values must not be nil")
	}

	return WatchFilter{
		Keys: values,
	}
}

// WatchValue watches the changes whose value matches filter, deletes are not delivered (see WatchFilter.ValueFilter)
func WatchValue(filter jqf.Filter) WatchFilter {
	return WatchFilter{
		ValueFilter: &filter,
	}
}
