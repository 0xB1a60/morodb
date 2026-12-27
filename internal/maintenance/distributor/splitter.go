package distributor

// maxMergeTolerance is how much larger than the block size a block can get by merging the last block into it
const maxMergeTolerance = 10 << 20

// splitter splits the rows of a keyspace, added in key order, into blocks with a file size as close as possible to the block size
type splitter struct {
	blockSize int64

	// the largest size of a block the last block is merged into
	mergedSize int64

	current fileSize

	// the block before the current one, as if the rows of the current one were in it too.
	// nil if there is none, or when it is already larger than mergedSize
	previous *fileSize

	// the first key of every block except the first one
	starts []string
}

func newSplitter(blockSize int64) *splitter {
	return &splitter{
		blockSize: blockSize,
		// a tenth for small blocks, as they would all be merged otherwise
		mergedSize: blockSize + min(maxMergeTolerance, blockSize/10),
	}
}

func (s *splitter) add(key []byte, row rowSize) {
	next := s.current
	next.add(row)

	if s.endsBefore(next) {
		s.starts = append(s.starts, string(key))
		s.previous = new(s.current)

		s.current = fileSize{}
		s.current.add(row)
	} else {
		s.current = next
	}

	if s.previous != nil {
		s.previous.add(row)
		if s.previous.bytes() > s.mergedSize {
			s.previous = nil
		}
	}
}

// endsBefore returns whether the current block without the next row is closer to the block size than with it
func (s *splitter) endsBefore(next fileSize) bool {
	if s.current.rows == 0 || next.bytes() <= s.blockSize {
		return false
	}
	return s.blockSize-s.current.bytes() <= next.bytes()-s.blockSize
}

// finish merges the last block into the one before it if it is small enough, and returns the first key of every block
// except the first one
func (s *splitter) finish() []string {
	if s.previous != nil {
		s.starts = s.starts[:len(s.starts)-1]
		s.previous = nil
	}
	return s.starts
}
