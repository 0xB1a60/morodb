package morodb

import (
	"context"
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

const benchmarkWatchCount = 1_000_000

// BenchmarkWatch_Keys measures a change of one key while there are many watches of specific keys,
// watch-bytes is the memory (heap and stacks) of a single watch
func BenchmarkWatch_Keys(b *testing.B) {
	for name, tc := range map[string]struct {
		// distinctKeys is how many keys the watches are spread over
		distinctKeys int
		expiring     bool
	}{
		"same-key":               {distinctKeys: 1},
		"distinct-keys":          {distinctKeys: benchmarkWatchCount},
		"distinct-keys-expiring": {distinctKeys: benchmarkWatchCount, expiring: true},
	} {
		b.Run(name, func(b *testing.B) {
			db := NewDatabases(b, 1, WithDisableVerbose())[0]

			var expiresAt *expiremarker.ExpireMarker
			if tc.expiring {
				expiresAt = &expiremarker.ExpireMarker{TTL: new(uint64(24 * 60 * 60))}
			}

			const perWrite = 10_000
			for low := 0; low < tc.distinctKeys; low += perWrite {
				sets := make([]types.KVSet, 0, perWrite)
				for i := low; i < min(low+perWrite, tc.distinctKeys); i++ {
					sets = append(sets, types.KVSet{
						Keyspace: "default", Key: strconv.Itoa(i), Value: []byte(`{"k":"v"}`), ExpiresAt: expiresAt,
					})
				}
				_, err := db.SetKVs(b.Context(), sets)
				require.NoError(b, err)
			}

			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()

			before := usedMemory()

			// the changed key is watched by the first watch, whose changes are waited for
			var first <-chan types.WatchResult
			g, gCtx := errgroup.WithContext(ctx)
			g.SetLimit(4 * runtime.NumCPU())
			for i := range benchmarkWatchCount {
				g.Go(func() error {
					// not gCtx, it is canceled once all the watches are created
					if err := gCtx.Err(); err != nil {
						return err
					}
					watch, err := db.WatchKVs(ctx, types.WatchSpecificKeys([]types.KVGet{
						{Keyspace: "default", Key: strconv.Itoa(i % tc.distinctKeys)},
					}))
					if err != nil {
						return err
					}

					if i == 0 {
						first = watch
						return nil
					}
					if tc.distinctKeys == 1 {
						go func() {
							for range watch {
							}
						}()
					}
					return nil
				})
			}
			require.NoError(b, g.Wait())

			perWatch := float64(usedMemory()-before) / benchmarkWatchCount

			b.ResetTimer()
			for b.Loop() {
				_, err := db.SetKVs(b.Context(), []types.KVSet{
					{Keyspace: "default", Key: "0", Value: []byte(`{"k":"v"}`), ExpiresAt: expiresAt},
				})
				require.NoError(b, err)

				change, open := <-first
				require.True(b, open)
				require.NoError(b, change.Err)
			}
			b.ReportMetric(perWatch, "watch-bytes")
		})
	}
}

func usedMemory() uint64 {
	runtime.GC()

	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc + stats.StackInuse
}
