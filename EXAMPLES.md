# Examples

The full morodb API, as a Go library, over HTTP and over gRPC.

Every example uses the same data: users in the `users` keyspace and sessions in the `sessions` keyspace.
See [ARCHITECTURE.md](ARCHITECTURE.md) for the behavior behind each call and [`jqf-spec.md`](pkg/jqf/jqf-spec.md) for the filter language.

- [Go library](#go-library)
- [HTTP](#http)
- [gRPC](#grpc)

## Go library

```bash
go get github.com/0xB1a60/morodb
```

Building needs cgo and a C compiler (see [README.md](README.md#as-a-go-library)).

The snippets below share these imports:

```go
import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/0xB1a60/morodb/pkg/expiremarker"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)
```

### Open and close

```go
db, err := morodb.Open(ctx, morodb.ObjectStorageConfig{
	Type:            "generic", // "generic" (MinIO, Silo, ...) or "s3"
	Endpoint:        "http://localhost:9000",
	Region:          "us-east-1",
	AccessKeyId:     "minioadmin",
	SecretAccessKey: "minioadmin",
	BucketName:      "morodb", // created when it does not exist
	UsePathStyle:    true,
}, morodb.WithDataDirectory("data"))
if err != nil {
	log.Fatal(err)
}
defer func() {
	if err := db.Close(ctx); err != nil {
		log.Println(err)
	}
}()
```

Optional settings, each replaces the whole group of defaults:

| Option | Defaults |
|---|---|
| `WithDataDirectory` | `data`, relative to the working directory |
| `WithSetRetry` | 50 attempts, 100 ms delay, 5 s max delay |
| `WithSetBatchConfig` | flush after 5 s or 128 MiB |
| `WithWatcher` | poll other instances every 5 s, drop a consumer after a 5 s send timeout, send a snapshot to an idle watch of keys every 5 min (at least 1 min) |
| `WithSnapshotFreeze` | expire a freeze 15 min after the last `FreezeSnapshot` |
| `WithPeriodicSyncer` | pull new changes from object storage every 10 min, even without reads |
| `WithMaintenance` | disabled, see [Maintenance](#maintenance) |
| `WithLocalStorage` | 100 open blocks, replay log maintenance every 10 min |
| `WithMitigation` | MinIO LIST gap mitigation, detected automatically |

### Set

A set writes all of its values or none of them, and returns one version for the whole write.

```go
ttl := uint64(3600)
res, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "users", Key: "alice", Value: types.JSON(`{"name":"Alice","age":30,"tags":["admin"]}`)},
	{Keyspace: "users", Key: "bob", Value: types.JSON(`{"name":"Bob","age":25}`)},
	// expires an hour after the write
	{Keyspace: "sessions", Key: "abc123", Value: types.JSON(`{"user":"alice"}`),
		ExpiresAt: &expiremarker.ExpireMarker{TTL: &ttl}},
})
if err != nil {
	log.Fatal(err)
}
fmt.Println("written at version", res.Version)
```

Expire at an absolute time, which must be in UTC:

```go
expiresAt := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
_, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "sessions", Key: "def456", Value: types.JSON(`{"user":"bob"}`),
		ExpiresAt: &expiremarker.ExpireMarker{Time: &expiresAt}},
})
```

Delete:

```go
_, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "sessions", Key: "def456", IsDeleted: true},
})
```

### Set with an expected version

`ExpectedVersion` only writes when the key still has that version. `0` means that the key must not exist.

```go
mustNotExist := uint64(0)
_, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "users", Key: "carol", Value: types.JSON(`{"name":"Carol","age":41}`), ExpectedVersion: &mustNotExist},
})

current := uint64(2)
_, err = db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "users", Key: "bob", Value: types.JSON(`{"name":"Bob","age":26}`), ExpectedVersion: &current},
})
```

### Set with an expected precondition

`ExpectedPrecondition` only writes when the current value of the key matches a filter. A key that does not exist never matches. It cannot be combined with `ExpectedVersion` on the same key.

```go
pending, err := jqf.Parse(`status = "pending"`)
if err != nil {
	log.Fatal(err)
}

_, err = db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "jobs", Key: "job1", Value: types.JSON(`{"status":"running"}`), ExpectedPrecondition: pending},
})
```

When a version or a precondition does not match nothing is written, and the error has every key that did not match:

```go
if failed, ok := errors.AsType[*morodb.PreconditionError](err); ok {
	for _, failure := range failed.Failures {
		fmt.Println(failure.Keyspace, failure.Key, failure.CurrentVersion, failure.Reason)
	}
}
```

`IsPreconditionFailed` of `morodb.Error` reports the same without the keys.

`IsRetriesExhausted` reports that the write lost every retry to concurrent writes, it can be retried.

### Patch

Changes parts of a value, without reading it first. The operations are applied in order, and a key that does not exist starts from `{}`:

```go
_, err := db.PatchKVs(ctx, []types.KVPatch{
	{Keyspace: "users", Key: "alice", Ops: []types.PatchOp{
		{Op: types.PatchSet, Path: "address.city", Value: types.JSON(`"Sofia"`)},
		{Op: types.PatchIncrement, Path: "logins", Value: types.JSON(`1`)},
		{Op: types.PatchRemove, Path: "legacy"},
	}},
})
```

- `PatchSet` creates any missing parents, and replaces a parent of another type. The value can be any JSON, including `null`.
- `PatchIncrement` creates a missing number, and fails for anything else that is not a number. The amount can be negative.
- `PatchRemove` does nothing when the path is missing.
- An index such as `tags[1]` must be at most the length of the array, which adds an element. Special characters in a name need quotes: `"zip.code"`.
- The expiry cannot be changed: an existing key keeps the one it has, and a new key never expires.

The new documents are returned, here to get the next number of a sequence:

```go
res, err := db.PatchKVs(ctx, []types.KVPatch{
	{Keyspace: "sequences", Key: "invoice", Ops: []types.PatchOp{
		{Op: types.PatchIncrement, Path: "n", Value: types.JSON(`1`)},
	}},
})
if err != nil {
	log.Fatal(err)
}
if len(res.Values) > 0 {
	fmt.Println(string(res.Values[0].Value)) // {"n":1}
}
```

The values can be missing although the patch is stored, when the time of the write could not be read.

`ExpectedVersion` and `ExpectedPrecondition` work as in a set, and see the value before the patch. An array can change between a read and a patch, so check that an index still has the expected element:

```go
sameItem, err := jqf.Parse(`items[2].sku = "A-7"`)
if err != nil {
	log.Fatal(err)
}

_, err = db.PatchKVs(ctx, []types.KVPatch{
	{Keyspace: "carts", Key: "alice", ExpectedPrecondition: sameItem, Ops: []types.PatchOp{
		{Op: types.PatchIncrement, Path: "items[2].quantity", Value: types.JSON(`1`)},
	}},
})
```

When a patch does not fit the current value, such as an increment of a string, nothing is written and the error is a `PreconditionError`, as above.

After any other error the outcome can be unknown, and patching again could then apply an increment twice. A patch with an `ExpectedVersion` is applied at most once.

### Transaction with checks

Writes only if every check holds. A check can be about any key, also one that is not written, and has exactly one of `ExpectedVersion`, `ExpectedPrecondition` and `MustExist`. This creates an order that does not exist yet, only for an active customer:

```go
active, err := jqf.Parse(`status = "active"`)
if err != nil {
	log.Fatal(err)
}

mustNotExist := uint64(0)
res, err := db.TransactKVs(ctx,
	[]types.KVCheck{
		{Keyspace: "customers", Key: "alice", ExpectedPrecondition: active},
		{Keyspace: "orders", Key: "42", ExpectedVersion: &mustNotExist},
	},
	[]types.KVWrite{
		{Keyspace: "orders", Key: "42", Value: types.JSON(`{"customer":"alice"}`)},
	},
	nil,
)
if err != nil {
	log.Fatal(err)
}
fmt.Println("written at version", res.Version)
```

The last argument is for patches, which are the same as those of `PatchKVs` without the conditions. This creates an order and takes its item from the stock, only while there is any left:

```go
inStock, err := jqf.Parse(`left > 0`)
if err != nil {
	log.Fatal(err)
}

_, err = db.TransactKVs(ctx,
	[]types.KVCheck{{Keyspace: "stock", Key: "book", ExpectedPrecondition: inStock}},
	[]types.KVWrite{{Keyspace: "orders", Key: "43", Value: types.JSON(`{"item":"book"}`)}},
	[]types.KVPatchWrite{{Keyspace: "stock", Key: "book", Ops: []types.PatchOp{
		{Op: types.PatchIncrement, Path: "left", Value: types.JSON(`-1`)},
	}}},
)
```

A key can be written or patched, not both. `morodb.WithTransactReturnValues()` returns the new documents.

`MustExist` accepts any version and value. On a key that is also written, it means "update, but never create":

```go
_, err := db.TransactKVs(ctx,
	[]types.KVCheck{{Keyspace: "users", Key: "alice", MustExist: true}},
	[]types.KVWrite{{Keyspace: "users", Key: "alice", Value: types.JSON(`{"name":"Alice","age":31}`)}},
	nil,
)
```

When a check does not hold nothing is written, and the error is the same as for a set: a `PreconditionError` with every check that failed.

A lease is a key with a TTL that is created only when it does not exist. Its version proves that it is still held:

```go
ttl := uint64(60)
mustNotExist := uint64(0)
lease, err := db.TransactKVs(ctx,
	[]types.KVCheck{{Keyspace: "leases", Key: "job1", ExpectedVersion: &mustNotExist}},
	[]types.KVWrite{{Keyspace: "leases", Key: "job1", Value: types.JSON(`{"owner":"worker-7"}`), ExpiresAt: &expiremarker.ExpireMarker{TTL: &ttl}}},
	nil,
)
if err != nil {
	log.Fatal(err)
}

// fails when another worker has taken the lease in the meantime
_, err = db.TransactKVs(ctx,
	[]types.KVCheck{{Keyspace: "leases", Key: "job1", ExpectedVersion: &lease.Version}},
	[]types.KVWrite{{Keyspace: "results", Key: "job1", Value: types.JSON(`{"status":"done"}`)}},
	nil,
)
```

### Batched set

Groups the write with the concurrent writes of this instance. It takes longer, up to the batch interval, but saves object storage requests.

```go
_, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "events", Key: "e1", Value: types.JSON(`{"type":"login"}`)},
}, morodb.WithSetBatch())
```

### Write timestamp and version

An object `{"morodb_internal": true, "type": "write_timestamp"}` inside a value is replaced by the time of the write, as an RFC3339 string in UTC. `{"morodb_internal": true, "type": "write_version"}` is replaced by the version of the write, as a number. `writemarker.Timestamp()` and `writemarker.Version()` return them as a map. When one is the whole value, it is stored as it is. When the name of a field that leads to one is repeated in its object, the write is rejected. They work the same over HTTP, gRPC and MCP.

```go
_, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "users", Key: "alice", Value: types.JSON(`{"name":"Alice","updated_at":{"morodb_internal":true,"type":"write_timestamp"},"updated_in":{"morodb_internal":true,"type":"write_version"}}`)},
})
// read as {"name":"Alice","updated_at":"2026-12-21T10:00:00Z","updated_in":42}
```

### Vectors

An object `{"morodb_internal": true, "type": "vector", "value": [0.12, -0.5]}` inside a value is replaced by the array, which filters can then search. `writemarker.Vector(numbers)` returns it as a map. A read returns only the array, so a document that is written back as a whole needs the object again. A patch keeps the vectors it does not change.

```go
_, err := db.SetKVs(ctx, []types.KVSet{
	{Keyspace: "articles", Key: "refunds", Value: types.JSON(`{"title":"Refunds","embedding":{"morodb_internal":true,"type":"vector","value":[0.12,-0.5]}}`)},
})

// the query vector is made by the same model as the stored ones
filter, err := jqf.Parse(`embedding cosine(< 0.3) ` + jqf.FormatVector([]float32{0.1, -0.4}))
for kv, err := range db.ListKVs(ctx, "articles", morodb.WithListKVValueFilter(*filter)) {
	// ...
}
```

### Read, change and write

For a change that depends on the current value and is more than a [patch](#patch), read the key and write it back only if it still has the version that was read:

```go
kvs, err := db.GetKVs(ctx, []types.KVGet{{Keyspace: "users", Key: "alice"}})
if err != nil {
	log.Fatal(err)
}
if len(kvs) == 0 {
	log.Fatal("alice does not exist")
}

// change kvs[0].Value

_, err = db.TransactKVs(ctx,
	[]types.KVCheck{{Keyspace: "users", Key: "alice", ExpectedVersion: &kvs[0].Version}},
	[]types.KVWrite{{Keyspace: "users", Key: "alice", Value: types.JSON(`{"name":"Alice","age":31,"tags":["admin"]}`)}},
	nil,
)
```

When alice was changed in the meantime nothing is written and the error is a `PreconditionError`. The change then has to be made again from the new value. When the change depends on several keys, add a check for each of them.

### Get

Keys that do not exist are left out of the result.

```go
kvs, err := db.GetKVs(ctx, []types.KVGet{
	{Keyspace: "users", Key: "alice"},
	{Keyspace: "users", Key: "nobody"},
})
for _, kv := range kvs {
	fmt.Println(kv.Keyspace, kv.Key, kv.Version, string(kv.Value), kv.ExpiresAt)
}
```

`morodb.WithGetReVerifyLatest()` checks after reading that the result is the latest state. It can be slow while there are many writes.

### Exist

Like get, without the values.

```go
existing, err := db.ExistKVs(ctx, []types.KVGet{
	{Keyspace: "users", Key: "alice"},
	{Keyspace: "users", Key: "nobody"},
})
for _, kv := range existing {
	fmt.Println(kv.Keyspace, kv.Key, kv.Version, kv.ExpiresAt)
}
```

Accepts `morodb.WithExistReVerifyLatest()`.

### List keyspaces

```go
keyspaces, err := db.ListKeyspaces(ctx)
for _, ks := range keyspaces {
	fmt.Println(ks.Name)
}
```

Accepts `morodb.WithListKeyspacesReVerifyLatest()`.

### List

Iterates the keys of a keyspace in key order. Every key comes with its value, which stays valid after moving to the next key.

```go
for kv, err := range db.ListKVs(ctx, "users") {
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(kv.Key, kv.Version, string(kv.Value))
}
```

Start after a key (exclusive) and keep only the values that match a filter:

```go
filter, err := jqf.Parse(`age >= 30 AND name starts "A"`)
if err != nil {
	log.Fatal(err)
}
for kv, err := range db.ListKVs(ctx, "users",
	morodb.WithListKVStartKey("a"),
	morodb.WithListKVValueFilter(*filter)) {
	// ...
}
```

The iterator can be used only once.

### Snapshot

Pins listings to one state, so that listing in several parts observes the same data. It becomes too old once a compaction runs after it was taken, reading from it then fails with `morodb.ErrSnapshotTooOld`.

```go
snapshot, err := db.NewSnapshot(ctx)
for kv, err := range db.ListKVs(ctx, "users", morodb.WithListKVSnapshot(*snapshot)) {
	// ...
}

// to use it later, for example in another request or on another instance
text, err := types.EncodeSnapshotRead(*snapshot)

restored, err := types.DecodeSnapshotRead(text)
```

### Freeze a snapshot

Holds compaction back, so that the snapshot stays valid. Remove the freeze when done, otherwise it is held until it expires, which `WithSnapshotFreeze` sets.

```go
err = db.FreezeSnapshot(ctx, *snapshot)

// extends the freeze, listing does not. Call it in between when listing for longer
err = db.FreezeSnapshot(ctx, *snapshot)

// releases it on this instance, the others it was frozen on hold it until it expires
err = db.RemoveSnapshotFreeze(ctx, *snapshot)
```

### Explain a filter

Shows why each document passes or fails a filter.

```go
filter, err := jqf.Parse(`age >= 30 AND name starts "A"`)
traced, err := db.ExplainFilterKVs(ctx, *filter, []types.KVGet{{Keyspace: "users", Key: "bob"}})
for _, kv := range traced {
	fmt.Println(kv.Key, kv.Trace.Pass)
}
```

Accepts `morodb.WithExplainFilterReVerifyLatest()`.

### Watch

Streams the changes until the context is cancelled. The values are shared between consumers and must not be modified.
When specific keys are watched, a key that expires is sent as a delete, with the version it was last set at. `ExpiresAt` is only set for keys that expire.

```go
changes, err := db.WatchKVs(ctx, types.WatchKeyspace("users"))
if err != nil {
	log.Fatal(err)
}
for change := range changes {
	if change.Err != nil {
		log.Fatal(change.Err)
	}
	for _, kv := range change.Values {
		fmt.Println(kv.Keyspace, kv.Key, kv.Version, kv.IsDeleted, string(kv.Value))
	}
}
```

Other filters:

```go
types.WatchAll()
types.WatchSpecificKeys([]types.KVGet{{Keyspace: "users", Key: "alice"}})
types.WatchValue(*filter) // deletes are never delivered
```

Deletes have no value, so they never match a filter. A watch with a `ValueFilter`, on a keyspace or on everything, is not told that a key was deleted, nor that it changed to a value that no longer matches.

When watching specific keys, `morodb.WithWatchIncludeInitial()` sends their current values as the first result, before any change. Missing and expired keys are left out, so it can be empty. It is rejected for the other filters:

```go
changes, err := db.WatchKVs(ctx, types.WatchSpecificKeys([]types.KVGet{{Keyspace: "users", Key: "alice"}}),
	morodb.WithWatchIncludeInitial())
```

### Resume a watch

When watching specific keys, every result has a `Snapshot`, from which the watch can be resumed on any instance. Store it after the values are processed. A result can have only a snapshot and no values, an idle watch regularly gets one, how often is set with `WithWatcher`.

`morodb.WithWatchSnapshot` first sends everything that has changed since the snapshot as one result, if there is anything. Keys that expired in the meantime are sent as deletes. It is rejected for the other filters, and together with `WithWatchIncludeInitial`.

```go
filter := types.WatchSpecificKeys([]types.KVGet{{Keyspace: "users", Key: "alice"}})

changes, err := db.WatchKVs(ctx, filter, morodb.WithWatchSnapshot(*snapshot))
if errors.Is(err, morodb.ErrSnapshotTooOld) {
	// a compaction ran in the meantime. Start from the current values,
	// the watched keys that are not in the first result do not exist anymore
	changes, err = db.WatchKVs(ctx, filter, morodb.WithWatchIncludeInitial())
}
if err != nil {
	log.Fatal(err)
}
for change := range changes {
	if change.Err != nil {
		log.Fatal(change.Err)
	}
	for _, kv := range change.Values {
		// ...
	}
	snapshot = change.Snapshot
}
```

A compaction makes the snapshot too old, call `FreezeSnapshot` on the last one while it is still valid to survive being away. Remove the freeze once the watch is resumed, `WatchKVs` does not do it.

The snapshot does not have to be from a watch. To list and then watch without a gap:

```go
snapshot, err := db.NewSnapshot(ctx)
for kv, err := range db.ListKVs(ctx, "users", morodb.WithListKVSnapshot(*snapshot)) {
	// ...
}
changes, err := db.WatchKVs(ctx, filter, morodb.WithWatchSnapshot(*snapshot))
```

### Settings

Changes are applied by the next compaction.

```go
settings, err := db.GetSettings(ctx)
fmt.Println(settings.Compression, settings.BlockIndex, settings.NextCompression, settings.NextBlockIndex)

changed, err := db.SetSettings(ctx, morodb.WithSettingCompression(false), morodb.WithSettingBlockIndex(true))
```

### Maintenance

Compaction, garbage collection and the removal of the locks of instances that stopped without releasing them run in the background of an instance opened with `WithMaintenance`. It is off by default in the library, and on by default in the standalone application.

```go
db, err := morodb.Open(ctx, storage, morodb.WithMaintenance(morodb.MaintenanceConfig{
	Enabled: true,
	// compaction is skipped below this size of the changelogs, at least 64 MiB
	MinSize: 512 << 20,
	// target size of a block, at least 128 MiB
	BlockSize: 1 << 30,
	// at least 5 minutes
	CompactionInterval: 15 * time.Minute,
	// the longest time between two garbage collections, one also runs after every compaction, at least 1 hour
	GarbageCollectionInterval: 12 * time.Hour,
}))
```

- At least one of the instances sharing a bucket must have it enabled, otherwise the changelogs and the unused objects pile up. Several can have it enabled, only one runs a compaction or a garbage collection at a time.
- An instance that crashes during maintenance leaves its lock behind, which holds back all maintenance until an enabled instance removes it, usually within 15 to 30 minutes.
- Errors are logged, and tried again on the next interval.
- `Close` cancels the running maintenance.

The standalone application is configured with:

| Variable | Default |
|---|---|
| `MORODB_MAINTENANCE_ENABLED` | `true` |
| `MORODB_MAINTENANCE_MIN_SIZE` | `536870912` |
| `MORODB_MAINTENANCE_BLOCK_SIZE` | `1073741824` |
| `MORODB_MAINTENANCE_COMPACTION_INTERVAL` | `15m` |
| `MORODB_MAINTENANCE_GARBAGE_COLLECTION_INTERVAL` | `12h` |

## HTTP

The standalone application serves the HTTP API on port `8080` (`MORODB_HTTP_PORT`). It also serves:

- `/swagger/index.html`: the interactive API reference.
- `/ui`: a web UI.
- `/mcp`: an MCP server for AI assistants, with tools for every call below except watch.
- `/healthz` and `/readyz`: liveness and readiness probes.

Errors are returned as `{"error": "..."}`, with `400` for user errors and `503` when the write lost every retry and can be retried.

A JSON request body, other than the raw value of a single-key set, is read as JSON when it has no `Content-Type`. `curl -d` sends `application/x-www-form-urlencoded`, so the examples set `Content-Type: application/json`.

### Set

A single key, the body is the value:

```bash
curl -X PUT localhost:8080/kvs/set/users/alice -d '{"name":"Alice","age":30,"tags":["admin"]}'
```

```json
{"version":2}
```

Expire after 3600 seconds (`%2B` is an encoded `+`) or at an absolute UTC time:

```bash
curl -X PUT 'localhost:8080/kvs/set/sessions/abc123?expires-at=%2B3600' -d '{"user":"alice"}'
```

```bash
curl -X PUT 'localhost:8080/kvs/set/sessions/def456?expires-at=2030-01-01T00:00:00Z' -d '{"user":"bob"}'
```

Only write when the key does not exist yet, or still has a version:

```bash
curl -X PUT 'localhost:8080/kvs/set/users/carol?expect-version=0' -d '{"name":"Carol","age":41}'
```

```bash
curl -X PUT 'localhost:8080/kvs/set/users/alice?expect-version=2' -d '{"name":"Alice","age":31,"tags":["admin"]}'
```

Delete:

```bash
curl -X PUT 'localhost:8080/kvs/set/sessions/def456?delete=true'
```

Several keys in one write:

```bash
curl -X PUT -H 'Content-Type: application/json' localhost:8080/kvs/set -d '[
  {"keyspace": "users", "key": "bob", "value": {"name": "Bob", "age": 25}},
  {"keyspace": "users", "key": "dave", "value": {"name": "Dave", "age": 35}, "expected_version": 0},
  {"keyspace": "sessions", "key": "ghi789", "value": {"user": "bob"}, "expires_at": {"ttl": 3600}},
  {"keyspace": "sessions", "key": "abc123", "is_deleted": true}
]'
```

Delete only if the current value matches a filter. `-G` sends the data as query parameters:

```bash
curl -G -X PUT localhost:8080/kvs/set/jobs/job1 --data-urlencode 'expect-precondition=status = "done"' -d 'delete=true'
```

The same condition in a body, here to claim a pending job:

```bash
curl -X PUT -H 'Content-Type: application/json' localhost:8080/kvs/set -d '[
  {"keyspace": "jobs", "key": "job1", "value": {"status": "running"}, "expected_precondition": "status = \"pending\""}
]'
```

When a version or a precondition does not match, the status is `412` and nothing is written:

```json
{"error":"setting values: precondition failed for jobs/job1: the value at version 7 does not match the expected precondition","failures":[{"keyspace":"jobs","key":"job1","current_version":7,"reason":"the value at version 7 does not match the expected precondition"}]}
```

Change parts of a value, the body is an array of operations. `op` is `set`, `remove` or `increment`, see the [library](#patch) for what they do:

```bash
curl -X PATCH -H 'Content-Type: application/json' localhost:8080/kvs/patch/users/alice -d '[
  {"op": "set", "path": "address.city", "value": "Sofia"},
  {"op": "increment", "path": "logins", "value": 1},
  {"op": "remove", "path": "legacy"}
]'
```

`expect-version` and `expect-precondition` work as in a set. The key keeps its expiry, which a patch cannot change. When an operation does not fit the current value, the status is also `412`.

The response has the new document next to the version, in the same form as for several keys in one write:

```bash
curl -X PATCH -H 'Content-Type: application/json' localhost:8080/kvs/patch -d '[
  {"keyspace": "sequences", "key": "invoice", "ops": [{"op": "increment", "path": "n", "value": 1}]},
  {"keyspace": "jobs", "key": "job1", "ops": [{"op": "set", "path": "status", "value": "running"}], "expected_precondition": "status = \"pending\""}
]'
```

```json
{"version":8,"values":[{"keyspace":"sequences","key":"invoice","value":{"n":1},"version":8},{"keyspace":"jobs","key":"job1","value":{"status":"running"},"version":8}]}
```

Write only if other keys are in a given state. Each check has exactly one of `expected_version`, `expected_precondition` and `must_exist`:

```bash
curl -X POST -H 'Content-Type: application/json' localhost:8080/kvs/transact -d '{
  "checks": [
    {"keyspace": "customers", "key": "alice", "expected_precondition": "status = \"active\""},
    {"keyspace": "teams", "key": "sales", "must_exist": true},
    {"keyspace": "orders", "key": "42", "expected_version": 0}
  ],
  "writes": [
    {"keyspace": "orders", "key": "42", "value": {"customer": "alice"}}
  ]
}'
```

```json
{"version":8}
```

`patches` changes parts of values in the same transaction, and `writes` can then be left out. The new documents are only returned with the header `X-RETURN-VALUES: true`:

```bash
curl -X POST -H 'Content-Type: application/json' localhost:8080/kvs/transact -d '{
  "checks": [{"keyspace": "stock", "key": "book", "expected_precondition": "left > 0"}],
  "writes": [{"keyspace": "orders", "key": "43", "value": {"item": "book"}}],
  "patches": [{"keyspace": "stock", "key": "book", "ops": [{"op": "increment", "path": "left", "value": -1}]}]
}'
```

When a check does not hold, the status is `412`, with the same body as above and every check that failed.

Batched, with the concurrent writes of the instance:

```bash
curl -X PUT -H 'X-BATCH: true' localhost:8080/kvs/set/events/e1 -d '{"type":"login"}'
```

### Get

A single key returns the stored value, with its version in the `X-VERSION` header:

```bash
curl -i localhost:8080/kvs/get/users/alice
```

```
HTTP/1.1 200 OK
Etag: "..."
X-Version: 6

{"name":"Alice","age":31,"tags":["admin"]}
```

Several keys: each query parameter name is a keyspace and each value a key. Keys that do not exist are left out.

```bash
curl 'localhost:8080/kvs/get?users=alice&users=bob&sessions=abc123'
```

```json
[{"keyspace":"users","key":"alice","value":{"name":"Alice","age":31,"tags":["admin"]},"version":6}, ...]
```

The same with a body, for many keys:

```bash
curl -X POST -H 'Content-Type: application/json' localhost:8080/kvs/get -d '[{"keyspace": "users", "key": "alice"}, {"keyspace": "users", "key": "bob"}]'
```

Every get returns an `ETag`. Sending it back in `If-None-Match` returns `304 Not Modified` while nothing changed:

```bash
curl -i -H 'If-None-Match: "<etag>"' localhost:8080/kvs/get/users/alice
```

`X-RE-VERIFY-LATEST: true` checks after reading that the result is the latest state. It works on get, exist, explain and keyspaces.

### Exist

```bash
curl -I localhost:8080/kvs/exist/users/alice
```

Returns `200` with the version in `X-VERSION`, or `404`. For several keys:

```bash
curl 'localhost:8080/kvs/exist?users=alice&users=nobody'
```

```bash
curl -X POST -H 'Content-Type: application/json' localhost:8080/kvs/exist -d '[{"keyspace": "users", "key": "alice"}]'
```

### List keyspaces

```bash
curl localhost:8080/keyspaces
```

```json
[{"name":"events"},{"name":"sessions"},{"name":"users"}]
```

### List

```bash
curl 'localhost:8080/kvs/list/users?limit=2'
```

```json
{"values":[{"key":"alice","value":{...},"version":6},{"key":"bob","value":{...},"version":4}],"continuation_token":"..."}
```

Pass `continuation_token` back to read the next page. The listing is complete once a response has no token.

```bash
curl 'localhost:8080/kvs/list/users?limit=2&continuation-token=<token>'
```

Only the values that match a filter (URL-encoded):

```bash
curl -G localhost:8080/kvs/list/users --data-urlencode 'filter=age >= 30 AND name starts "A"'
```

A filter that is too long for a URL, such as one with a vector, can be sent in a body with the method `QUERY`. Watches of a keyspace and explain accept it too:

```bash
curl -X QUERY -H 'Content-Type: application/json' localhost:8080/kvs/list/articles -d '{"filter": "embedding cosine(< 0.3) [0.12, -0.5]"}'
```

Consistent pages: `snapshot=read` pins the listing to one state, `snapshot=freeze` also holds compaction back until the last page is read. Pass a `snapshot` with every continuation token, `freeze` with a token from a `read` listing freezes the same snapshot.

```bash
curl -i 'localhost:8080/kvs/list/users?limit=2&snapshot=freeze'
```

A freeze returns its id in `X-SNAPSHOT-FROZEN-ID`. Release it when stopping before the last page. Only the instance that receives the request releases it, the other instances it was used on hold it until it expires.

```bash
curl -X DELETE localhost:8080/snapshot/<id>
```

### Explain a filter

```bash
curl localhost:8080/kvs/explain/age%20%3E%3D%2030/users/bob
```

```bash
curl 'localhost:8080/kvs/explain/age%20%3E%3D%2030?users=alice&users=bob'
```

```bash
curl -X POST -H 'Content-Type: application/json' localhost:8080/kvs/explain/age%20%3E%3D%2030 -d '[{"keyspace": "users", "key": "bob"}]'
```

With a long filter in the body, which is then not in the path:

```bash
curl -X QUERY -H 'Content-Type: application/json' localhost:8080/kvs/explain/users/bob -d '{"filter": "age >= 30"}'
```

```bash
curl -X QUERY -H 'Content-Type: application/json' 'localhost:8080/kvs/explain?users=alice&users=bob' -d '{"filter": "age >= 30"}'
```

`X-PRETTY: true` returns the traces as HTML.

### Watch

Server-Sent Events by default, one `change` event per key:

```bash
curl -N localhost:8080/kvs/watch/users
```

```
event: change
data: {"keyspace":"users","key":"alice","value":{"name":"Alice","age":32},"version":7}
```

A value that was stored with line breaks has a `data:` field for each line, which Server-Sent Events clients join again.

A delete has `"is_deleted":true` and no value, `expires_at` is only present for keys that expire. A key that expires is sent as a delete, with the version it was last set at, only when specific keys are watched.

Other targets:

```bash
curl -N localhost:8080/kvs/watch/users/alice
```

```bash
curl -N 'localhost:8080/kvs/watch?users=alice&sessions=abc123'
```

```bash
curl -N localhost:8080/kvs/watch
```

With a filter, deletes are never sent, as they have no value to match. The watch is not told that a key was deleted, nor that it changed to a value that no longer matches:

```bash
curl -N -G localhost:8080/kvs/watch/users --data-urlencode 'filter=age >= 30'
```

When watching keys, `X-INCLUDE-INITIAL: true` first sends their current values as ordinary `change` events. Missing and expired keys are left out. The header is rejected when watching a keyspace or everything:

```bash
curl -N -H 'X-INCLUDE-INITIAL: true' 'localhost:8080/kvs/watch?users=alice&sessions=abc123'
```

When watching keys, a `snapshot` event follows the changes, from which the watch can be resumed on any instance, a watch without changes regularly gets a new one:

```
event: change
data: {"keyspace":"users","key":"alice","value":{"name":"Alice","age":32},"version":7}

event: snapshot
data: <snapshot>
```

Send the last one back in `X-SNAPSHOT` to resume. What has changed since the snapshot is sent first, and keys that expired in the meantime are sent as deletes:

```bash
curl -N -H 'X-SNAPSHOT: <snapshot>' 'localhost:8080/kvs/watch?users=alice&sessions=abc123'
```

It fails with `410 Gone` when a compaction ran in the meantime. Watch with `X-INCLUDE-INITIAL: true` instead, and treat the watched keys that are not in the current values as deleted.

`EventSource` cannot set headers, so it cannot resume: the changes made while it reconnects are missed. Browsers have to read the stream with `fetch` instead.

The same paths upgrade to a WebSocket when asked to. Each message is then a JSON array of changes:

```bash
websocat ws://localhost:8080/kvs/watch/users
```

When watching keys, the snapshot is a message of its own after the changes, `{"snapshot":"<snapshot>"}`. Resume with the `X-SNAPSHOT` header. Browsers cannot set headers on a WebSocket, so they have to read Server-Sent Events with `fetch` to resume. An error is also an object, `{"error":"..."}`, sent before the connection is closed.

### Settings

```bash
curl localhost:8080/database/settings
```

```json
{"compression":true,"block_index":true}
```

```bash
curl -X PATCH -H 'Content-Type: application/json' localhost:8080/database/settings -d '{"compression": false}'
```

```json
{"version":10}
```

The change stays pending until the next compaction:

```json
{"compression":true,"block_index":true,"next_compression":false}
```

## gRPC

The standalone application serves gRPC on port `50051` (`MORODB_GRPC_PORT`), defined in [`morodb.proto`](cmd/client/grpc/morodbv1/morodb.proto). Server reflection is enabled, so tools such as [grpcurl](https://github.com/fullstorydev/grpcurl) need no proto file.

Status codes: `INVALID_ARGUMENT` for user errors, `FAILED_PRECONDITION` when a key does not match its `expected_version` or `expected_precondition`, a check of a transaction does not hold or a patch does not fit the current value, `OUT_OF_RANGE` when a compaction went past a snapshot, `UNAVAILABLE` when the call can be retried (retries are exhausted, a watch was closed or the server is shutting down), `INTERNAL` for anything else.

### Go client

```go
import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)
```

```go
conn, err := grpc.NewClient("localhost:50051",
	grpc.WithTransportCredentials(insecure.NewCredentials()),
	// values can be up to 16 MiB, above the 4 MiB default
	grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)))
if err != nil {
	log.Fatal(err)
}
defer conn.Close()

client := morodbv1.NewMoroDBClient(conn)

set, err := client.SetKVs(ctx, &morodbv1.SetKVsRequest{
	Values: []*morodbv1.KVSet{
		{Keyspace: "users", Key: "alice", Change: &morodbv1.KVSet_Value{Value: []byte(`{"name":"Alice","age":30}`)}},
		{Keyspace: "sessions", Key: "abc123", Change: &morodbv1.KVSet_Value{Value: []byte(`{"user":"alice"}`)},
			Expires: &morodbv1.KVSet_TtlSeconds{TtlSeconds: 3600}},
	},
})
fmt.Println("written at version", set.GetVersion())

patched, err := client.PatchKVs(ctx, &morodbv1.PatchKVsRequest{
	Patches: []*morodbv1.KVPatch{
		{Keyspace: "users", Key: "alice", Ops: []*morodbv1.PatchOp{
			{Type: morodbv1.PatchOp_TYPE_INCREMENT, Path: "age", Value: []byte(`1`)},
		}},
	},
})
fmt.Println("patched at version", patched.GetVersion())

got, err := client.GetKVs(ctx, &morodbv1.GetKVsRequest{
	Keys: []*morodbv1.Key{{Keyspace: "users", Key: "alice"}},
})
for _, kv := range got.GetValues() {
	fmt.Println(kv.GetKey(), kv.GetVersion(), string(kv.GetValue()))
}

stream, err := client.ListKVs(ctx, &morodbv1.ListKVsRequest{Keyspace: "users", Limit: 100})
for {
	item, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		break
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(item.GetValue().GetKey())
}
```

### grpcurl

`bytes` fields, such as `value`, are base64 in JSON. `eyJuYW1lIjoiQWxpY2UiLCJhZ2UiOjMwfQ==` is `{"name":"Alice","age":30}`.

```bash
grpcurl -plaintext localhost:50051 list morodb.v1.MoroDB
```

Set, with an expected version, an expected precondition, a TTL and a delete:

```bash
grpcurl -plaintext -d '{"values": [
  {"keyspace": "users", "key": "alice", "value": "eyJuYW1lIjoiQWxpY2UiLCJhZ2UiOjMwfQ=="},
  {"keyspace": "users", "key": "carol", "value": "eyJuYW1lIjoiQ2Fyb2wifQ==", "expected_version": 0},
  {"keyspace": "jobs", "key": "job1", "value": "eyJzdGF0dXMiOiJydW5uaW5nIn0=", "expected_precondition": "status = \"pending\""},
  {"keyspace": "sessions", "key": "abc123", "value": "eyJ1c2VyIjoiYWxpY2UifQ==", "ttl_seconds": 3600},
  {"keyspace": "sessions", "key": "def456", "is_deleted": true}
]}' localhost:50051 morodb.v1.MoroDB/SetKVs
```

Transaction, which only writes if every check holds:

```bash
grpcurl -plaintext -d '{"checks": [
  {"keyspace": "customers", "key": "alice", "expected_precondition": "status = \"active\""},
  {"keyspace": "teams", "key": "sales", "must_exist": true},
  {"keyspace": "orders", "key": "42", "expected_version": 0}
], "writes": [
  {"keyspace": "orders", "key": "42", "value": "eyJjdXN0b21lciI6ImFsaWNlIn0="}
]}' localhost:50051 morodb.v1.MoroDB/TransactKVs
```

Patch, the values are `"Sofia"` and `1`. The new documents are returned, raise the maximum receive size of the client first when they are large:

```bash
grpcurl -plaintext -d '{"patches": [
  {"keyspace": "users", "key": "alice", "ops": [
    {"type": "TYPE_SET", "path": "address.city", "value": "IlNvZmlhIg=="},
    {"type": "TYPE_INCREMENT", "path": "logins", "value": "MQ=="},
    {"type": "TYPE_REMOVE", "path": "legacy"}
  ]}
]}' localhost:50051 morodb.v1.MoroDB/PatchKVs
```

`TransactKVs` takes `patches` as well, and returns the new documents with `return_values`.

Batched:

```bash
grpcurl -plaintext -d '{"values": [{"keyspace": "events", "key": "e1", "value": "eyJ0eXBlIjoibG9naW4ifQ=="}], "batch": true}' \
  localhost:50051 morodb.v1.MoroDB/SetKVs
```

Get and exist:

```bash
grpcurl -plaintext -d '{"keys": [{"keyspace": "users", "key": "alice"}]}' localhost:50051 morodb.v1.MoroDB/GetKVs
```

```bash
grpcurl -plaintext -d '{"keys": [{"keyspace": "users", "key": "alice"}], "re_verify_latest": true}' localhost:50051 morodb.v1.MoroDB/ExistKVs
```

List keyspaces:

```bash
grpcurl -plaintext localhost:50051 morodb.v1.MoroDB/ListKeyspaces
```

List, streamed, with a filter:

```bash
grpcurl -plaintext -d '{"keyspace": "users", "limit": 2, "filter": "age >= 30"}' localhost:50051 morodb.v1.MoroDB/ListKVs
```

The last value of a full page comes with a `continuation_token`, pass it back to get the next page. To start after a given key instead, use `start_key`:

```bash
grpcurl -plaintext -d '{"keyspace": "users", "limit": 2, "continuation_token": "<token>"}' localhost:50051 morodb.v1.MoroDB/ListKVs
```

Consistent pages, as over HTTP: `SNAPSHOT_MODE_READ` pins the listing to one state, `SNAPSHOT_MODE_FREEZE` also holds compaction back until the last page is read. Pass a `snapshot_mode` with every continuation token. A listing that a compaction went past fails with `OUT_OF_RANGE`.

```bash
grpcurl -plaintext -d '{"keyspace": "users", "limit": 2, "snapshot_mode": "SNAPSHOT_MODE_FREEZE"}' \
  localhost:50051 morodb.v1.MoroDB/ListKVs
```

A freeze returns `frozen_snapshot` next to the token. Release it when stopping before the last page:

```bash
grpcurl -plaintext -d '{"snapshot": "<frozen_snapshot>"}' localhost:50051 morodb.v1.MoroDB/RemoveSnapshotFreeze
```

Explain a filter:

```bash
grpcurl -plaintext -d '{"filter": "age >= 30", "keys": [{"keyspace": "users", "key": "bob"}]}' \
  localhost:50051 morodb.v1.MoroDB/ExplainFilterKVs
```

Watch a keyspace, specific keys, values matching a filter, or everything (empty request). As over HTTP, a key that expires is sent as a delete only when specific keys are watched, `expires_at` is only set for keys that expire, and a watch with a `filter` never gets deletes:

```bash
grpcurl -plaintext -d '{"keyspace": "users"}' localhost:50051 morodb.v1.MoroDB/WatchKVs
```

```bash
grpcurl -plaintext -d '{"keys": {"keys": [{"keyspace": "users", "key": "alice"}]}}' localhost:50051 morodb.v1.MoroDB/WatchKVs
```

With `include_initial`, the current values of the keys are sent first, up to and including the first response with a `snapshot`. Missing and expired keys are left out. It requires `keys`:

```bash
grpcurl -plaintext -d '{"keys": {"keys": [{"keyspace": "users", "key": "alice"}]}, "include_initial": true}' localhost:50051 morodb.v1.MoroDB/WatchKVs
```

When watching `keys`, a response has a `snapshot` from which the watch can be resumed on any instance. A response can have only a snapshot, and changes above 4 MiB are split over several responses with the snapshot in the last one. A snapshot that a compaction went past fails with `OUT_OF_RANGE`, watch with `include_initial` instead and treat the watched keys that are not in the current values as deleted:

```bash
grpcurl -plaintext -d '{"keys": {"keys": [{"keyspace": "users", "key": "alice"}]}, "snapshot": "<snapshot>"}' localhost:50051 morodb.v1.MoroDB/WatchKVs
```

```bash
grpcurl -plaintext -d '{"keyspace": "users", "filter": "age >= 30"}' localhost:50051 morodb.v1.MoroDB/WatchKVs
```

```bash
grpcurl -plaintext -d '{"filter": "age >= 30"}' localhost:50051 morodb.v1.MoroDB/WatchKVs
```

```bash
grpcurl -plaintext localhost:50051 morodb.v1.MoroDB/WatchKVs
```

Settings:

```bash
grpcurl -plaintext localhost:50051 morodb.v1.MoroDB/GetSettings
```

```bash
grpcurl -plaintext -d '{"compression": false}' localhost:50051 morodb.v1.MoroDB/SetSettings
```
