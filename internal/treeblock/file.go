package treeblock

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/cespare/xxhash/v2"
)

// fileWriter appends to the file of a block and hashes it while writing. It is not synced to the disk,
// as the SQLite blocks are not: a block lost in a crash is downloaded again
type fileWriter struct {
	file   *os.File
	buffer *bufio.Writer
	hash   *xxhash.Digest
	offset uint64
	closed bool
}

func createFile(filePath string) (*fileWriter, error) {
	file, err := os.Create(filePath)
	if err != nil {
		return nil, fmt.Errorf("creating %s: %w", filePath, err)
	}
	return &fileWriter{
		file:   file,
		buffer: bufio.NewWriterSize(file, 64<<10),
		hash:   xxhash.New(),
	}, nil
}

// append returns the offset at which p is written
func (w *fileWriter) append(p []byte) (uint64, error) {
	if _, err := w.hash.Write(p); err != nil {
		return 0, err
	}
	if _, err := w.buffer.Write(p); err != nil {
		return 0, err
	}
	offset := w.offset
	w.offset += uint64(len(p))
	return offset, nil
}

// size is the size of the file so far
func (w *fileWriter) size() uint64 {
	return w.offset
}

// checksum is the checksum of the file so far, the same as of the published blocks
func (w *fileWriter) checksum() string {
	return hex.EncodeToString(w.hash.Sum(nil))
}

func (w *fileWriter) close() error {
	w.closed = true
	return errors.Join(w.buffer.Flush(), w.file.Close())
}

func (w *fileWriter) abort() {
	if w.closed {
		return
	}
	w.closed = true

	if err := w.file.Close(); err != nil {
		slog.Error("err closing aborted block",
			"path", w.file.Name(),
			"err", err)
	}
}

const (
	minWindowSize = 4 << 10
	maxWindowSize = 64 << 10
)

// window reads parts of a file which are mostly next to each other, the small ones many at once.
// It starts small and grows with every read, so a scan of a few keys does not read much more than them
type window struct {
	file io.ReaderAt
	// size is the size of the file which can be read
	size uint64

	// data is what the file holds from offset on
	data   []byte
	offset uint64

	next  uint64
	large []byte
}

func newWindow(file io.ReaderAt, size uint64) window {
	return window{
		file: file,
		size: size,
		next: minWindowSize,
	}
}

// read returns a part of the file, which is valid only until the next read
func (w *window) read(offset uint64, size uint64) ([]byte, error) {
	if err := checkBounds(offset, size, w.size); err != nil {
		return nil, err
	}

	if size > maxWindowSize/2 {
		if uint64(cap(w.large)) < size {
			w.large = make([]byte, size)
		}
		w.large = w.large[:size]
		if _, err := w.file.ReadAt(w.large, int64(offset)); err != nil {
			return nil, fmt.Errorf("reading %d bytes at %d: %w", size, offset, err)
		}
		return w.large, nil
	}

	if offset < w.offset || offset+size > w.offset+uint64(len(w.data)) {
		if err := w.fill(offset, size); err != nil {
			return nil, err
		}
	}
	start := offset - w.offset
	return w.data[start : start+size], nil
}

func (w *window) fill(offset uint64, size uint64) error {
	for w.next < size {
		w.next *= 2
	}
	if uint64(cap(w.data)) < w.next {
		w.data = make([]byte, w.next)
	}
	w.data = w.data[:min(w.next, w.size-offset)]
	w.next = min(w.next*2, maxWindowSize)

	if _, err := w.file.ReadAt(w.data, int64(offset)); err != nil {
		w.data = w.data[:0]
		return fmt.Errorf("reading %d bytes at %d: %w", size, offset, err)
	}
	w.offset = offset
	return nil
}

func fileSize(filePath string) (uint64, error) {
	stat, err := os.Stat(filePath)
	if err != nil {
		return 0, err
	}
	return uint64(stat.Size()), nil
}

// checkBounds fails when a part is not inside of a file with fileSize bytes
func checkBounds(offset uint64, size uint64, fileSize uint64) error {
	if offset > fileSize || size > fileSize-offset {
		return fmt.Errorf("out of the file, offset: %d, size: %d, file: %d", offset, size, fileSize)
	}
	return nil
}
