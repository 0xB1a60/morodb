package storage

import (
	"fmt"

	"github.com/fxamacker/cbor/v2"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

// KVMetadata is what a log has about a value next to it
type KVMetadata struct {
	WriteTimestampPaths [][]jqf.PathSegment
}

// storedKVMetadata is the format of KVMetadata in the logs
type storedKVMetadata struct {
	WriteTimestampPaths [][]storedPathSegment `cbor:"1,keyasint"`
}

// storedPathSegment is an index when it has one, otherwise a field name. The path of a marker has no fan-out
type storedPathSegment struct {
	Key   string `cbor:"1,keyasint,omitempty"`
	Index *int   `cbor:"2,keyasint,omitempty"`
}

func (m KVMetadata) Encode() ([]byte, error) {
	raw, err := cbor.Marshal(storedKVMetadata{
		WriteTimestampPaths: convertPaths(m.WriteTimestampPaths, func(segment jqf.PathSegment) storedPathSegment {
			return storedPathSegment{Key: segment.Key, Index: segment.Index}
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("marshaling metadata: %w", err)
	}
	return raw, nil
}

func DecodeKVMetadata(raw []byte) (KVMetadata, error) {
	var stored storedKVMetadata
	if err := cbor.Unmarshal(raw, &stored); err != nil {
		return KVMetadata{}, fmt.Errorf("unmarshaling metadata: %w", err)
	}

	return KVMetadata{
		WriteTimestampPaths: convertPaths(stored.WriteTimestampPaths, func(segment storedPathSegment) jqf.PathSegment {
			return jqf.PathSegment{Key: segment.Key, Index: segment.Index}
		}),
	}, nil
}

func convertPaths[From, To any](paths [][]From, convert func(From) To) [][]To {
	return lo.Map(paths, func(path []From, _ int) []To {
		return lo.Map(path, func(segment From, _ int) To {
			return convert(segment)
		})
	})
}
