package jsonscan

import "sync"

// manyKeys is the number of keys from which a map is faster than comparing one after the other
const manyKeys = 12

// Keys is a set of keys to look for in objects
type Keys struct {
	names []string
	// index is only set for many keys
	index map[string]int
}

// NewKeys returns the set of names, which must not contain duplicates. names must not be changed afterwards.
func NewKeys(names []string) Keys {
	keys := Keys{names: names}
	if len(names) >= manyKeys {
		keys.index = make(map[string]int, len(names))
		for i, name := range names {
			keys.index[name] = i
		}
	}
	return keys
}

// Len returns the number of keys
func (k *Keys) Len() int {
	return len(k.names)
}

// Find looks for the first member with one of the keys, from the member at i on. It returns the position of the key in
// the set and the offset of its value.
// If there is none, it returns -1 and the offset after the object, or -1 and Damaged.
func (k *Keys) Find(b []byte, i int) (int, int) {
	// this is Key, Skip and Next in one loop, as the calls cost more than the work in small documents
	for {
		if b[i] != '"' {
			return -1, Damaged
		}
		start := i + 1
		end, escaped := shortString(b, start), false
		if end == 0 {
			end, escaped = String(b, start)
			if end < 0 {
				return -1, Damaged
			}
		}

		i = end
		for i < len(b) && b[i] <= ' ' {
			i++
		}
		if i >= len(b) || b[i] != ':' {
			return -1, Damaged
		}
		i++
		for i < len(b) && b[i] <= ' ' {
			i++
		}
		if i >= len(b) {
			return -1, Damaged
		}

		key := b[start : end-1]
		if escaped || k.index != nil {
			if found := k.position(key, escaped); found >= 0 {
				return found, i
			}
		} else {
			for found, name := range k.names {
				if string(key) == name {
					return found, i
				}
			}
		}

		switch b[i] {
		case '"':
			end = shortString(b, i+1)
			if end == 0 {
				end, _ = String(b, i+1)
			}
		case '{':
			end = SkipContainer(b, i+1, '{', '}')
		case '[':
			end = SkipContainer(b, i+1, '[', ']')
		default:
			end = Scalar(b, i)
		}
		if end < 0 {
			return -1, Damaged
		}

		i = end
		for i < len(b) && b[i] <= ' ' {
			i++
		}
		if i >= len(b) {
			return -1, Damaged
		}
		if b[i] == '}' {
			return -1, i + 1
		}
		if b[i] != ',' {
			return -1, Damaged
		}
		i++
		for i < len(b) && b[i] <= ' ' {
			i++
		}
		if i >= len(b) {
			return -1, Damaged
		}
	}
}

func (k *Keys) position(key []byte, escaped bool) int {
	if escaped {
		return k.escapedPosition(key)
	}
	if k.index != nil {
		if i, ok := k.index[string(key)]; ok {
			return i
		}
		return -1
	}
	for i, name := range k.names {
		if string(key) == name {
			return i
		}
	}
	return -1
}

var keyBuffers = sync.Pool{New: func() any { return new([]byte) }}

func (k *Keys) escapedPosition(key []byte) int {
	buffer := keyBuffers.Get().(*[]byte)
	defer keyBuffers.Put(buffer)
	*buffer = AppendUnescaped((*buffer)[:0], key)
	return k.position(*buffer, false)
}
