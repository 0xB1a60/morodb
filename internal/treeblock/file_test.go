package treeblock

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
)

func randomContent(random *rand.Rand, size int) []byte {
	content := make([]byte, size)
	for i := range content {
		content[i] = byte(random.Uint32())
	}
	return content
}

func TestFileWriter(t *testing.T) {
	t.Parallel()

	random := rand.New(rand.NewPCG(1, 4))
	filePath := filepath.Join(t.TempDir(), "file")
	w, err := createFile(filePath)
	require.NoError(t, err)
	require.Zero(t, w.size())

	var want []byte
	// smaller, as large as, and larger than the buffer
	for _, size := range []int{1, 0, 100, 64 << 10, 64<<10 + 1, 200_000, 3} {
		part := randomContent(random, size)
		offset, appendErr := w.append(part)
		require.NoError(t, appendErr)
		require.Equal(t, uint64(len(want)), offset)
		want = append(want, part...)
		require.Equal(t, uint64(len(want)), w.size())
		hash := xxhash.New()
		_, err = hash.Write(want)
		require.NoError(t, err)
		require.Equal(t, hex.EncodeToString(hash.Sum(nil)), w.checksum())
	}
	require.NoError(t, w.close())

	got, err := os.ReadFile(filePath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, got))

	// nothing left to abort
	w.abort()
}

func TestFileWriter_Errors(t *testing.T) {
	t.Parallel()

	_, err := createFile(filepath.Join(t.TempDir(), "missing", "file"))
	require.ErrorIs(t, err, os.ErrNotExist)

	w, err := createFile(filepath.Join(t.TempDir(), "file"))
	require.NoError(t, err)
	w.abort()
	w.abort()
	// larger than the buffer, so it is written right away
	_, err = w.append(make([]byte, 100_000))
	require.ErrorIs(t, err, os.ErrClosed)
	require.ErrorIs(t, w.close(), os.ErrClosed)
}

func TestFileWriter_ReplacesFile(t *testing.T) {
	t.Parallel()

	filePath := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(filePath, make([]byte, 1_000), 0o600))
	w, err := createFile(filePath)
	require.NoError(t, err)
	_, err = w.append([]byte("new"))
	require.NoError(t, err)
	require.NoError(t, w.close())
	got, err := os.ReadFile(filePath)
	require.NoError(t, err)
	require.Equal(t, "new", string(got))
}

// countingReader counts the reads, and fails them once there are more than allowed
type countingReader struct {
	io.ReaderAt
	reads int
	bytes int
	// failAt is the number of the read that fails, 0 never does
	failAt int
}

func (r *countingReader) ReadAt(p []byte, offset int64) (int, error) {
	r.reads++
	r.bytes += len(p)
	if r.reads == r.failAt {
		return 0, fmt.Errorf("disk failed")
	}
	return r.ReaderAt.ReadAt(p, offset)
}

func TestWindow_Random(t *testing.T) {
	t.Parallel()

	for seed := range uint64(60) {
		random := rand.New(rand.NewPCG(seed, 5))
		content := randomContent(random, 1+random.IntN(400_000))
		filePath := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(filePath, content, 0o600))
		file, err := os.Open(filePath)
		require.NoError(t, err)
		w := newWindow(file, uint64(len(content)))

		offset := 0
		for range 300 {
			switch random.IntN(4) {
			case 0:
				// anywhere, also back
				offset = random.IntN(len(content) + 1)
			case 1:
				offset = len(content)
			}
			maxSize := []int{1, 200, 5_000, maxWindowSize/2 + 2, 3 * maxWindowSize}[random.IntN(5)]
			size := min(random.IntN(maxSize+1), len(content)-offset)

			got, err := w.read(uint64(offset), uint64(size))
			require.NoError(t, err)
			require.True(t, bytes.Equal(content[offset:offset+size], got), "seed %d, offset %d, size %d", seed, offset, size)
			require.LessOrEqual(t, cap(w.data), maxWindowSize)
			offset += size
		}
		require.NoError(t, file.Close())
	}
}

func TestWindow_ReadsInFewSteps(t *testing.T) {
	t.Parallel()

	content := make([]byte, 1<<20)
	file := &countingReader{ReaderAt: bytes.NewReader(content)}
	w := newWindow(file, uint64(len(content)))

	// a scan of one key reads little
	_, err := w.read(0, 100)
	require.NoError(t, err)
	require.Equal(t, minWindowSize, file.bytes)

	for offset := 0; offset+100 <= len(content); offset += 100 {
		_, err = w.read(uint64(offset), 100)
		require.NoError(t, err)
	}
	// 4, 8, 16, 32 and then 64 KiB at once
	require.Less(t, file.reads, 25)
	require.Less(t, file.bytes, len(content)+len(content)/20)
}

func TestWindow_Bounds(t *testing.T) {
	t.Parallel()

	content := []byte("0123456789")
	// the last two bytes are not to be read
	w := newWindow(bytes.NewReader(content), 8)
	got, err := w.read(6, 2)
	require.NoError(t, err)
	require.Equal(t, "67", string(got))
	got, err = w.read(8, 0)
	require.NoError(t, err)
	require.Empty(t, got)

	for _, part := range [][2]uint64{{7, 2}, {8, 1}, {9, 0}, {0, 9}, {math.MaxUint64, 2}, {2, math.MaxUint64}, {math.MaxUint64, math.MaxUint64}} {
		_, err = w.read(part[0], part[1])
		require.ErrorContains(t, err, "out of the file")
	}
}

// TestWindow_FailedRead checks that nothing of a failed read is returned by the next one
func TestWindow_FailedRead(t *testing.T) {
	t.Parallel()

	content := randomContent(rand.New(rand.NewPCG(1, 6)), 300_000)
	for _, size := range []uint64{10, maxWindowSize} {
		file := &countingReader{ReaderAt: bytes.NewReader(content), failAt: 2}
		w := newWindow(file, uint64(len(content)))
		_, err := w.read(0, 10)
		require.NoError(t, err)

		_, err = w.read(100_000, size)
		require.ErrorContains(t, err, "disk failed")

		for _, offset := range []uint64{100_000, 0, 5} {
			got, err := w.read(offset, size)
			require.NoError(t, err)
			require.True(t, bytes.Equal(content[offset:offset+size], got))
		}
	}
}

func TestCheckBounds(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		offset, size, file uint64
		ok                 bool
	}{
		{0, 0, 0, true},
		{0, 1, 0, false},
		{1, 0, 0, false},
		{0, 10, 10, true},
		{10, 0, 10, true},
		{9, 1, 10, true},
		{9, 2, 10, false},
		{11, 0, 10, false},
		// the sum is larger than an integer holds
		{math.MaxUint64, 1, 10, false},
		{1, math.MaxUint64, 10, false},
		{math.MaxUint64, math.MaxUint64, math.MaxUint64, false},
		{0, math.MaxUint64, math.MaxUint64, true},
	} {
		err := checkBounds(tt.offset, tt.size, tt.file)
		require.Equal(t, tt.ok, err == nil, "%+v", tt)
	}
}
