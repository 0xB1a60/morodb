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
