package types

import (
	"cmp"
	"hash/maphash"
	"slices"
)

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
