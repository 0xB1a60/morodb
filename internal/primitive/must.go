package primitive

import (
	"log"
	"strconv"
)

func MustUint64(value string) uint64 {
	v, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		log.Panicf("BUG: decoding string to uint64: %v", err)
	}
	return v
}

func MustBool(value string) bool {
	v, err := strconv.ParseBool(value)
	if err != nil {
		log.Panicf("BUG: decoding string to bool: %v", err)
	}
	return v
}
