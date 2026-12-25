package jsonscan

import (
	"bytes"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

var powersOf10 = [...]float64{1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e16}

// Number returns the value of a JSON number, with the same result as [strconv.ParseFloat]
func Number(raw []byte) float64 {
	if value, ok := shortNumber(raw); ok {
		return value
	}
	// the string is not kept, and too large numbers are infinite
	value, _ := strconv.ParseFloat(unsafe.String(unsafe.SliceData(raw), len(raw)), 64)
	return value
}

// shortNumber handles numbers of up to 15 digits without an exponent. The digits and the power of 10 are both exact as
// a float64, so the division is the only rounding.
func shortNumber(raw []byte) (float64, bool) {
	digits := raw
	negative := len(raw) > 0 && raw[0] == '-'
	if negative {
		digits = raw[1:]
	}
	if len(digits) == 0 || len(digits) > 16 {
		return 0, false
	}

	mantissa, count, point := uint64(0), 0, -1
	for i, c := range digits {
		switch {
		case c-'0' <= 9:
			mantissa = mantissa*10 + uint64(c-'0')
			count++
		case c == '.' && point < 0:
			point = i
		default:
			return 0, false
		}
	}
	if count == 0 || count > 15 {
		return 0, false
	}

	value := float64(mantissa)
	if point >= 0 {
		value /= powersOf10[len(digits)-1-point]
	}
	if negative {
		value = -value
	}
	return value, true
}

// AppendUnescaped appends the content of a string to dst, with its escapes replaced.
// Half of a surrogate pair becomes U+FFFD.
func AppendUnescaped(dst []byte, content []byte) []byte {
	for {
		i := bytes.IndexByte(content, '\\')
		if i < 0 || i+1 >= len(content) {
			return append(dst, content...)
		}
		dst = append(dst, content[:i]...)
		c := content[i+1]
		content = content[i+2:]

		switch c {
		case 'b':
			c = '\b'
		case 'f':
			c = '\f'
		case 'n':
			c = '\n'
		case 'r':
			c = '\r'
		case 't':
			c = '\t'
		case 'u':
			r := hexRune(content)
			content = content[min(4, len(content)):]
			if utf16.IsSurrogate(r) && len(content) >= 6 && content[0] == '\\' && content[1] == 'u' {
				if pair := utf16.DecodeRune(r, hexRune(content[2:])); pair != utf8.RuneError {
					r = pair
					content = content[6:]
				}
			}
			dst = utf8.AppendRune(dst, r)
			continue
		}
		dst = append(dst, c)
	}
}

func hexRune(digits []byte) rune {
	if len(digits) < 4 {
		return utf8.RuneError
	}
	r := rune(0)
	for _, c := range digits[:4] {
		if c <= '9' {
			c -= '0'
		} else {
			c = c | 0x20 - 'a' + 10
		}
		r = r<<4 | rune(c&0xF)
	}
	return r
}
