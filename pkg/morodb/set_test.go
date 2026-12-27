package morodb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

func TestSet(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 10)

	var writeWG sync.WaitGroup

	keys := make([]types.KVGet, 0, 150)
	keysMu := sync.Mutex{}

	for _, db := range dbs {
		for range 15 {
			writeWG.Go(func() {
				key := uuid.NewString()
				keysMu.Lock()
				keys = append(keys, types.KVGet{
					Keyspace: "default",
					Key:      key,
				})
				keysMu.Unlock()
				set, err := db.SetKVs(t.Context(), []types.KVSet{
					{
						Keyspace: "default",
						Key:      key,
						Value: toJson(t, map[string]any{
							"k1": uuid.NewString(),
						}),
					},
				})
				require.NoError(t, err)
				require.NotNil(t, set)
			})
		}
	}

	writeWG.Wait()

	var readWG sync.WaitGroup
	for _, db := range dbs {
		readWG.Go(func() {
			get, err := db.GetKVs(t.Context(), keys)
			require.NoError(t, err)
			require.Len(t, get, len(keys))
		})
	}

	readWG.Wait()
}

func TestSet_Batch(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	versions := sync.Map{}

	writeCount := 200_000

	var wg sync.WaitGroup
	for range writeCount {
		wg.Go(func() {
			set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: "default",
					Key:      uuid.NewString(),
					Value: toJson(t, map[string]any{
						"k1": uuid.NewString(),
					}),
				},
			}, WithSetBatch())
			require.NoError(t, err)
			require.NotNil(t, set)
			versions.Store(set.Version, struct{}{})
		})
	}

	wg.Wait()

	count := 0
	versions.Range(func(k, v any) bool {
		count++
		return true
	})

	require.NotEqual(t, writeCount, count)
}

func TestCompareAndSet(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 5)

	key := types.KVGet{
		Keyspace: "default",
		Key:      uuid.NewString(),
	}

	// fails when the key has changed after it was read
	increment := func(db Database) error {
		kvs, err := db.GetKVs(t.Context(), []types.KVGet{key})
		require.NoError(t, err)
		require.True(t, len(kvs) == 1 || len(kvs) == 0)

		// version 0 when the key does not exist
		var currentValue, currentVersion uint64
		if len(kvs) != 0 {
			content := fromJson[map[string]uint64](t, kvs[0].Value)

			currentValue = content["my_value"]
			currentVersion = kvs[0].Version
		}

		currentValue++

		_, err = db.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: key.Keyspace,
				Key:      key.Key,
				Value: toJson(t, map[string]uint64{
					"my_value": currentValue,
				}),
				ExpectedVersion: &currentVersion,
			},
		})
		return err
	}

	var writeWG sync.WaitGroup
	for _, db := range dbs {
		for range 100 {
			writeWG.Go(func() {
				for {
					err := increment(db)
					if dbErr, ok := errors.AsType[*Error](err); ok && dbErr.IsPreconditionFailed() {
						// another increment was first, read its value and try again
						continue
					}
					require.NoError(t, err)
					return
				}
			})
		}
	}

	writeWG.Wait()

	var readWG sync.WaitGroup
	for _, db := range dbs {
		readWG.Go(func() {
			kvs, err := db.GetKVs(t.Context(), []types.KVGet{key})
			require.NoError(t, err)
			require.Len(t, kvs, 1)

			content := fromJson[map[string]int64](t, kvs[0].Value)
			require.EqualValues(t, 500, content["my_value"])
		})
	}

	readWG.Wait()
}

func TestSet_InvalidValueIsUserError(t *testing.T) {
	t.Parallel()

	db := NewDatabases(t, 1)[0]
	invalidValue := types.JSON("not json")

	_, err := db.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "key", Value: invalidValue},
	})
	require.ErrorContains(t, err, "invalid value")
	require.True(t, isUserErr(err), err)

	_, err = db.TransactKVs(t.Context(),
		[]types.KVCheck{{Keyspace: "default", Key: "key", ExpectedVersion: new(uint64(0))}},
		[]types.KVWrite{{Keyspace: "default", Key: "key", Value: invalidValue}})
	require.ErrorContains(t, err, "invalid value")
	require.True(t, isUserErr(err), err)
}

func TestConditionalSet(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:        "default",
			Key:             "k1",
			ExpectedVersion: new(uint64(0)),
			Value: toJson(t, map[string]any{
				"k1": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, set.Version)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:        "default",
			Key:             "k1",
			ExpectedVersion: new(uint64(2)),
			Value: toJson(t, map[string]any{
				"k2": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 3, set.Version)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:        "default",
			Key:             "k1",
			ExpectedVersion: new(uint64(3)),
			IsDeleted:       true,
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 4, set.Version)

	set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:        "default",
			Key:             "k1",
			ExpectedVersion: new(uint64(0)),
			Value: toJson(t, map[string]any{
				"k2": uuid.NewString(),
			}),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 5, set.Version)
}

func TestSet_ExpiresAt(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key1",
			Value: toJson(t, map[string]any{
				"key2": "value2",
				"key3ddddddddddddddddddddddddddddddddddddddddd": "value2xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			}),
			ExpiresAt: &expiremarker.ExpireMarker{
				TTL: new(uint64(100_000)),
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, version)

	checkValue := func() {
		get, getErr := firstDb.GetKVs(t.Context(), []types.KVGet{
			{
				Keyspace: "default",
				Key:      "key1",
			},
		})
		require.NoError(t, getErr)
		require.Len(t, get, 1)

		require.NotNil(t, get[0].ExpiresAt)
	}

	checkValue()

	bRes, err := firstDb.maintenanceClient.Compact(t.Context(), defaultCompactionConfig)
	require.NoError(t, err)
	require.NotEqualValues(t, 0, bRes.LogCount)
	require.NotEqualValues(t, 0, bRes.BlockCount)
	require.False(t, bRes.Skipped)

	checkValue()
}

func TestSet_Expired(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	version, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace: "default",
			Key:      "key1",
			Value: toJson(t, map[string]any{
				"key2": "value2",
			}),
			ExpiresAt: &expiremarker.ExpireMarker{
				TTL: new(ttlSeconds(5)),
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, version)

	get, err := firstDb.GetKVs(t.Context(), []types.KVGet{
		{
			Keyspace: "default",
			Key:      "key1",
		},
	})
	require.NoError(t, err)
	require.Len(t, get, 1)

	require.NotNil(t, get[0].ExpiresAt)

	sleepUntilExpired(5)

	get, err = firstDb.GetKVs(t.Context(), []types.KVGet{
		{
			Keyspace: "default",
			Key:      "key1",
		},
	})
	require.NoError(t, err)
	require.Empty(t, get)
}

func TestSet_Multiple(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	go func() {
		for {
			v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
				{
					Keyspace: "default",
					Key:      "key2",
					Value:    []byte(`{"key2":"value2"}`),
				},
			})
			if err != nil && (errors.Is(err, ErrClosed) || errors.Is(err, context.Canceled)) {
				return
			}
			if !assert.NoError(t, err) || !assert.NotNil(t, *v) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	rounds := 500
	if currentConfig.ChaosMode {
		// the delays make the other writer win most of the time, 500 rounds take hours
		rounds = 50
	}

	for range rounds {
		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key1",
				Value: toJson(t, map[string]any{
					"key1": "value1",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key1",
				Value: toJson(t, map[string]any{
					"key2": "value2",
				}),
				ExpectedVersion: &set.Version,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key1",
				Value: toJson(t, map[string]any{
					"key3": "value3",
				}),
				ExpectedVersion: &set.Version,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key1",
				Value: toJson(t, map[string]any{
					"key4": "value4",
				}),
				ExpectedVersion: &set.Version,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:        "default",
				Key:             "key1",
				IsDeleted:       true,
				ExpectedVersion: &set.Version,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       "key1",
				IsDeleted: true,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key1",
				Value: toJson(t, map[string]any{
					"key5": "value5",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      "key1",
				Value: toJson(t, map[string]any{
					"key6": "value6",
				}),
				ExpectedVersion: &set.Version,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:        "default",
				Key:             "key1",
				IsDeleted:       true,
				ExpectedVersion: &set.Version,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)

		set, err = firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       "key1",
				IsDeleted: true,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *set)
	}
}

func TestSet_Compacted_Deleted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	keys := make([]string, 0, 10)
	for range 10 {
		key := uuid.NewString()
		keys = append(keys, key)

		v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"key1": "value1",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *v)
	}

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	requireCompact(t, firstDb, defaultCompactionConfig)

	get, err = firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	kvs := firstDb.ListKVs(t.Context(), "default")

	count := 0
	for kv, err := range kvs {
		count++
		require.NoError(t, err)
		require.NotNil(t, kv)
	}
	require.Equal(t, 10, count)

	for _, key := range keys {
		v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace:  "default",
				Key:       key,
				IsDeleted: true,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *v)
	}

	for range 7 {
		key := uuid.NewString()
		keys = append(keys, key)

		v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"key1": "value1",
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *v)
	}

	kvs = firstDb.ListKVs(t.Context(), "default")

	count = 0
	for kv, err := range kvs {
		count++
		require.NoError(t, err)
		require.NotNil(t, kv)
	}
	require.Equal(t, 7, count)
}

func TestSet_ExpiredLogCompacted(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	firstDb := dbs[0]
	secondDb := dbs[1]
	thirdDb := dbs[1]

	keys := make([]string, 0, 10)
	for range 5 {
		key := uuid.NewString()
		keys = append(keys, key)

		v, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"key1":            "value1",
					"write_timestamp": writetimestamp.Build(),
				}),
			},
		})
		require.NoError(t, err)
		require.NotNil(t, *v)
	}

	get, err := firstDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	get, err = secondDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	get, err = thirdDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	for range 5 {
		key := uuid.NewString()
		keys = append(keys, key)

		v, setErr := secondDb.SetKVs(t.Context(), []types.KVSet{
			{
				Keyspace: "default",
				Key:      key,
				Value: toJson(t, map[string]any{
					"key1":            "value1",
					"write_timestamp": writetimestamp.Build(),
				}),
			},
		})
		require.NoError(t, setErr)
		require.NotNil(t, *v)
	}

	requireCompact(t, firstDb, defaultCompactionConfig)

	cleaned := requireGarbageCollect(t, firstDb)
	require.NotNil(t, cleaned)
	require.NotEqualValues(t, 0, cleaned.LogCount)

	get, err = secondDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))

	thirdDb.Reopen()

	get, err = thirdDb.GetKVs(t.Context(), lo.Map(keys, func(item string, index int) types.KVGet {
		return types.KVGet{
			Key:      item,
			Keyspace: "default",
		}
	}))
	require.NoError(t, err)
	require.Len(t, get, len(keys))
}

func TestSet_ExpectedVersion_SameKeyInDifferentKeyspaces(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	versions := make(map[string]uint64, 2)
	for _, keyspace := range []string{"first", "second"} {
		set, err := firstDb.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: keyspace, Key: "key1", Value: toJson(t, map[string]any{"a": 1})},
		})
		require.NoError(t, err)
		versions[keyspace] = set.Version
	}
	require.NotEqual(t, versions["first"], versions["second"])

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "first", Key: "key1", Value: toJson(t, map[string]any{"a": 2}), ExpectedVersion: new(versions["first"])},
		{Keyspace: "second", Key: "key1", Value: toJson(t, map[string]any{"a": 2}), ExpectedVersion: new(versions["second"])},
	})
	require.NoError(t, err)

	// key1 exists only in the other keyspaces
	_, err = firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "first", Key: "key1", Value: toJson(t, map[string]any{"a": 3}), ExpectedVersion: new(versions["first"])},
		{Keyspace: "third", Key: "key1", Value: toJson(t, map[string]any{"a": 3}), ExpectedVersion: new(uint64(0))},
	})
	require.ErrorContains(t, err, "differs from the current version")
}

func TestSet_ExpectedVersion_ManyKeys(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// one more than the limit for reading keys, sets without ExpectedVersion do not have a limit on the count
	values := make([]types.KVSet, 0, 10_241)
	for i := range 10_241 {
		values = append(values, types.KVSet{
			Keyspace: "default",
			Key:      strconv.Itoa(i),
			Value:    toJson(t, map[string]any{"k": "v"}),
		})
	}

	set, err := firstDb.SetKVs(t.Context(), values)
	require.NoError(t, err)

	for i := range values {
		values[i].ExpectedVersion = &set.Version
	}

	// fails even though all versions match, as the current versions have to be read
	// to be compared and a single read is limited to 10240 keys
	_, err = firstDb.SetKVs(t.Context(), values)
	require.ErrorContains(t, err, "specify at most 10240 keys")
}

func TestSet_ExpiresAt_FarFuture(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// a common way to say "never"
	farFuture := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{Time: &farFuture},
		},
	})
	require.NoError(t, err)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.NotNil(t, kvs[0].ExpiresAt)
	require.True(t, farFuture.Equal(*kvs[0].ExpiresAt))
}

func TestSet_ExpiresAt_LargeTTL(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// 300 years, does not fit in a time.Duration
	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(300 * 365 * 24 * 60 * 60))},
		},
	})
	require.NoError(t, err)

	// the ttl was accepted, so the key must not expire right away
	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1)
	require.NotNil(t, kvs[0].ExpiresAt)
	require.True(t, kvs[0].ExpiresAt.After(time.Now()))
}

func TestSet_ExpiresAt_MaxTTL(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "key",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(math.MaxUint64))},
		},
	})

	// a ttl that cannot be represented must be rejected as a user error
	if err != nil {
		dbErr, ok := errors.AsType[*Error](err)
		require.True(t, ok, "expected a user error, got: %v", err)
		require.True(t, dbErr.IsUser())
		return
	}

	// otherwise it was accepted, so the key must not expire right away
	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "key"}})
	require.NoError(t, err)
	require.Len(t, kvs, 1, "the ttl was accepted, but the key expired right away")
	require.True(t, kvs[0].ExpiresAt.After(time.Now()))
}

func TestSet_ExpiresAt_TimeIsReturnedInUTC(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	expiresAt := time.Date(2100, 1, 2, 3, 4, 5, 0, time.UTC)

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{
			Keyspace:  "default",
			Key:       "time",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{Time: &expiresAt},
		},
		{
			Keyspace:  "default",
			Key:       "ttl",
			Value:     toJson(t, map[string]any{"k": "v"}),
			ExpiresAt: &expiremarker.ExpireMarker{TTL: new(uint64(60))},
		},
	})
	require.NoError(t, err)

	kvs, err := firstDb.GetKVs(t.Context(), []types.KVGet{
		{Keyspace: "default", Key: "time"},
		{Keyspace: "default", Key: "ttl"},
	})
	require.NoError(t, err)
	require.Len(t, kvs, 2)

	// the input must be in UTC, and an expiry from a ttl is returned in UTC as well
	require.Equal(t, "time", kvs[0].Key)
	require.True(t, expiresAt.Equal(*kvs[0].ExpiresAt))
	require.Equal(t, time.UTC, kvs[0].ExpiresAt.Location(), "expires at from a time")

	require.Equal(t, "ttl", kvs[1].Key)
	require.Equal(t, time.UTC, kvs[1].ExpiresAt.Location(), "expires at from a ttl")
}

func TestSet_ExpectedVersion_TooManyKeysIsUserError(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	// one more than the limit
	values := make([]types.KVSet, 0, 10_241)
	for i := range 10_241 {
		values = append(values, types.KVSet{
			Keyspace:        "default",
			Key:             strconv.Itoa(i),
			Value:           toJson(t, map[string]any{"k": "v"}),
			ExpectedVersion: new(uint64(0)),
		})
	}

	_, err := firstDb.SetKVs(t.Context(), values)
	require.ErrorContains(t, err, "specify at most 10240 keys")

	dbErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected a user error, got: %v", err)
	require.True(t, dbErr.IsUser())
}

// gjson.Valid does not check string encoding, so a value with invalid UTF-8 is stored and
// handed back to readers as JSON, which RFC 8259 requires to be UTF-8.
func TestSet_ValueWithInvalidUTF8IsRejected(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 1)
	firstDb := dbs[0]

	_, err := firstDb.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "k", Value: []byte("{\"a\":\"\xff\xfe\"}")},
	})
	require.Error(t, err)
}

func TestSet_ConflictDoesNotLeakLogFile(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)

	for i := range 10 {
		// the second instance does not know about the write of the first one, so its first attempt conflicts
		for _, db := range dbs {
			_, err := db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "default", Key: fmt.Sprintf("key-%d", i), Value: toJson(t, map[string]any{"id": uuid.NewString()})},
			})
			require.NoError(t, err)
		}
	}

	entries, err := os.ReadDir("/proc/self/fd")
	require.NoError(t, err)

	for _, entry := range entries {
		link, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		for _, db := range dbs {
			require.False(t, strings.HasPrefix(link, filepath.Join(db.Dir, "changelog")+"/"),
				"a log file of a failed upload is still open: %s", link)
		}
	}
}

func TestSet_StaleInstanceAfterGarbageCollectionIsNotLost(t *testing.T) {
	t.Parallel()

	dbs := NewDatabases(t, 2)
	active, stale := dbs[0], dbs[1]

	for range 10 {
		_, err := active.SetKVs(t.Context(), []types.KVSet{
			{Keyspace: "default", Key: uuid.NewString(), Value: toJson(t, map[string]any{"k": uuid.NewString()})},
		})
		require.NoError(t, err)
	}

	requireCompact(t, active, defaultCompactionConfig)

	gc := requireGarbageCollect(t, active)
	require.NotZero(t, gc.LogCount)

	// the garbage collection waits 10 minutes before removing the logs, which the test skips, so the stale instance
	// is not stale for that long. It is enough that it did not check the object storage for over a minute
	time.Sleep(61 * time.Second)

	_, err := stale.SetKVs(t.Context(), []types.KVSet{
		{Keyspace: "default", Key: "stale", Value: toJson(t, map[string]any{"k": "v"})},
	})
	require.NoError(t, err)

	for name, db := range map[string]*DatabaseTestImpl{"active": active, "stale": stale} {
		kvs, err := db.GetKVs(t.Context(), []types.KVGet{{Keyspace: "default", Key: "stale"}})
		require.NoError(t, err)
		require.Len(t, kvs, 1, "the acknowledged write is not visible to the %s instance", name)
	}
}
