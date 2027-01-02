package json

import (
	"strconv"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

// SetWriteTimestamp returns doc with t at the paths of its write timestamp markers
func SetWriteTimestamp(doc []byte, paths [][]jqf.PathSegment, t time.Time) ([]byte, error) {
	return setAll(doc, paths, strconv.Quote(t.UTC().Format(time.RFC3339)))
}

// SetWriteVersion returns doc with the version at the paths of its write version markers
func SetWriteVersion(doc []byte, paths [][]jqf.PathSegment, version uint64) ([]byte, error) {
	return setAll(doc, paths, strconv.FormatUint(version, 10))
}

// setAll does not change doc, but returns it when there are no paths
func setAll(doc []byte, paths [][]jqf.PathSegment, value string) ([]byte, error) {
	if len(paths) == 0 {
		return doc, nil
	}

	raw := []byte(value)
	return ApplyPatch(doc, lo.Map(paths, func(path []jqf.PathSegment, _ int) PatchOp {
		return PatchOp{Type: PatchSet, Path: path, Value: raw}
	}))
}

// SetVectors returns doc with the numbers at the paths of its vector markers. It does not change doc, but returns it
// when there are no vectors
func SetVectors(doc []byte, vectors []Vector) ([]byte, error) {
	if len(vectors) == 0 {
		return doc, nil
	}

	return ApplyPatch(doc, lo.Map(vectors, func(item Vector, _ int) PatchOp {
		return PatchOp{Type: PatchSet, Path: toSegments(item.Path), Value: []byte(item.Value)}
	}))
}

// WrapVectors is the opposite of SetVectors: it returns doc with a vector marker around the arrays at the paths
func WrapVectors(doc []byte, paths [][]string) ([]byte, error) {
	if len(paths) == 0 {
		return doc, nil
	}

	return ApplyPatch(doc, lo.Map(paths, func(path []string, _ int) PatchOp {
		return PatchOp{Type: patchWrapVector, Path: toSegments(path)}
	}))
}

func toSegments(names []string) []jqf.PathSegment {
	return lo.Map(names, func(name string, _ int) jqf.PathSegment {
		return jqf.PathSegment{Key: name}
	})
}
