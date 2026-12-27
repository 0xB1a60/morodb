package morodb

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/block"
	"github.com/0xB1a60/morodb/internal/maintenance"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// discardBlocksObjectStorage does not keep the uploaded blocks, so they do not count as memory used by the compaction
type discardBlocksObjectStorage struct {
	*memoryObjectStorage
}

func (d *discardBlocksObjectStorage) PutObject(ctx context.Context, objectName string, reader io.ReadSeeker, size uint64, opts objectstorage.PutObjectOptions) error {
	if strings.HasSuffix(objectName, block.FileExtension) {
		_, err := io.Copy(io.Discard, reader)
		return err
	}
	return d.memoryObjectStorage.PutObject(ctx, objectName, reader, size, opts)
}

// BenchmarkCompact_Resources measures what a compaction uses besides the time, on Linux only as it reads /proc:
//   - cpu-ms: user and system time of the process
//   - peak-rss-MB: the most memory of the process, SQLite included, which allocs/op does not count
//   - read-MB, written-MB: the bytes of all reads and writes, also the ones served from the page cache
//   - peak-disk-MB: the most the data directory grew by, sampled
//   - max-block-MB, blocks: the result
func BenchmarkCompact_Resources(b *testing.B) {
	if _, err := os.Stat("/proc/self/clear_refs"); err != nil {
		b.Skip("needs /proc")
	}

	const (
		dataSize  = 100 << 20
		batchSize = 16 << 20
	)
	compactionConfig := maintenance.CompactionConfig{MinSize: 100, BlockSize: 32 << 20}

	for _, tCase := range []struct {
		name     string
		dataSize int
		size     func(rnd *rand.Rand) int
	}{
		{name: "100B", dataSize: dataSize / 2, size: func(*rand.Rand) int { return 100 }},
		{name: "1400B", dataSize: dataSize, size: func(*rand.Rand) int { return 1_400 }},
		{name: "50B-2KB", dataSize: dataSize, size: func(rnd *rand.Rand) int { return 50 + rnd.IntN(1_950) }},
		{name: "100KB", dataSize: dataSize, size: func(*rand.Rand) int { return 100_000 }},
	} {
		// writes values until size bytes are written, starting at the first key
		write := func(b *testing.B, db *DatabaseTestImpl, seed uint64, size int) {
			b.Helper()

			source := rand.NewChaCha8([32]byte{byte(seed)})
			rnd := rand.New(source)
			for i := 0; size > 0; {
				var sets []types.KVSet
				for batch := 0; batch < batchSize && size > 0; i++ {
					// random, so the values are stored in about the size they are written with
					raw := make([]byte, tCase.size(rnd)*3/4)
					_, _ = source.Read(raw)
					value := []byte(`{"v":"` + base64.StdEncoding.EncodeToString(raw) + `"}`)

					sets = append(sets, types.KVSet{Keyspace: "default", Key: fmt.Sprintf("key%09d", i), Value: value})
					batch += len(value)
					size -= len(value)
				}
				requireSet(b, db, sets)
			}
		}

		// first builds all blocks from the log, update changes 5% of the data in the blocks of the first keys
		for _, scenario := range []string{"first", "update"} {
			b.Run(tCase.name+"/"+scenario, func(b *testing.B) {
				b.ReportAllocs()

				var total resourceUsage
				var maxBlock, blocks float64
				for b.Loop() {
					b.StopTimer()
					dir := b.TempDir()
					opened, err := Open(b.Context(), ObjectStorageConfig{}, WithDataDirectory(dir),
						WithPeriodicSyncer(PeriodicSyncerConfig{Enabled: false, Interval: time.Hour}),
						withCustomObjectStorageClient(&discardBlocksObjectStorage{NewMemoryObjectStorage(false)}))
					require.NoError(b, err)
					db := &DatabaseTestImpl{DatabaseImpl: opened.(*DatabaseImpl), Dir: dir}

					write(b, db, 1, tCase.dataSize)
					if scenario == "update" {
						requireCompact(b, db, compactionConfig)
						write(b, db, 2, tCase.dataSize/20)
					}
					requireSync(b, db)

					finish := measureResources(b, dir)
					b.StartTimer()

					res := requireCompact(b, db, compactionConfig)

					b.StopTimer()
					total.add(finish())
					blocks += float64(res.BlockCount)
					maxBlock += float64(largestFile(b, dir, block.FileExtension)) / (1 << 20)
					require.NoError(b, db.Close(context.Background()))
					require.NoError(b, os.RemoveAll(dir))
					b.StartTimer()
				}

				n := float64(b.N)
				b.ReportMetric(total.cpuMS/n, "cpu-ms/op")
				b.ReportMetric(total.peakRSS/n, "peak-rss-MB")
				b.ReportMetric(total.read/n, "read-MB/op")
				b.ReportMetric(total.written/n, "written-MB/op")
				b.ReportMetric(total.peakDisk/n, "peak-disk-MB")
				b.ReportMetric(maxBlock/n, "max-block-MB")
				b.ReportMetric(blocks/n, "blocks")
			})
		}
	}
}

// resourceUsage is in MB, except for the cpu time
type resourceUsage struct {
	cpuMS, peakRSS, read, written, peakDisk float64
}

func (u *resourceUsage) add(o resourceUsage) {
	u.cpuMS += o.cpuMS
	u.peakRSS += o.peakRSS
	u.read += o.read
	u.written += o.written
	u.peakDisk += o.peakDisk
}

// measureResources returns a function which returns what the process used since
func measureResources(b *testing.B, dir string) func() resourceUsage {
	b.Helper()

	// the memory used to write the data is not part of it, then the peak is reset
	debug.FreeOSMemory()
	require.NoError(b, os.WriteFile("/proc/self/clear_refs", []byte("5"), 0))

	startCPU, startIO, startDisk := processCPU(b), procFields(b, "/proc/self/io"), directorySize(dir)

	stop := make(chan struct{})
	peakDisk := make(chan int64)
	go func() {
		peak := startDisk
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				peak = max(peak, directorySize(dir))
			case <-stop:
				peakDisk <- peak
				return
			}
		}
	}()

	return func() resourceUsage {
		b.Helper()

		close(stop)
		peak := <-peakDisk
		endIO := procFields(b, "/proc/self/io")
		return resourceUsage{
			cpuMS:    processCPU(b) - startCPU,
			peakRSS:  procFields(b, "/proc/self/status")["VmHWM"] / 1024,
			read:     (endIO["rchar"] - startIO["rchar"]) / (1 << 20),
			written:  (endIO["wchar"] - startIO["wchar"]) / (1 << 20),
			peakDisk: float64(peak-startDisk) / (1 << 20),
		}
	}
}

// processCPU returns the user and system time in milliseconds
func processCPU(b *testing.B) float64 {
	b.Helper()

	raw, err := os.ReadFile("/proc/self/stat")
	require.NoError(b, err)

	// the name of the process can have spaces, the fields after it start with the third
	fields := bytes.Fields(raw[bytes.LastIndexByte(raw, ')')+1:])
	var ticks float64
	for _, field := range fields[11:13] {
		value, err := strconv.ParseFloat(string(field), 64)
		require.NoError(b, err)
		ticks += value
	}
	return ticks * 10 // 100 ticks per second
}

// procFields returns the numbers of a "name: number unit" file
func procFields(b *testing.B, name string) map[string]float64 {
	b.Helper()

	raw, err := os.ReadFile(name)
	require.NoError(b, err)

	fields := make(map[string]float64)
	for line := range strings.Lines(string(raw)) {
		key, rest, _ := strings.Cut(line, ":")
		values := strings.Fields(rest)
		if len(values) == 0 {
			continue
		}
		if value, err := strconv.ParseFloat(values[0], 64); err == nil {
			fields[key] = value
		}
	}
	return fields
}

// directorySize ignores the errors, as files are removed while it runs
func directorySize(dir string) int64 {
	var size int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr // removed in the meantime
		}
		if info, err := d.Info(); err == nil {
			size += info.Size()
		}
		return nil
	})
	return size
}

func largestFile(b *testing.B, dir string, extension string) int64 {
	b.Helper()

	var largest int64
	require.NoError(b, filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(d.Name()) != extension {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		largest = max(largest, info.Size())
		return nil
	}))
	return largest
}
