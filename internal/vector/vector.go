// Package vector has the limits and the stored format of vectors
package vector

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
)

// MaxDimensions is how many numbers a vector can have
const MaxDimensions = 4096

// BytesPerNumber is the size of a number in an encoded vector
const BytesPerNumber = 4

// Parse returns the number that a text of JSON or JQF has as a float32. It fails when the number is too large for one,
// while one that is too small becomes 0
func Parse(text string) (float32, error) {
	number, err := strconv.ParseFloat(text, 32)
	if err != nil {
		return 0, fmt.Errorf("the number %s is too large for a float32", text)
	}
	return float32(number), nil
}

// Encode returns the numbers one after another as little-endian float32, which is how they are stored and compared
func Encode(numbers []float32) []byte {
	encoded := make([]byte, 0, len(numbers)*BytesPerNumber)
	for _, number := range numbers {
		encoded = binary.LittleEndian.AppendUint32(encoded, math.Float32bits(number))
	}
	return encoded
}

// Dimensions returns how many numbers an encoded vector has
func Dimensions(encoded []byte) int {
	return len(encoded) / BytesPerNumber
}

// HasOnlyZeros reports whether an encoded vector has no direction. -0 is a zero too
func HasOnlyZeros(encoded []byte) bool {
	// not with lo.Chunk, which allocates for every number
	for i := 0; i < len(encoded); i += BytesPerNumber {
		if math.Float32frombits(binary.LittleEndian.Uint32(encoded[i:])) != 0 {
			return false
		}
	}
	return true
}
