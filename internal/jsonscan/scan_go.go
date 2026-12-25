package jsonscan

import (
	"encoding/binary"
	"math/bits"
)

// matches sets the high bit of every byte of word that is equal to c
func matches(word uint64, c byte) uint64 {
	x := word ^ lowBits*uint64(c)
	return ^((x&^highBits + ^uint64(highBits)) | x) & highBits
}

// skipContainerGo is SkipContainer for processors without an assembly version
func skipContainerGo(b []byte, i int, opening byte, closing byte) int {
	depth := 1
words:
	for i+8 <= len(b) {
		word := binary.LittleEndian.Uint64(b[i:])
		for found := matches(word, '"') | matches(word, opening) | matches(word, closing); found != 0; found &= found - 1 {
			at := i + bits.TrailingZeros64(found)>>3
			switch b[at] {
			case opening:
				depth++
			case closing:
				depth--
				if depth == 0 {
					return at + 1
				}
			default:
				i, _ = String(b, at+1)
				if i < 0 {
					return Damaged
				}
				continue words
			}
		}
		i += 8
	}

	for i < len(b) {
		switch b[i] {
		case opening:
			depth++
		case closing:
			depth--
			if depth == 0 {
				return i + 1
			}
		case '"':
			i, _ = String(b, i+1)
			if i < 0 {
				return Damaged
			}
			continue
		}
		i++
	}
	return Damaged
}

// stringGo is String for processors without an assembly version
func stringGo(b []byte, i int) (int, bool) {
	escaped := false
	for {
		for i+8 <= len(b) {
			word := binary.LittleEndian.Uint64(b[i:])
			found := matches(word, '"') | matches(word, '\\')
			if found != 0 {
				i += bits.TrailingZeros64(found) >> 3
				break
			}
			i += 8
		}
		for i < len(b) && b[i] != '"' && b[i] != '\\' {
			i++
		}
		if i >= len(b) {
			return Damaged, false
		}
		if b[i] == '"' {
			return i + 1, escaped
		}
		escaped = true
		i += 2
	}
}
