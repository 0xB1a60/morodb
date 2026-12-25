//go:build !amd64 && !arm64

package jsonscan

const hasBlocks = false

func skipBlocks(_ *byte, _ int, _ byte, _ byte, _ int, _ uint64, _ uint64) (int, int, uint64, uint64) {
	panic("not available")
}

func quoteBlocks(_ *byte, _ int, _ uint64) (int, uint64, uint64) {
	panic("not available")
}
