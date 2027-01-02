// Package sqlitevec calculates the distance between two vectors with the functions of sqlite-vec
// (https://github.com/asg017/sqlite-vec), which is compiled in this package against the SQLite of go-sqlite3.
//
// The functions are also added to every new SQLite connection, as vec_distance_cosine and vec_distance_L2. They are the
// same ones, so a query and Go code always get the same distance
package sqlitevec

/*
#cgo CFLAGS: -O3 -DSQLITE_CORE -DSQLITE_VEC_STATIC -DSQLITE_VEC_OMIT_FS -I${SRCDIR}/../../pkg/cksumvfs
#cgo arm64 CFLAGS: -DSQLITE_VEC_ENABLE_NEON
#cgo !windows LDFLAGS: -lm

#include <stddef.h>

extern float morodb_vec_cosine(const void *a, const void *b, size_t dimensions);
extern float morodb_vec_euclidean(const void *a, const void *b, size_t dimensions);
extern int morodb_vec_register(void);
*/
import "C"

import (
	"fmt"
	"log"
	"unsafe"

	_ "github.com/mattn/go-sqlite3"
)

// bytesPerNumber is the size of a float32
const bytesPerNumber = 4

func init() {
	if rc := C.morodb_vec_register(); rc != 0 {
		panic(fmt.Sprintf("sqlitevec: register failed (rc=%d)", int(rc)))
	}
}

// Cosine returns the cosine distance of two vectors of the same length, which are float32 numbers as bytes.
// It is NaN when one of them has only zeros
func Cosine(a, b []byte) float64 {
	dimensions := ensureSameLength(a, b)
	return float64(C.morodb_vec_cosine(unsafe.Pointer(&a[0]), unsafe.Pointer(&b[0]), dimensions))
}

// Euclidean returns the euclidean distance of two vectors of the same length, which are float32 numbers as bytes
func Euclidean(a, b []byte) float64 {
	dimensions := ensureSameLength(a, b)
	return float64(C.morodb_vec_euclidean(unsafe.Pointer(&a[0]), unsafe.Pointer(&b[0]), dimensions))
}

func ensureSameLength(a, b []byte) C.size_t {
	if len(a) != len(b) || len(a) == 0 || len(a)%bytesPerNumber != 0 {
		log.Panicf("BUG: cannot compare vectors of %d and %d bytes", len(a), len(b))
	}
	return C.size_t(len(a) / bytesPerNumber)
}
