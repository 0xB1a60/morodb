package compression

import (
	"github.com/minio/minlz"
)

func CalculateType(value []byte) Type {
	const (
		minSizeToCompress = 1_024
	)

	if len(value) < minSizeToCompress {
		return None
	}

	if len(value) <= minlz.MaxBlockSize {
		return MinLZ
	}
	return S2
}
