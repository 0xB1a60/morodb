//go:build unix

package block_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"go/build"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/klauspost/compress/s2"
	"github.com/klauspost/compress/zstd"
	"github.com/minio/minlz"
	"github.com/stretchr/testify/require"
)

// pieces compresses a value with MinLZ in parts of the same size, up to the given one. MinLZ supports at most 8 MB at once.
// The format is the size of the value and of a part (4 bytes each), the size of every compressed part (4 bytes each),
// and the parts
type pieces struct {
	size     int
	parallel bool
}

func (p pieces) each(count int, fn func(i int) error) error {
	if !p.parallel {
		for i := range count {
			if err := fn(i); err != nil {
				return err
			}
		}
		return nil
	}

	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count - 1 {
		wg.Go(func() { errs[i] = fn(i) })
	}
	errs[count-1] = fn(count - 1)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (p pieces) compress(value []byte) ([]byte, error) {
	count := (len(value) + p.size - 1) / p.size
	partSize := (len(value) + count - 1) / count
	header := 8 + 4*count
	space := minlz.MaxEncodedLen(partSize)

	out := make([]byte, header+count*space)
	binary.LittleEndian.PutUint32(out, uint32(len(value)))
	binary.LittleEndian.PutUint32(out[4:], uint32(partSize))
	err := p.each(count, func(i int) error {
		at := header + i*space
		part := value[i*partSize : min(len(value), (i+1)*partSize)]
		compressed, err := minlz.Encode(out[at:at:at+space], part, minlz.LevelFastest)
		if err != nil {
			return err
		}
		copy(out[at:], compressed) // the same memory already, unless it was too small
		binary.LittleEndian.PutUint32(out[8+4*i:], uint32(len(compressed)))
		return nil
	})
	if err != nil {
		return nil, err
	}

	end := header
	for i := range count {
		size := int(binary.LittleEndian.Uint32(out[8+4*i:]))
		end += copy(out[end:], out[header+i*space:header+i*space+size])
	}
	return out[:end], nil
}

func (p pieces) decompress(raw []byte) ([]byte, error) {
	size, partSize := int(binary.LittleEndian.Uint32(raw)), int(binary.LittleEndian.Uint32(raw[4:]))
	count := (size + partSize - 1) / partSize
	offsets := make([]int, count+1)
	offsets[0] = 8 + 4*count
	for i := range count {
		offsets[i+1] = offsets[i] + int(binary.LittleEndian.Uint32(raw[8+4*i:]))
	}

	value := make([]byte, size)
	err := p.each(count, func(i int) error {
		start, end := i*partSize, min(size, (i+1)*partSize)
		part, err := minlz.Decode(value[start:start:end], raw[offsets[i]:offsets[i+1]])
		if err != nil {
			return err
		}
		if len(part) != end-start || &part[0] != &value[start] {
			return fmt.Errorf("part %d is not in its place", i)
		}
		return nil
	})
	return value, err
}

// sourceCode returns a part of the source code of Go, as text that is not generated
func sourceCode(b *testing.B, size int) []byte {
	b.Helper()

	var source []byte
	err := filepath.WalkDir(filepath.Join(build.Default.GOROOT, "src"), func(filePath string, _ fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(filePath) != ".go" {
			return err
		}
		if len(source) >= size {
			return filepath.SkipAll
		}
		content, err := os.ReadFile(filepath.Clean(filePath))
		source = append(source, content...)
		return err
	})
	require.NoError(b, err)
	require.GreaterOrEqual(b, len(source), size)
	return source[:size]
}

// BenchmarkLargeValue compares the codecs for values above the 8 MB MinLZ supports, without a block
func BenchmarkLargeValue(b *testing.B) {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(false), zstd.WithSingleSegment(true))
	require.NoError(b, err)
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(0), zstd.WithDecoderLowmem(true))
	require.NoError(b, err)
	defer decoder.Close()

	type codec struct {
		name       string
		compress   func(value []byte) ([]byte, error)
		decompress func(raw []byte) ([]byte, error)
	}
	codecs := []codec{
		//nolint:staticcheck // the format morodb uses for these values
		{name: "s2", compress: func(v []byte) ([]byte, error) { return s2.Encode(nil, v), nil }, decompress: func(raw []byte) ([]byte, error) { return s2.Decode(nil, raw) }},
		{name: "zstd", compress: func(v []byte) ([]byte, error) { return encoder.EncodeAll(v, nil), nil }, decompress: func(raw []byte) ([]byte, error) { return decoder.DecodeAll(raw, nil) }},
	}
	for _, megabytes := range []int{8, 4, 1} {
		for _, parallel := range []bool{false, true} {
			p := pieces{size: megabytes << 20, parallel: parallel}
			name := fmt.Sprintf("minlz-%dMB", megabytes)
			if parallel {
				name += "-parallel"
			}
			codecs = append(codecs, codec{name: name, compress: p.compress, decompress: p.decompress})
		}
	}

	for _, data := range []struct {
		name  string
		value func(size int) []byte
	}{
		{name: "items", value: func(size int) []byte { return benchmarkValue(size, 1)[:size] }},
		{name: "documents", value: func(size int) []byte { return documentValue(size, 1) }},
		{name: "source", value: func(size int) []byte { return sourceCode(b, size) }},
	} {
		for _, megabytes := range []int{9, 16} {
			value := data.value(megabytes << 20)
			for _, c := range codecs {
				compressed, err := c.compress(value)
				require.NoError(b, err)
				compressed = bytes.Clone(compressed)
				got, err := c.decompress(compressed)
				require.NoError(b, err)
				require.True(b, bytes.Equal(value, got))

				run := func(name string, fn func() ([]byte, error)) {
					b.Run(fmt.Sprintf("%s/%dMB/%s/%s", data.name, megabytes, c.name, name), func(b *testing.B) {
						b.ReportAllocs()
						start := cpuTime(b)
						for b.Loop() {
							if _, err := fn(); err != nil {
								b.Fatal(err)
							}
						}
						b.ReportMetric(float64(cpuTime(b)-start)/float64(b.N)/1e6, "cpu-ms/op")
						b.ReportMetric(100*float64(len(compressed))/float64(len(value)), "%size")
					})
				}
				run("compress", func() ([]byte, error) { return c.compress(value) })
				run("decompress", func() ([]byte, error) { return c.decompress(compressed) })
				b.Run(fmt.Sprintf("%s/%dMB/%s/decompress-busy", data.name, megabytes, c.name), func(b *testing.B) {
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							if _, err := c.decompress(compressed); err != nil {
								b.Error(err)
								return
							}
						}
					})
				})
			}
		}
	}
}
