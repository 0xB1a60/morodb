package distributor

// How SQLite stores the rows of a WITHOUT ROWID table with pages of 4096 bytes, see https://www.sqlite.org/fileformat2.html
const (
	pageSize = 4096

	// a page has a header, a parent page one with the pointer to its last child
	leafPageSpace   = pageSize - 8
	parentPageSpace = pageSize - 12

	// a payload over maxLocalPayload keeps at least minLocalPayload in the page, the rest is in overflow pages
	maxLocalPayload = (pageSize-12)*64/255 - 23
	minLocalPayload = (pageSize-12)*32/255 - 23

	// an overflow page starts with the pointer to the next one
	overflowPageSpace = pageSize - 4

	// the position of a row in its page
	cellPointerSize = 2
	// the pointer to an overflow page or to a child page
	pagePointerSize = 4

	// a page holds at least 4 rows, so this is never reached
	maxTreeDepth = 32
)

// rowSize holds the sizes of the stored columns in bytes
type rowSize struct {
	key       int
	value     int
	version   int
	expiresAt int
}

// cell returns the bytes the row takes in its page and the count of its overflow pages
func (r rowSize) cell() (int, int) {
	// the header has its own size and the type of every column, which includes the length of a text or a blob
	header := 1 + varintSize(13+2*r.key) + varintSize(12+2*r.value) + 1 + 1
	if r.expiresAt > 0 {
		header += varintSize(13+2*r.expiresAt) - 1
	}

	payload := header + r.key + r.value + r.version + r.expiresAt
	if payload <= maxLocalPayload {
		return varintSize(payload) + payload + cellPointerSize, 0
	}

	local := minLocalPayload + (payload-minLocalPayload)%overflowPageSpace
	if local > maxLocalPayload {
		local = minLocalPayload
	}
	overflowPages := (payload - local + overflowPageSpace - 1) / overflowPageSpace
	return varintSize(payload) + local + pagePointerSize + cellPointerSize, overflowPages
}

// varintSize returns the size of a SQLite varint, which holds 7 bits per byte
func varintSize(value int) int {
	size := 1
	for value >= 1<<7 {
		value >>= 7
		size++
	}
	return size
}

// integerSize returns the size of a stored integer, 0 and 1 are only a type
func integerSize(value int64) int {
	switch {
	case value == 0 || value == 1:
		return 0
	case value < 1<<7:
		return 1
	case value < 1<<15:
		return 2
	case value < 1<<23:
		return 3
	case value < 1<<31:
		return 4
	case value < 1<<47:
		return 6
	default:
		return 8
	}
}

// fileSize calculates the size of a block after a VACUUM, which fills the pages one after the other in key order.
// With rows of very different sizes it can be a few pages off, as SQLite sometimes moves the row before to the parent page.
// The zero value is a block without rows, a copy is independent of the original
type fileSize struct {
	// used space of the last page of every level of the tree, the leaf pages are the first level
	used  [maxTreeDepth]int
	depth int

	// full pages and overflow pages
	pages int64

	rows uint64
}

func (f *fileSize) add(row rowSize) {
	cell, overflowPages := row.cell()

	f.rows++
	f.pages += int64(overflowPages)

	space := leafPageSpace
	for level := 0; ; level++ {
		f.depth = max(f.depth, level+1)

		if f.used[level]+cell <= space {
			f.used[level] += cell
			return
		}

		// the page is full: the next one starts empty, and the row goes to the parent page with a pointer to the full one
		f.pages++
		f.used[level] = 0
		if level == 0 {
			cell += pagePointerSize
		}
		space = parentPageSpace
	}
}

func (f *fileSize) bytes() int64 {
	// the last page of every level, and the page with the schema
	return (f.pages + int64(f.depth) + 1) * pageSize
}
