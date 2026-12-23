package primitive

import (
	"unsafe"
)

func BytesToString(b []byte) string {
	return unsafe.String(unsafe.SliceData(b), len(b))
}

func OptsToCfg[T any, O ~func(*T)](opts ...O) T {
	if len(opts) == 0 {
		var zero T
		return zero
	}

	var cfg T
	for _, o := range opts {
		o(&cfg)
	}
	return cfg
}
