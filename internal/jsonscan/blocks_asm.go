//go:build amd64 || arm64

package jsonscan

// skipBlocks looks for the closing bracket that brings depth to 0, in n bytes at p. n is a multiple of 64 and not 0.
// inString is all ones if p is inside a string, escape is 1 if the first byte is escaped, otherwise they are 0.
// It returns the offset after the bracket, or -1 and the state after the last block.
//
//go:noescape
func skipBlocks(p *byte, n int, opening byte, closing byte, depth int, inString uint64, escape uint64) (int, int, uint64, uint64)

// quoteBlocks looks for the first quote that is not escaped, in n bytes at p. n is a multiple of 64 and not 0.
// It returns the offset after the quote or -1, the escape state after the last block, and not 0 if there was a
// backslash before the quote.
//
//go:noescape
func quoteBlocks(p *byte, n int, escape uint64) (int, uint64, uint64)
