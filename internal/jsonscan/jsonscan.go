// Package jsonscan finds values in JSON documents without parsing the parts that are not needed.
//
// It expects valid JSON. A damaged document never causes a panic or a read outside of it: most damage is reported as
// Damaged, the rest gives a wrong value.
package jsonscan

import (
	"encoding/binary"
	"math/bits"
)

// Damaged is returned instead of an offset when the document ends too early or has an unexpected character
const Damaged = -1

const (
	blockSize = 64

	lowBits  = 0x0101010101010101
	highBits = 0x8080808080808080
)

var blankBlock = func() [blockSize]byte {
	var block [blockSize]byte
	for i := range block {
		block[i] = ' '
	}
	return block
}()

// Space returns the offset of the first character at or after i that is not whitespace, len(b) if there is none
func Space(b []byte, i int) int {
	for i < len(b) && b[i] <= ' ' {
		i++
	}
	return i
}

// Skip returns the end of the value that starts at i
func Skip(b []byte, i int) int {
	switch b[i] {
	case '"':
		end, _ := String(b, i+1)
		return end
	case '{':
		return SkipContainer(b, i+1, '{', '}')
	case '[':
		return SkipContainer(b, i+1, '[', ']')
	}
	return Scalar(b, i)
}

// Scalar returns the end of the number, true, false or null that starts at i
func Scalar(b []byte, i int) int {
	start := i
	for i < len(b) && b[i] > ' ' && b[i] != ',' && b[i] != '}' && b[i] != ']' {
		i++
	}
	if i == start {
		return Damaged
	}
	return i
}

// SkipContainer returns the end of the object or array that i is directly inside of. i must not be inside a string.
// opening and closing are the brackets of the container, the other kind is ignored.
func SkipContainer(b []byte, i int, opening byte, closing byte) int {
	if !hasBlocks {
		return skipContainerGo(b, i, opening, closing)
	}

	depth, inString, escape := 1, uint64(0), uint64(0)
	if n := (len(b) - i) &^ (blockSize - 1); n > 0 {
		var end int
		end, depth, inString, escape = skipBlocks(&b[i], n, opening, closing, depth, inString, escape)
		if end >= 0 {
			return i + end
		}
		i += n
	}

	tail := blankBlock
	copy(tail[:], b[i:])
	end, _, _, _ := skipBlocks(&tail[0], blockSize, opening, closing, depth, inString, escape)
	if end < 0 {
		return Damaged
	}
	return i + end
}

// shortString returns the end of the string whose content starts at i if it is found in the first 8 bytes, otherwise 0.
// It is small enough to be inlined.
func shortString(b []byte, i int) int {
	if i+8 > len(b) {
		return 0
	}
	word := binary.LittleEndian.Uint64(b[i:])
	quote, backslash := word^(lowBits*'"'), word^(lowBits*'\\')
	// only the lowest bit that is set is exact, which is the one used
	found := ((quote-lowBits)&^quote | (backslash-lowBits)&^backslash) & highBits
	end := i + bits.TrailingZeros64(found)>>3
	if found == 0 || b[end] != '"' {
		return 0
	}
	return end + 1
}

// String returns the end of the string whose content starts at i, after the closing quote, and whether it has escapes
func String(b []byte, i int) (int, bool) {
	// most strings are short
	for n := 0; n < 3 && i+8 <= len(b); n++ {
		word := binary.LittleEndian.Uint64(b[i:])
		quote, backslash := word^(lowBits*'"'), word^(lowBits*'\\')
		// only the lowest bit that is set is exact, which is the one used
		found := ((quote-lowBits)&^quote | (backslash-lowBits)&^backslash) & highBits
		if found == 0 {
			i += 8
			continue
		}
		i += bits.TrailingZeros64(found) >> 3
		if b[i] == '"' {
			return i + 1, false
		}
		break
	}

	return longString(b, i)
}

func longString(b []byte, i int) (int, bool) {
	if !hasBlocks {
		return stringGo(b, i)
	}

	escape, escapes := uint64(0), uint64(0)
	if n := (len(b) - i) &^ (blockSize - 1); n > 0 {
		var end int
		end, escape, escapes = quoteBlocks(&b[i], n, escape)
		if end >= 0 {
			return i + end, escapes != 0
		}
		i += n
	}

	tail := blankBlock
	copy(tail[:], b[i:])
	end, _, tailEscapes := quoteBlocks(&tail[0], blockSize, escape)
	if end < 0 {
		return Damaged, false
	}
	return i + end, escapes|tailEscapes != 0
}

// First returns the offset of the first element of a container, i is the offset after its opening bracket.
// If the container is empty it returns the offset after the closing bracket and true. Damaged always comes with true.
func First(b []byte, i int, closing byte) (int, bool) {
	// small enough to be inlined, as most documents have no whitespace here
	if i < len(b) && b[i] > ' ' && b[i] != closing {
		return i, false
	}
	return firstSpaced(b, i, closing)
}

func firstSpaced(b []byte, i int, closing byte) (int, bool) {
	i = Space(b, i)
	if i >= len(b) {
		return Damaged, true
	}
	if b[i] == closing {
		return i + 1, true
	}
	return i, false
}

// Next returns the offset of the element after the one that ends at i.
// At the end of the container it returns the offset after the closing bracket and true. Damaged always comes with true.
func Next(b []byte, i int, closing byte) (int, bool) {
	for i < len(b) && b[i] <= ' ' {
		i++
	}
	if i >= len(b) {
		return Damaged, true
	}
	if b[i] == closing {
		return i + 1, true
	}
	if b[i] != ',' {
		return Damaged, true
	}
	i++
	for i < len(b) && b[i] <= ' ' {
		i++
	}
	if i >= len(b) {
		return Damaged, true
	}
	return i, false
}
