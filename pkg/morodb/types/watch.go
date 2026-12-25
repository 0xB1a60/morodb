package types

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"log"
	"slices"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

type WatchResult struct {
	// Values can be empty, then the result is only for its Snapshot.
	// A key that expired is deleted without a change, with the version it was last set at.
	// They are shared with other watches and must be treated as read-only,
	// including each value's bytes and ExpiresAt; copy them before modifying
	Values []WatchedKV

	// Snapshot resumes the watch after this result (see morodb.WithWatchSnapshot), store it once Values are processed.
	// It is nil when Err is set, and for watches that are not of specific keys
	Snapshot *SnapshotRead

	// Err is why the watch ended, the channel is closed after it
	Err error
}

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

var idSeed = maphash.MakeSeed()

func compareKV(a, b KVGet) int {
	if c := cmp.Compare(a.Keyspace, b.Keyspace); c != 0 {
		return c
	}
	return cmp.Compare(a.Key, b.Key)
}

// ContentId returns a content-derived 64-bit id for the filter
func (f *WatchFilter) ContentId() uint64 {
	// Only clone when the caller's slice needs sorting, so we never mutate it.
	keys := f.Keys
	if !slices.IsSortedFunc(keys, compareKV) {
		keys = slices.Clone(keys)
		slices.SortFunc(keys, compareKV)
	}

	// Small stack-backed scratch buffer; append spills to the heap only if a
	// filter is larger than this.
	var scratch [512]byte
	buf := scratch[:0]

	if f.Keyspace == nil {
		buf = append(buf, 0)
	} else {
		buf = append(buf, 1)
		buf = appendString(buf, *f.Keyspace)
	}

	buf = appendUint32(buf, uint32(len(keys)))
	for _, k := range keys {
		buf = appendString(buf, k.Keyspace)
		buf = appendString(buf, k.Key)
	}

	if f.ValueFilter == nil {
		buf = append(buf, 0)
	} else {
		buf = append(buf, 1)
		buf = appendString(buf, f.ValueFilter.Raw)
	}

	return maphash.Bytes(idSeed, buf)
}

func appendUint32(b []byte, n uint32) []byte {
	return append(b, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
}

// appendString writes a 4-byte big-endian length followed by the bytes,
// so ("ab","c") and ("a","bc") can never produce the same input.
func appendString(b []byte, s string) []byte {
	b = appendUint32(b, uint32(len(s)))
	return append(b, s...)
}
