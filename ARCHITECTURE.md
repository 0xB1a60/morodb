## Overview

morodb is a multi-writer, hybrid object-storage document database designed for storing and querying JSON documents.

It uses object storage as its distributed coordination and persistence layer, while relying on the local filesystem for reads and day-to-day operations.

## Highlights

- **Distributed writes:** Object storage coordinates concurrent writes using a First-Write-Wins strategy.
- **Local reads:** Reads are served from the local filesystem to minimize network overhead.
- **Durable acknowledgements:** Writes are acknowledged only after the corresponding object storage PUT request completes successfully.
- **No direct client communication**
- **No clock synchronization**
- **Strict JSON:** Documents must be valid JSON objects.
- **Low memory footprint**
- **Available as HTTP, including MCP, UI and as GRPC**

Data is organized into KKV (Keyspace-Key-Value) tuples:

`Keyspace → Key → Value`

Keyspaces are implicit and are neither explicitly created nor deleted. A keyspace ceases to exist when all its keys have been removed.

### Changelog

The changelog is the primary record of incoming changes. It is persisted in object storage and used to reconstruct the local database state.

New clients can synchronize by discovering and downloading the available changelogs.

### Replay Log

The local replay log uses SQLite with WAL with `synchronous=OFF` to prioritize write performance. `cksumvfs` is used to detect corruption.

Corruption of the local replay log following an abnormal shutdown is not considered a critical failure because it can be reconstructed entirely from the distributed changelog.

#### Maintenance

A maintenance cycle runs every 10 minutes.

Its responsibilities include:

- Removing obsolete versions.
- Cleaning up deleted SQLite pages.
- Checking database integrity and detecting potential bit flips.

Maintenance is intentionally designed to perform as little work as possible to avoid interfering with normal database operations.

### Blocks

A block is an immutable SQLite database containing a portion of the database state.

Blocks are separated by keyspace and key range (low-high boundaries).

They are loaded and unloaded dynamically depending on access requirements.

Each block can optionally have a separate in-memory Binary Fuse filter to accelerate existence checks. This behavior is configurable and enabled by default.

### Compaction

As changelogs accumulate, synchronizing a new client becomes increasingly expensive.

Compaction periodically merges previous changelogs into a consolidated representation, reducing the amount of history that new clients need to download and replay.

Compaction can require significant temporary disk space because the changelogs must be replayed and the resulting data redistributed into their respective blocks.

The keys of a keyspace are split in order into blocks whose files are as close as possible to the configured block size. The size of a file is calculated from the way SQLite stores the rows, so for block sizes from 100MB every block except the last one of a keyspace is within 10MB of it. The last block holds what is left, and is merged into the one before it when that stays within 10MB too.

- When a block ends at another key, all blocks after it in the keyspace change too and are uploaded again.
- A change of the block size applies to a keyspace the next time it is compacted, keyspaces without changes keep their blocks.
- Changes to the settings are applied by the next compaction, not immediately.
- The settings cannot be changed while compaction is running.

### Garbage Collection (GC)

Garbage collection runs periodically and removes obsolete objects from object storage.

This includes:

- Changelogs that have already been successfully compacted.
- Blocks that are no longer referenced, because a newer compaction replaced them, or they failed to commit.

## Features

### Batching

- A batch groups only the writes of a single instance, not those of other instances.
- When multiple writes in a batch have the same keyspace and key, only the last one is stored. The previous ones are dropped and logged, but their callers still get a successful result.
- All writes in a batch share one version and one outcome. If the batch fails, it fails for every caller.
- A batched write waits for its batch to be flushed, which is after the batch interval or when the batch reaches its maximum size.
- `ExpectedVersion` and `ExpectedPrecondition` cannot be used with batching.

### Conditional writes

A value in a set can require something of the current state of its key:

- `ExpectedVersion`: the key must have this version, `0` means that it must not exist.
- `ExpectedPrecondition`: the current value must match a [JQF](#jqf-json-query-filter) filter, for example `status = "pending"`. A key that does not exist or has expired never matches, not even with `not present`.

A value can have only one of them. If any key does not match, nothing in the set is written and every key that did not match is reported. They only check the keys being written, for other keys see [transactions](#transactions).

The check and the write are atomic: when anything else is written in between, the keys are read and checked again. Expiry and `within` are evaluated at the time of the check.

### Partial updates

`PatchKVs` changes parts of the current values. Each key has a list of operations, which are applied in order, so each one sees the result of those before it:

- `set`: sets a field or an array element to any JSON value. Missing parents are created, and a parent of another type is replaced.
- `remove`: removes a field or an array element. Nothing happens when it is missing.
- `increment`: adds to a number, the amount can be negative. A missing number is created with the amount, any other type fails, also `null`.

A path is a [JQF](#jqf-json-query-filter) path without fan-out, for example `orders[0].price`. An index can be at most the length of the array, which adds an element. The operations and the paths are not those of JSON Patch (RFC 6902).

All the patches are stored under one version. When an operation does not fit the current value, nothing is written and every key that failed is reported, the same as for a condition that does not match.

- A key that does not exist or has expired starts from `{}`.
- The expiry cannot be changed: an existing key keeps the one it has, and a new key never expires. To change it, write the whole value with a set.
- `ExpectedVersion` and `ExpectedPrecondition` work as in a set, and are checked against the value before the patch.
- A patch that changes nothing still writes a new version.
- Everything outside the changed paths keeps its exact text, including the order of the fields and the digits of the numbers.
- Whole numbers are added exactly and must stay in the range of a signed 64-bit integer, otherwise the increment fails. With a fraction or an exponent they are added as 64-bit floating point numbers, with the usual rounding.
- A path with a field name that the document has more than once fails.
- A [vector](#vectors) that is not changed stays one. A path to a part of it fails.
- The new documents are returned, while a transaction only returns them when asked to. When the time of the write is needed for them and cannot be read, they are left out, although the write is stored.
- The changelog has the new documents as a whole, so a patch saves the read and sending the document from the client, but not storage.
- It is slower than a set without conditions, as it always has to sync and read first. It cannot be batched.
- When the reply of the object storage is lost, the outcome is unknown. Sending the patch again can then apply it twice, unless it has an `ExpectedVersion`.

### Transactions

`TransactKVs` takes a list of checks, a list of writes and a list of patches, and stores all the writes and patches under one version only if every check holds. A key can be written or patched, not both. The patches are those of [partial updates](#partial-updates) without conditions, and are applied after the checks. A check can be about any key, whether or not it is written, and has exactly one condition:

- `ExpectedVersion`: the key must have this version, `0` means that it must not exist.
- `ExpectedPrecondition`: the current value must match a [JQF](#jqf-json-query-filter) filter. A key that does not exist or has expired never matches.
- `MustExist`: the key must exist, with any version and value.

If any check does not hold, nothing is written and every check that failed is reported, with the current version of its key. This is final and is not retried.

All writes to the database share one sequence of versions, and only one changelog can be stored as each version. The checks are evaluated and the patches applied at version N, and the result is stored only if it becomes version N+1. So nothing was written in between, to any key and by any instance. When N+1 is already taken, the keys are read, checked and patched again.

- A key that is only checked is not written: it keeps its version and expiry, and its watches receive nothing.
- Any write to the database can cause a conflict, not only one to the checked keys.
- It is slower than a set without conditions, as it always has to sync and read first.
- Expiring does not use up a version, so a checked key can still expire between the check and the write.
- When the reply of the object storage is lost, the outcome is unknown, as for a set. Sending the transaction again is safe when it checks a version that it also changes.
- Transactions cannot be batched.

### TTL (Time To Live)

Documents can have an expiration time specified in two ways:

- Relative expiration: a number of seconds from the time of writing.
- Absolute expiration: a concrete timestamp, with a precision of seconds.

Object storage time is used as the time reference to ensure consistent expiration behavior across clients.

An expired key is hidden from reads right away, but its data is removed later.

### Watch

Watch allows clients to subscribe to changes affecting:

- All keys.
- Entire keyspaces.
- Specific keys.
- Values matching a [JQF](#jqf-json-query-filter) filter. Deletes have no value, so they never match.

Watches have strict resource-consumption requirements. In particular, stale or long-lived watches can prevent compaction from progressing beyond the versions they still require, slow watchers are dropped.

- A key that expires is sent as a delete to the watches of specific keys, with the version it was last set at. Other watches are not told.
- The changes of all the specific keys being watched are read together, so a poll does not get slower with every watch.
- A watch of specific keys can first receive their current values, read at the version its changes start after, so no change is missed or repeated between them.
- A watch of specific keys can start from a [snapshot](#snapshots), on any instance. It first gets everything that has changed since then as a single result, with the keys that expired in the meantime as deletes. Other watches cannot, their consumers miss the changes made while they are away.
- Every result of a watch of specific keys has a snapshot to continue from. One that was sent nothing regularly gets an empty result with a new snapshot, which never makes its consumer too slow.
- Compaction is not held back by a consumer that is away. Any compaction makes its snapshot too old, unless the snapshot is frozen. The consumer then has to start again from the current values, and treat the watched keys that are not among them as deleted.
- A key that expired around the time of the snapshot can be sent as a delete twice, as server time has a precision of one second, but is never missed.
- A watch is closed after an error when its consumer does not receive a change within the send timeout.
- A watch is closed after an error when its changes cannot be read, instead of going on without them.
- At most two changes wait for a consumer, one that is further behind is dropped.
- A watch has no goroutine of its own. One goroutine polls and sends to every watch, and another closes the ones that time out, so an idle watch only takes memory.
- Changes made by other instances are discovered by polling, every pull interval.

### Snapshots

By default, listing data in multiple parts does not provide snapshot isolation. Changes occurring between requests may affect subsequent results.

A snapshot is a version of the database and the server time it was taken at. Listing from it ensures that all requests observe the same state, on any instance. A watch of specific keys can [start from it](#watch). It is an opaque value, which can be stored or sent as text.

A snapshot becomes too old once a compaction runs after it was taken, as the compaction removes the keys that expired before it. Freeze the snapshot to prevent this.

**Freezing a snapshot**

Prevents compaction from progressing beyond the snapshot. This allows clients to perform long-running scans without losing access to the underlying historical state.

- A freeze is not permanent. It expires when the snapshot has not been frozen again for the expire duration. Freezing it again extends it, reading from it does not.
- A snapshot cannot be frozen while a compaction is running.
- A freeze is held by every instance the snapshot was frozen on. Removing it releases it only on the instance that removes it, the others hold it until it expires.
- All copies of a snapshot share its freeze.

Library users create, freeze and release snapshots themselves. Over HTTP, gRPC and MCP this is a part of listing: the first page takes the snapshot, the continuation token carries it, every page extends the freeze and the last one releases it. A client only has to release the freeze when it stops earlier.

### Write Timestamp

Some applications need to know when a write was actually committed.

The `WriteTimestamp` feature exposes the timestamp associated with the successful commit of the underlying object storage operation.

Unlike client-generated timestamps, this uses object storage time as its reference.

- A write timestamp is requested by placing the object `{"morodb_internal": true, "type": "write_timestamp"}` inside a value. It is replaced by the time of the write, as an RFC3339 string in UTC.
- A write timestamp has a precision of seconds.
- A write timestamp is only resolved inside a field. When it is the whole (top level) value, it is stored as it is.
- The names of the fields that lead to it must not be repeated in their objects, such a write is rejected.

### Write Version

The `WriteVersion` feature places the version of a write, which is the number of its changelog, into the document.

- A write version is requested by placing the object `{"morodb_internal": true, "type": "write_version"}` inside a value. It is replaced by the version of the write, as a number.
- The version is known before the changelog is uploaded, so it is stored in the changelog itself. The time of a write is known only after that, so a write timestamp is resolved by the reads until a compaction stores it.
- A later patch of other fields does not change it, unlike the version of the key.
- It has the same rules for its place in the value as a write timestamp.

### Vectors

A vector is a field that the `cosine` and `euclidean` conditions of [JQF](#jqf-json-query-filter) can search, such as an embedding of a text or a picture.

- A vector is declared by placing the object `{"morodb_internal": true, "type": "vector", "value": [0.12, -0.5, 0.33]}` inside a value. It is replaced by the array, which is what every read returns.
- It has between 1 and 4,096 numbers, which are searched as float32. The document keeps them as they were written.
- A document can have any number of vectors, at any depth, but not inside an array. To search a long text in chunks, each chunk needs its own key.
- The same field can have vectors of different lengths, in the same document or in others. There is no schema.
- A write with an invalid vector is rejected, and so is an object with `"morodb_internal": true` and a type that is not known.

**A document that is read and written back loses its vectors**, as it has only plain arrays. Put the numbers in the object again, or use a [patch](#partial-updates), which keeps the vectors it does not change. A vector can only be changed as a whole.

A search is a condition of a filter, with a limit for the distance to a query vector:

```
status = "active" AND embedding cosine(< 0.3) [0.12, -0.5, 0.33]
```

- It works everywhere a filter does. A list still returns the documents in the order of their keys, and not the closest ones first.
- A field that is missing, a plain array and a vector of another length than the query vector never match.
- [Explain](#jqf-json-query-filter) shows the actual distance, also when it is within the limit, which helps to find a good one. No other response has it.
- Every vector of the field in the keyspace is compared, there is no approximate index. The time grows with their number, and a search keeps about one core busy.
- When no document can match without a vector, a list compares the vectors first and reads only the documents of the ones it found. Otherwise it reads all documents.
- The numbers are also stored as float32 in tables next to the documents, in the changelog, the replay log and the blocks. That adds 4 bytes for each number, without compression.
- The distances are calculated by [sqlite-vec](https://github.com/asg017/sqlite-vec). Instances on ARM and on other processors can differ in the last digits.

### Compression

JSON is particularly well suited to compression due to its repetitive structure.

Compression is applied to documents of at least 1 KiB.

morodb uses MinLZ for documents up to 8 MiB, its maximum block size, and S2 for larger ones.

Compression is a setting, enabled by default.

## JQF (JSON Query Filter)

JQF is a custom query language for filtering documents based on their JSON content.

It is implemented in Go and provides two primary capabilities:

- **Filtering:** Evaluate documents against complex JSON-based conditions.
- **Explanation:** Explain why a document passed or failed a particular filter.

See [`jqf-spec.md`](pkg/jqf/jqf-spec.md) for the full specification.

## Requirements

### Object Storage

morodb requires object storage that provides:

1. **Read-after-write consistency:** Objects must be immediately visible after successful writes. Objects are created and deleted, never updated.
2. **Conditional requests:** Support for `If-Match` and `If-None-Match` is required to coordinate concurrent operations.

### Local Storage

Each client requires local filesystem storage for its replay log, blocks, indexes, and temporary operations.

### Object Storage Compatibility

MinIO has a known inconsistency involving gaps in LIST results, which is currently mitigated by morodb.

During periods of high write activity, MinIO and Silo are preferred over alternatives such as SeaweedFS and RustFS, which have struggled to maintain the required read/write consistency under these conditions.

## Size & Count Limits

| What | Limit |
|---|---|
| Bucket name length | 3 to 50 characters |
| Keyspace length | 1,024 bytes |
| Key length | 10,240 bytes |
| Value size | 16 MiB |
| Total size of the new values of a single set, patch or transaction | 512 MiB |
| Keys in a single get, exist, explain or watch | 10,240 |
| Keys with `ExpectedVersion` or `ExpectedPrecondition` in a single set | 10,240 |
| Keys in a single patch | 10,240 |
| Keys that are checked or patched in a single transaction | 10,240 |
| Operations on a key in a single patch or transaction | 1,024 |
| Parts of the path of an operation, `orders[0].price` has 3 | 100 |
| Numbers in a vector | 4,096 |
| HTTP and gRPC request size | 1 GiB |
| Keys in a single list page (HTTP) | 1,000 by default, `0` for no limit |
| Keys in a single list page (gRPC) | no limit by default |
| MCP request size | 64 MiB |
| Keys in a single list page (MCP) | 100 by default, at most 1,000 |

A set without `ExpectedVersion` and `ExpectedPrecondition` has no limit on the number of keys, only on its total size. With them the current values have to be read first, so the limit for reading keys applies. The same goes for patches and for the checks of a transaction, its writes are only limited by their total size.

An MCP list page also ends once its values reach 1 MiB, as the results end up in the context of a model. A single value bigger than that is still returned.

The bucket name is prefixed with `morodb-` in object storage and must otherwise be a valid S3 bucket name.

## Resource Management

morodb is designed to minimize memory consumption.

## Availability

morodb is currently available in two forms:

- **Go library:** Embedded directly into Go applications.
- **Standalone application:** Exposes database functionality through an HTTP API (with MCP and UI) and a [gRPC API](cmd/client/grpc/morodbv1/morodb.proto).

## Usage & Intended Workload

morodb is not intended to replace traditional databases such as PostgreSQL or MongoDB.

Due to its reliance on object storage for distributed coordination and durable writes, it will not achieve the same performance as a conventional database optimized for low-latency local operations.

Instead, morodb targets a different workload:

**Data that is rarely read or written but is expensive to lose, back up, or maintain.**

It is intended to serve as a reliable datastore for information that:

- Must be persisted in durable object storage.
- Does not require high-throughput transactional workloads.
- Is relatively infrequently accessed or modified.
- Requires minimal operational overhead.
- Would otherwise require considerable effort to back up and maintain.

The goal is to provide a database that combines the durability and operational simplicity of object storage with the convenience of a local document database.