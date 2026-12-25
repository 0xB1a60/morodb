//go:build unix

package block_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/maintenance/mergelog"
	"github.com/0xB1a60/morodb/internal/treeblock"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// documentValue returns a JSON document with many different fields, the same ones in every value. Smaller values have
// only the first ones, larger ones repeat them
func documentValue(size int, seed uint64) []byte {
	random := rand.New(rand.NewPCG(seed, 1))
	pick := func(options ...string) string { return options[random.IntN(len(options))] }
	name := pick("Maria", "Ivan", "Chen", "Fatima", "John", "Aisha", "Lars", "Sofia")
	surname := pick("Petrova", "Smith", "Wei", "Khan", "Garcia", "Novak", "Jensen", "Okafor")

	var sb strings.Builder
	for sb.Len() < size {
		fmt.Fprintf(&sb, `{"customerId":%d,"status":"%s","firstName":"%s","lastName":"%s","emailAddress":"%s.%s%d@example.com",`,
			random.IntN(10_000_000), pick("active", "suspended", "pending"), name, surname, name, surname, random.IntN(1_000))
		fmt.Fprintf(&sb, `"createdAt":"2025-%02d-%02dT%02d:%02d:%02dZ","subscription":{"plan":"%s","seats":%d,"renewsAutomatically":%t},`,
			1+random.IntN(12), 1+random.IntN(28), random.IntN(24), random.IntN(60), random.IntN(60),
			pick("free", "professional", "enterprise"), random.IntN(500), random.IntN(2) == 0)
		fmt.Fprintf(&sb, `"shippingAddress":{"street":"%d %s Street","city":"%s","postalCode":"%05d","country":"%s"},`,
			random.IntN(300), pick("Oak", "Main", "Station", "Church"), pick("Sofia", "Berlin", "Lisbon", "Toronto", "Osaka"),
			random.IntN(100_000), pick("BG", "DE", "PT", "CA", "JP"))
		fmt.Fprintf(&sb, `"preferences":{"language":"%s","currency":"%s","emailNotifications":%t,"smsNotifications":%t},"lastOrder":{"total":%d.%02d,"trackingNumber":"%012X"}}`,
			pick("en", "de", "bg"), pick("EUR", "USD", "JPY"), random.IntN(2) == 0, random.IntN(2) == 0,
			random.IntN(1_000), random.IntN(100), random.Uint64()>>16)
	}
	return []byte(sb.String()[:size])
}

// BenchmarkCompression compares the ways to compress the values of a tree block on the same data:
//   - minlz is what the database uses, s2 for values above 8 MB
//   - zstd-key compresses every value on its own
//   - zstd-block does too, but with a dictionary of what the values of the block have in common
//
// build compresses every value, rebuild is a compaction which finds them compressed the same way already
func BenchmarkCompression(b *testing.B) {
	for _, data := range []struct {
		name  string
		value func(size int, seed uint64) []byte
	}{
		// a few short fields and a random identifier which can not be compressed well
		{name: "items", value: func(size int, seed uint64) []byte { return benchmarkValue(size, seed)[:size] }},
		{name: "documents", value: documentValue},
	} {
		for _, size := range []struct {
			name string
			size int
		}{
			{name: "128B", size: 128},
			{name: "512B", size: 512},
			{name: "1KB", size: 1 << 10},
			{name: "10KB", size: 10 << 10},
			{name: "100KB", size: 100 << 10},
			{name: "1MB", size: 1 << 20},
			{name: "10MB", size: 10 << 20},
			{name: "16MB", size: 16 << 20},
		} {
			b.Run(data.name+"/"+size.name, func(b *testing.B) {
				benchmarkCompressions(b, size.size, data.value)
			})
		}
	}
}

func benchmarkCompressions(b *testing.B, size int, value func(size int, seed uint64) []byte) {
	var sets []types.KVSet
	var keys []string
	for i := range max(3, benchmarkDataSize/size) {
		keys = append(keys, benchmarkKey(i))
		sets = append(sets, types.KVSet{Keyspace: benchmarkKeyspace, Key: keys[i], Value: value(size, uint64(i))})
	}
	dataSize := int64(len(sets) * size)
	plain := newMergeLog(b, newVFS(b), sets, false, time.Now())
	noChanges := newMergeLog(b, newVFS(b), nil, false, time.Now())

	for _, codec := range []struct {
		name string
		mode treeblock.Compression
	}{
		{name: "none", mode: treeblock.CompressionNone},
		{name: "minlz", mode: treeblock.CompressionMinLZ},
		{name: "s2", mode: treeblock.CompressionS2},
		{name: "zstd-key", mode: treeblock.CompressionZstd},
		{name: "zstd-block", mode: treeblock.CompressionZstdDictionary},
	} {
		b.Run(codec.name, func(b *testing.B) {
			compact := func(ml *mergelog.MergeLog, blocks ...string) string {
				opts := compactOptions(b, ml, blocks)
				opts.Compression = codec.mode
				outputs, err := treeblock.Compact(b.Context(), opts)
				require.NoError(b, err)
				require.Len(b, outputs, 1)
				return outputs[0].Path
			}
			blockPath := compact(plain)

			b.Run("build", func(b *testing.B) {
				stat, err := os.Stat(blockPath)
				require.NoError(b, err)
				benchmarkCompact(b, dataSize, func() string { return compact(plain) })
				b.ReportMetric(100*float64(stat.Size())/float64(dataSize), "%size")
			})
			b.Run("rebuild", func(b *testing.B) {
				benchmarkCompact(b, dataSize, func() string { return compact(noChanges, blockPath) })
			})

			before := liveHeap()
			reader := openTree(b, blockPath)
			b.Run("get", func(b *testing.B) {
				b.ReportAllocs()
				start := cpuTime(b)
				for b.Loop() {
					i := rand.IntN(len(keys))
					got, err := reader.Get(b.Context(), keys[i:i+1])
					if err != nil || len(got) != 1 {
						b.Fatalf("got %d values, err: %v", len(got), err)
					}
				}
				b.ReportMetric(float64(cpuTime(b)-start)/float64(b.N), "cpu-ns/op")
			})
			b.Run("get-parallel", func(b *testing.B) {
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						i := rand.IntN(len(keys))
						got, err := reader.Get(b.Context(), keys[i:i+1])
						if err != nil || len(got) != 1 {
							b.Errorf("got %d values, err: %v", len(got), err)
							return
						}
					}
				})
				b.StopTimer()
				// what the open block holds after all these reads
				b.ReportMetric(float64(liveHeap()-before)/1024, "held-KB")
			})
			b.Run("scan", func(b *testing.B) {
				b.SetBytes(dataSize)
				for b.Loop() {
					require.Equal(b, len(keys), treeFormat{reader}.scan(b, true))
				}
			})
			require.NoError(b, reader.Close())
		})
	}
}

// benchmarkCompact reports the CPU time and the largest heap of a compaction too
func benchmarkCompact(b *testing.B, dataSize int64, compact func() string) {
	b.SetBytes(dataSize)
	b.ReportAllocs()

	before := liveHeap()
	stop := make(chan struct{})
	peak := int64(0)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				peak = max(peak, heapSize())
			}
		}
	})

	start := cpuTime(b)
	for b.Loop() {
		blockPath := compact()
		b.StopTimer()
		require.NoError(b, os.Remove(blockPath))
		b.StartTimer()
	}
	b.ReportMetric(float64(cpuTime(b)-start)/float64(b.N)/1e6, "cpu-ms/op")
	close(stop)
	wg.Wait()
	b.ReportMetric(float64(peak-before)/(1<<20), "peak-MB")
}

func heapSize() int64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	return int64(sample[0].Value.Uint64())
}

// liveHeap also empties the pools, which takes two collections
func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	return heapSize()
}

// cpuTime is the time of all threads, with the ones of the garbage collector and of the system calls
func cpuTime(b *testing.B) time.Duration {
	b.Helper()

	var usage syscall.Rusage
	require.NoError(b, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
