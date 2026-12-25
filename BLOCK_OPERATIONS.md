# Block operations

Everything morodb does against a block, who does it, and the benchmark that measures it.

See [ARCHITECTURE.md](ARCHITECTURE.md#blocks) for what blocks are for.

- [The block](#the-block)
- [Summary](#summary)
- [Read](#read)
- [Exist](#exist)
- [Write](#write)
- [Lifecycle](#lifecycle)
- [What a block format has to support](#what-a-block-format-has-to-support)
- [Benchmarks](#benchmarks)
- [The tree block, a prototype](#the-tree-block-a-prototype)

## The block

A block holds a key range of one keyspace. The files are the same locally and in the object storage:

| File | Content |
|---|---|
| `blocks/<keyspace dir>/<name>.block` | SQLite database with one table |
| `blocks/<keyspace dir>/<name>.blockidx` | Binary Fuse filter (16 bit) of the xxhash of every key, only when the block index setting is on |

```sql
CREATE TABLE kvs
(
    key         TEXT NOT NULL PRIMARY KEY,
    value       BLOB NOT NULL,
    version     INT  NOT NULL,
    compression INT  NOT NULL, -- none, MinLZ or S2, per value
    expires_at  TEXT           -- unix seconds
) WITHOUT ROWID
```

The rest is kept in the changelog metadata and not in the block: keyspace, name, checksums of both files, key count, count of the keys with an expiration, lowest and highest key.

**Published blocks are immutable.** Serving only reads them, on connections opened with `mode=ro`, `immutable=true` and `_query_only=true`. The writes below are done by a compaction, on a private copy in the `compaction` directory which is uploaded under a new name.

The blocks of a keyspace do not overlap, so a key is in at most one block.

## Summary

| Operation | Used by | Access | Code | Benchmark |
|---|---|---|---|---|
| Locate the block of a key | `Get`, `Exist` | memory | [`findKeysLocation`](internal/block/block.go) | `BlockGet`, `Block_Absent` |
| Open | first read of a block | file open | [`loadReadBlock`](internal/block/read.go) | `BlockGet_Cold` |
| Get one key | `GetKVs` | point read | [`ReadBlock.Get`](internal/block/read.go) | `BlockGet`, `BlockGet_Parallel` |
| Get many keys | `GetKVs` | point reads | [`ReadBlock.Get`](internal/block/read.go) | `BlockGet_Many` |
| Scan | `ListKVs` | ordered range read | [`mergeiter`](internal/mergeiter/block.go) | `BlockScan` |
| Exist | `ExistKVs` | point reads, no value | [`ReadBlock.Exist`](internal/block/read.go) | `BlockExist`, `BlockExist_Many` |
| Presence | `ListKeyspaces` | ordered read, no value | [`presenceiter`](internal/presenceiter/block.go) | `BlockPresence` |
| Copy | compaction | whole file | [`prepareBlocks`](internal/maintenance/compaction.go) | `BlockWrite_Copy` |
| Create or open for writing | compaction | file open | [`writeblock.Load`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_Load` |
| Remove expired keys | compaction | full scan, point deletes | [`Block.RemoveExpired`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_RemoveExpired` |
| Merge changes | compaction | point upserts and deletes | [`Block.Add`, `Block.AddAll`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_Merge` |
| Change compression | compaction | full scan, point updates | [`Block.SetCompression`](internal/maintenance/writeblock/compression.go) | `BlockWrite_SetCompression` |
| Read key sizes | compaction | full scan | [`add_current.sql`](internal/maintenance/distributor/add_current.sql) | in `BlockWrite_Distribute` |
| Move keys to another block | compaction | range read, insert and delete | [`Block.MoveFrom`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_Move` |
| Count keys, lowest and highest key | compaction | full scan | [`Block.CountKeys`, `Block.LowHighKeys`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_Inspect` |
| Check if it has changed | compaction | whole file | [`Block.Unchanged`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_Inspect` |
| Vacuum, integrity check, close | compaction | whole file | [`Block.Close`](internal/maintenance/writeblock/writeblock.go) | `BlockWrite_Close` |
| Checksum | compaction, sync | whole file | [`checksum`](internal/checksum/checksum.go) | `BlockWrite_Checksum` |
| Build the index | compaction | full scan of the keys | [`blockidx`](internal/maintenance/blockidx/blockidx.go) | `BlockWrite_BuildIndex` |
| Upload | compaction | whole file | [`uploadBlock`](internal/maintenance/distributor/distributor.go) | in `BlockWrite_Distribute` |
| Download, verify, load the index | sync | whole file | [`Client.Sync`](internal/block/block.go) | `BlockSync` |
| Remove | sync, startup, garbage collection | file remove | [`releaseFiles`](internal/block/block.go) | `BlockSync/remove` |

## Read

Every read first syncs the changelog. The log has the newer changes, so it is asked first, and only the keys it does not know are looked up in the blocks.

### Locate

`Get` and `Exist` find the block of each key in memory, without touching the file:

1. Binary search for the last block of the keyspace whose lowest key is not above the key.
2. Drop the key if it is above the highest key of the block.
3. Drop the key if the filter of the block does not contain it. The filter has rare false positives and no false negatives. Without the block index setting this step is skipped.

The keys left are grouped by block. One block is read directly, several are read concurrently.

### Open

Blocks are opened on the first read and kept in an LRU of `BLOCK_OPEN_ALLOWED` (100 by default) blocks. Opening is `sql.Open`, the pragmas and preparing the statement which gets one key. Concurrent readers of a closed block open it once. An evicted block is closed by its last reader.

SQLite has no page cache of its own here (`_cache_size=0`, `mmap_size=0`), so every page is a read from the file, served by the page cache of the OS when it is there.

### Get

```sql
SELECT key, compression, value, version, expires_at FROM kvs WHERE key = ?            -- one key, prepared once per open block
SELECT key, compression, value, version, expires_at FROM kvs WHERE key IN (?, ?, ...) -- many keys, prepared on every call
```

For each row the value is copied or decompressed, and dropped if it has expired at the server time.

### Scan

Lists a keyspace in key order, merged with the log. Blocks before the start key are skipped, the others are opened one after another.

```sql
SELECT key, compression, value, version, expires_at FROM kvs ORDER BY key
SELECT key, compression, value, version, expires_at FROM kvs WHERE key > ? ORDER BY key -- from a start key, exclusive
```

The rows are streamed. The reader can stop at any row, there is no `LIMIT`. The JQF filter runs on the decompressed value after the block, so a filtered scan reads every row.

## Exist

### Keys

Locates and opens the block like `Get`, then reads the row without its value. The statement is prepared on every call, for one key too:

```sql
SELECT key, version, expires_at FROM kvs WHERE key IN (?, ...)
```

`expires_at` is stored after `value`, so SQLite walks over the overflow pages of a large value to reach it. This is why `Exist` slows down as values grow.

### Presence of a keyspace

`ListKeyspaces` asks if a keyspace still has a live key. The changelog metadata answers it for most keyspaces. The blocks are only read when it cannot, for example when every key of the keyspace has an expiration.

```sql
SELECT key, expires_at FROM kvs ORDER BY key
```

It stops at the first key that has not expired and that the log has not deleted. The worst case, no live key at all, reads every key and checks each one against the log.

## Write

Only a compaction writes, in this order. Steps 1 to 4 run on the blocks of the keyspaces that have changes, that have keys with an expiration, or on all blocks when a setting changes. The other blocks are not touched.

Write connections have no journal and no synchronization to disk (`_journal_mode=OFF`, `_synchronous=OFF`): a failed compaction throws the copy away.

1. **Copy and open.** The local block is copied into the `compaction` directory and opened with a single connection. A keyspace without a block gets a new, empty one.
2. **Remove expired keys.** Walks the keys with an expiration, one `SELECT ... WHERE key > ? AND expires_at IS NOT NULL ORDER BY key LIMIT 1` per key, and deletes the expired ones by key.
3. **Merge changes.** The merge log is attached to the connection of the block.
   - `Add`, for every block: deletes and replaces the keys the block already has, and removes them from the merge log.
   - `AddAll`, for the last block of the keyspace: takes everything left, which are the new keys.
4. **Change compression**, only when the setting changed. Reads one value at a time in key order, compresses or decompresses it and updates it by key. Values below 1 KiB stay uncompressed.
5. **Distribute**, per keyspace, so that every block is about the configured block size:
   1. The key and size of every row is read into a temporary database, which assigns each key to a block in key order.
   2. `MoveFrom` moves the keys that change blocks: insert into the new block, delete from the old one.
6. **Finish**, for every block concurrently:
   1. Count the keys and the keys with an expiration. A block without keys is removed.
   2. Read the lowest and highest key.
   3. Compare the range, the count and the file checksum with the block it was copied from. An unchanged block is only checked for integrity, and the published one is kept.
   4. A changed block gets `VACUUM`, `PRAGMA integrity_check(1)` and is closed.
   5. Rename it to a new unique name and checksum the file.
   6. Build the index from `SELECT key FROM kvs`, then save, checksum and upload it.
   7. Upload the block.

After the new block set is committed to the changelog, the files are moved into the `blocks` directory (except on Windows), so this instance does not download them again.

## Lifecycle

- **Sync** runs before every read and on an interval, and does nothing while the block version is the same. For a new version, every block of the set (the unchanged ones too) is checked to be local with the right checksum, or downloaded and then checked, and its index is loaded into memory. All open blocks are closed. Readers of the previous version finish on it.
- **Local removal.** Files are removed once no block version that is in use refers to them. Files left from an earlier run are removed on startup.
- **Remote removal.** Garbage collection lists `blocks/`, waits 10 minutes and removes the objects no longer referenced. It does not read the blocks.

## What a block format has to support

Taken from the operations above, for comparing SQLite with another format:

| Need | Used by |
|---|---|
| Point read by key, with and without the value | `Get`, `Exist` |
| Ordered iteration from an exclusive start key, stopped at any row | Scan |
| Ordered iteration over keys and expirations without the values | Presence, remove expired, build the index |
| Concurrent readers of one open file | all reads |
| Opening without reading the whole file | first read of a block |
| Detecting corruption, and a checksum that is the same for the same file | sync, unchanged check |
| Compression per value | Get, scan, change compression |

Changing a block in place is **not** a need of the readers. Only the compaction does it, on its own copy, and every step of it can be expressed as one merge of sorted inputs (blocks and merge log) into new files.

## Benchmarks

The benchmarks are in [`internal/block/benchmark_test.go`](internal/block/benchmark_test.go). They need neither Docker nor a network: the fixtures are built by the compaction code itself, and the object storage is in memory.

```bash
go test ./internal/block -run '^$' -bench . -benchmem -timeout 0
```

One group, for example only the reads by key:

```bash
go test ./internal/block -run '^$' -bench 'BlockGet|BlockExist|Block_Absent' -timeout 0
```

- Every fixture has 32 MiB of JSON values before compression, whatever the value size is. `MB/s` is relative to it.
- Reads go through the block client, so they include locating the block. The changelog is not included, except for the empty log cursor of a scan and the log check of the presence.
- Every iteration of a write starts from an untouched copy of the block. Making the copy is not measured, so a run takes longer than its measured time.
- The files are in the page cache of the OS. `BlockGet_Cold` measures opening the block, not reading from a cold disk.
- Uploads and downloads are measured without a network.

### Results

Measured on an Intel Core i7-8700K, Linux, ext4, Go 1.27.5, one run. Treat them as orders of magnitude: the writes ran for only a few iterations and vary by tens of percent between runs, sometimes more.

Reads of one block, per call:

| Value size | Get | Get, compressed | Exist | Exist, compressed | Full scan | Full scan, compressed |
|---|---|---|---|---|---|---|
| 256 B | 21 µs | - | 39 µs | - | 179 ms | - |
| 1 KiB | 53 µs | 24 µs | 40 µs | 18 µs | 151 ms | 80 ms |
| 10 KiB | 92 µs | 49 µs | 78 µs | 37 µs | 30 ms | 40 ms |
| 100 KiB | 338 µs | 213 µs | 330 µs | 143 µs | 20 ms | 25 ms |
| 1 MiB | 2.6 ms | 1.4 ms | 2.3 ms | 1.1 ms | 21 ms | 22 ms |

Other reads, 1 KiB values:

| Operation | Time |
|---|---|
| Get, 12 threads | 7 µs per key |
| Get 100 keys from 1 block / 9 blocks | 3.2 ms / 2.9 ms |
| Exist 100 keys | 0.83 ms |
| Get with opening and closing the block | 241 µs |
| Absent key with the index / without | 1.2 µs / 20 µs |
| Presence, first key live / all expired | 58 µs / 26 ms |
| Sync, same version / local files / download | 0.2 µs / 2.8 ms / 6.4 ms |

Writes, one block with 32 MiB of values, compressed:

| Operation | 1 KiB values (32768 keys) | 100 KiB values (327 keys) |
|---|---|---|
| Copy | 4.4 ms | 3.1 ms |
| Remove expired, 10% of the keys | 187 ms | 9 ms |
| Merge updates of 10% of the keys | 119 ms (median of 12, outliers above 500 ms) | 30 ms |
| Merge deletes of 10% of the keys | 93 ms | 17 ms |
| Merge inserts, 10% new keys | 132 ms | 21 ms |
| Enable compression | 3.5 s | 281 ms |
| Disable compression | 3.3 s | 232 ms |
| Move half of the keys | 228 ms | 81 ms |
| Count keys | 6.9 ms | 0.08 ms |
| Lowest and highest key | 8.1 ms | 0.08 ms |
| Vacuum, integrity check, close | 78 ms | 38 ms |
| Integrity check, close | 13 ms | 7 ms |
| Checksum | 2.6 ms | 1.8 ms |
| Build the index | 19 ms | 0.5 ms |
| Distribute, unchanged | 92 ms | 11 ms |
| Distribute, rewritten as one block | 175 ms | 43 ms |
| Distribute, split into several blocks | 520 ms | 215 ms |

What stands out:

- **`Exist` costs almost as much as `Get` for large values**, although it does not return the value, because of the column order described in [Exist](#keys).
- **Changing the compression is the slowest write by far for small values.** It runs two statements per key, each in its own transaction.
- **The lowest and highest key are read with a full scan.** SQLite only uses the primary key for `MIN` or `MAX` when it is the only one in the query.

## The tree block, a prototype

[`internal/treeblock`](internal/treeblock) is a format that could replace the SQLite file of a block: an immutable B+ tree made for morodb. **morodb does not use it**, only the tests and the benchmarks do. It was built for blocks of about 1 GB, at most 2 MB of cache per open block, and no memory-mapped reads.

`Compact` reads the current blocks and the merge log once, in key order, and writes the new blocks. That one pass replaces the copy, removing expired keys, merging, changing compression, moving keys, counting, the lowest and highest key, the vacuum, the checksum and reading the keys for the index.

Values are stored as they are now, with their own compression, or with [zstd](#compression). Every part of a file has a hash, which is checked on every read from the file.

### The tree

A block is written once, in key order, and then only read by key or by range. So the tree is built bottom up with full pages: no free space, no splits, and no locks to read it.

- **Leaves** are pages of up to 4 KiB, with the prefix the keys share stored once, and an offset for every key for a binary search. An entry has the key, compression, version, expiration, and the value or where it is.
- **Values of 512 bytes or more**, as stored, are apart from the leaves, in the same file (`apartValueSize`).
- **Leaves are next to each other** in runs of 1 MiB, so reading only the keys reads the file in few places.
- **Inner pages** hold the shortest key that tells two pages apart. The root is always in memory.
- **The cache** has a fixed number of pages. Finding a page takes no lock and no allocation, and the memory of a page is reused. A leaf never replaces an inner page, which leads to a few hundred leaves. A scan does not use the cache, so it does not replace the pages that are read by key.
- **The filter** is a binary fuse filter of 8 bits, in the same file. It tells that a key is not in the block without reading a page, and is wrong for one of 256 such keys, which are then searched. It is loaded once a key is not found, so a block whose keys are always found does not pay for it.
- **The memory limit** of 1.75 MB is shared: the filter takes its size (1.13 bytes per key), a [dictionary](#compression) 128 KB, the pages get the rest. When less than 256 KB would be left for the pages, at about 1.4 million keys, the filter is not used.

### Tests

- **Unit tests** in [`internal/treeblock`](internal/treeblock) for every part: pages, records, file, cache, filter, writer, reader, iterator and compaction, with every error they return. They cover about 96% of the code.
- **`checkTree`** walks a written file without the reader, and checks everything the reader relies on: the order of the keys, the separators, the levels, and that every byte of the file belongs to exactly one part.
- **Damaged files:** every bit of a page, bytes of every part of a block, a disk without space at every part of the file. A read fails or returns the right value, it never hides a key.
- **Model tests** (`TestModel`, `TestCompact_Random`) compare random reads from a few goroutines, and many rounds of random compactions, with a map.
- [`TestTreeBlock_MatchesSQLite`](internal/block/treeblock_test.go) runs the same random changes through the SQLite compaction and `Compact`, and requires the same blocks, split at the same keys, with the same results for every read.

The normal tests run a fixed number of seeds. The fuzz tests continue from there for as long as they are given, for example:

```bash
go test ./internal/treeblock -run '^$' -fuzz '^FuzzModel$' -fuzztime 10m -fuzzminimizetime 20x
```

| Fuzz test | What it does |
|---|---|
| `FuzzModel` | Blocks of random shapes and cache sizes, read by a few goroutines |
| `FuzzTree_Contents` | Any keys and values, every kind of read compared with them |
| `FuzzTree_Corruption` | Any bytes changed or cut off: an error or the right value |
| `FuzzTree_ValidHashes` | The same with the hashes fixed, as a broken writer would: no panic, no endless read |
| `FuzzTree_Page` | Any bytes as a page |
| `FuzzTreeBlock_MatchesSQLite` in `internal/block` | Random compactions compared with SQLite |

**Run the tests with `-race` too, more than once.** The page cache has no locks, and the race detector found a page that could be used while it was still being read, which all other tests and millions of fuzzed inputs had passed.

Without `-fuzzminimizetime 20x` the fuzzer spends most of its time on making its inputs smaller.

### Compared with SQLite

Blocks of 1 GB with values that are not compressed, each block with **at most 2 MB of cache in total**, on the same machine as above, the files in the page cache of the OS. The median of three rounds, every measurement in a process of its own. "No cache" is SQLite as morodb opens it now (`_cache_size=0`).

- **The 2 MB of SQLite** belong to a connection, so they were split: at most 12 connections with 170 KB each. It was the best way for SQLite: one connection with 2 MB, or a cache shared by all of them, was up to 10% faster on one thread, and 2 to 3 times slower on 12. For the compaction, which has one connection, it is 2 MB.
- **CPU** is of all threads, for one operation. **Allocations** are the ones of Go, SQLite has more in C. **RAM** is all memory of the process besides mapped files, above what it had before opening the block, so it includes C, the values being read and garbage. Kept is after a garbage collection, with the block still open.
- The compaction changes 10% of the keys, with all files in memory, as the disk was slower than both formats. For 1 KB it is a block of 256 MB. Building the index filter is not included for either.
- The index filter, which morodb asks before it opens a block, is not used by either.

| Operation | Value size | Time: no cache, 2 MB, tree | CPU: 2 MB, tree | Allocations: 2 MB, tree | Allocated: 2 MB, tree | Peak RAM: 2 MB, tree | RAM kept: 2 MB, tree |
|---|---|---|---|---|---|---|---|
| Get | 1 KB | 48.0 µs, 38.8 µs, **3.45 µs** | 50.5 µs, 4.11 µs | 31, 2 | 3 KB, 1 KB | 7 MB, 6 MB | 3 MB, 2 MB |
| Get | 100 KB | 468 µs, 416 µs, **30.2 µs** | 552 µs, 60.0 µs | 32, 2 | 210 KB, 104 KB | 6 MB, 6 MB | 3 MB, 1 MB |
| Get | 1 MB | 4.62 ms, 3.67 ms, **273 µs** | 4.37 ms, 593 µs | 40, 3 | 2 MB, 1 MB | 20 MB, 7 MB | 14 MB, 1 MB |
| Get | 10 MB | 37.3 ms, 27.0 ms, **2.45 ms** | 29.9 ms, 3.18 ms | 88, 7 | 20 MB, 10 MB | 142 MB, 41 MB | 101 MB, 1 MB |
| Get | 16 MB | 52.6 ms, 39.5 ms, **4.03 ms** | 43.7 ms, 4.83 ms | 115, 10 | 32 MB, 16 MB | 226 MB, 49 MB | 146 MB, 1 MB |
| Get, 12 threads | 1 KB | 39.0 µs, 15.7 µs, **700 ns** | 157 µs, 6.99 µs | 31, 2 | 3 KB, 1 KB | 11 MB, 12 MB | 7 MB, 2 MB |
| Get, 12 threads | 100 KB | 306 µs, 120 µs, **19.5 µs** | 1.02 ms, 98.0 µs | 32, 2 | 210 KB, 104 KB | 22 MB, 11 MB | 11 MB, 2 MB |
| Get, 12 threads | 1 MB | 2.43 ms, 1.29 ms, **138 µs** | 13.1 ms, 1.29 ms | 37, 2 | 2 MB, 1 MB | 94 MB, 73 MB | 55 MB, 3 MB |
| Get, 12 threads | 10 MB | 17.3 ms, 11.5 ms, **1.83 ms** | 123 ms, 19.0 ms | 68, 6 | 20 MB, 10 MB | 561 MB, 454 MB | 258 MB, 3 MB |
| Get, 12 threads | 16 MB | 24.8 ms, 16.9 ms, **2.89 ms** | 178 ms, 30.4 ms | 84, 8 | 32 MB, 16 MB | 929 MB, 660 MB | 438 MB, 3 MB |
| Get 10 keys | 1 KB | 381 µs, 309 µs, **34.2 µs** | 361 µs, 40.6 µs | 116, 13 | 25 KB, 11 KB | 7 MB, 6 MB | 3 MB, 2 MB |
| Get 10 keys | 100 KB | 4.70 ms, 4.16 ms, **303 µs** | 5.28 ms, 622 µs | 124, 14 | 2 MB, 1 MB | 7 MB, 8 MB | 3 MB, 2 MB |
| Get 10 keys | 1 MB | 41.1 ms, 37.2 ms, **2.63 ms** | 42.5 ms, 4.31 ms | 192, 18 | 20 MB, 10 MB | 37 MB, 25 MB | 10 MB, 1 MB |
| Get 10 keys | 10 MB | 315 ms, 293 ms, **27.0 ms** | 315 ms, 32.6 ms | 713, 68 | 201 MB, 100 MB | 303 MB, 162 MB | 65 MB, 1 MB |
| Get 10 keys | 16 MB | 486 ms, 444 ms, **43.4 ms** | 476 ms, 50.2 ms | 1018, 101 | 321 MB, 160 MB | 467 MB, 258 MB | 98 MB, 1 MB |
| Exist | 1 KB | 43.5 µs, 38.0 µs, **1.97 µs** | 48.3 µs, 2.07 µs | 26, 1 | 1 KB, 36 B | 6 MB, 6 MB | 3 MB, 2 MB |
| Exist | 100 KB | 415 µs, 370 µs, **375 ns** | 400 µs, 402 ns | 27, 1 | 2 KB, 33 B | 5 MB, 5 MB | 2 MB, 1 MB |
| Exist | 1 MB | 3.40 ms, 3.03 ms, **314 ns** | 3.17 ms, 333 ns | 32, 1 | 7 KB, 33 B | 4 MB, 6 MB | 2 MB, 1 MB |
| Exist | 10 MB | 26.1 ms, 23.8 ms, **224 ns** | 24.9 ms, 239 ns | 75, 1 | 47 KB, 32 B | 13 MB, 6 MB | 11 MB, 1 MB |
| Exist | 16 MB | 36.7 ms, 33.8 ms, **215 ns** | 35.2 ms, 230 ns | 94, 1 | 66 KB, 32 B | 19 MB, 6 MB | 17 MB, 1 MB |
| Absent | 1 KB | 41.0 µs, 35.1 µs, **116 ns** | 45.4 µs, 142 ns | 23, 1 | 1 KB, 64 B | 6 MB, 8 MB | 3 MB, 1 MB |
| Absent | 100 KB | 387 µs, 352 µs, **106 ns** | 380 µs, 139 ns | 24, 1 | 2 KB, 64 B | 5 MB, 5 MB | 2 MB, 1 MB |
| Absent | 1 MB | 3.07 ms, 2.82 ms, **94.0 ns** | 2.96 ms, 112 ns | 29, 1 | 7 KB, 64 B | 5 MB, 5 MB | 3 MB, 1 MB |
| Absent | 10 MB | 22.8 ms, 21.1 ms, **89.0 ns** | 22.0 ms, 106 ns | 66, 1 | 42 KB, 64 B | 13 MB, 6 MB | 11 MB, 1 MB |
| Absent | 16 MB | 31.9 ms, 29.5 ms, **89.0 ns** | 30.9 ms, 106 ns | 83, 1 | 58 KB, 64 B | 19 MB, 5 MB | 17 MB, 1 MB |
| Scan of the keys | 1 KB | 862 ms, 857 ms, **239 ms** | 957 ms, 257 ms | 6293302, 1049077 | 114 MB, 17 MB | 5 MB, 4 MB | 2 MB, 1 MB |
| Scan of the keys | 100 KB | 8.54 ms, 8.49 ms, **2.44 ms** | 9.43 ms, 2.64 ms | 62948, 10496 | 1 MB, 293 KB | 5 MB, 4 MB | 2 MB, 1 MB |
| Scan of the keys | 1 MB | 842 µs, 825 µs, **243 µs** | 913 µs, 262 µs | 6164, 1028 | 115 KB, 45 KB | 7 MB, 6 MB | 2 MB, 1 MB |
| Scan of the keys | 10 MB | 107 µs, 87.1 µs, **23.5 µs** | 107 µs, 24.6 µs | 630, 102 | 12 KB, 2 KB | 7 MB, 6 MB | 3 MB, 1 MB |
| Scan of the keys | 16 MB | 69.3 µs, 58.9 µs, **14.9 µs** | 72.9 µs, 15.7 µs | 402, 64 | 8 KB, 1 KB | 7 MB, 6 MB | 3 MB, 2 MB |
| Scan | 1 KB | 4.05 s, 3.02 s, **892 ms** | 4.29 s, 1.44 s | 9443547, 2099008 | 2.1 GB, 1.0 GB | 6 MB, 7 MB | 2 MB, 1 MB |
| Scan | 100 KB | 744 ms, 718 ms, **339 ms** | 1.43 s, 660 ms | 96003, 21735 | 2.1 GB, 1.0 GB | 6 MB, 6 MB | 2 MB, 1 MB |
| Scan | 1 MB | 695 ms, 672 ms, **277 ms** | 1.40 s, 547 ms | 10758, 2682 | 2.0 GB, 1.0 GB | 10 MB, 8 MB | 3 MB, 1 MB |
| Scan | 10 MB | 608 ms, 595 ms, **258 ms** | 761 ms, 348 ms | 2252, 744 | 2.0 GB, 1.0 GB | 90 MB, 62 MB | 11 MB, 1 MB |
| Scan | 16 MB | 659 ms, 624 ms, **288 ms** | 816 ms, 372 ms | 1970, 727 | 2.0 GB, 1.0 GB | 130 MB, 66 MB | 17 MB, 1 MB |
| Open, get, close | 1 KB | 196 µs, 188 µs, **16.0 µs** | 229 µs, 21.9 µs | 182, 17 | 11 KB, 13 KB | 8 MB, 29 MB | 5 MB, 11 MB |
| Open, get, close | 100 KB | 617 µs, 615 µs, **44.3 µs** | 777 µs, 87.5 µs | 184, 15 | 218 KB, 116 KB | 8 MB, 6 MB | 6 MB, 2 MB |
| Open, get, close | 1 MB | 4.16 ms, 3.83 ms, **304 µs** | 4.45 ms, 640 µs | 194, 16 | 2 MB, 1 MB | 18 MB, 8 MB | 15 MB, 1 MB |
| Open, get, close | 10 MB | 30.7 ms, 28.2 ms, **2.50 ms** | 31.3 ms, 3.19 ms | 247, 17 | 20 MB, 10 MB | 145 MB, 39 MB | 104 MB, 1 MB |
| Open, get, close | 16 MB | 44.0 ms, 40.1 ms, **4.41 ms** | 44.2 ms, 5.33 ms | 273, 21 | 32 MB, 16 MB | 229 MB, 65 MB | 164 MB, 1 MB |
| Open and get, nothing in the page cache | 1 KB | 10.3 ms, 10.1 ms, **2.18 ms** | 1.05 ms, 203 µs | 203, 22 | 31 KB, 18 KB | 4 MB, 7 MB | 2 MB, 2 MB |
| Open and get, nothing in the page cache | 100 KB | 30.8 ms, 30.5 ms, **1.97 ms** | 3.42 ms, 279 µs | 247, 19 | 277 KB, 120 KB | 5 MB, 4 MB | 2 MB, 1 MB |
| Open and get, nothing in the page cache | 1 MB | 49.7 ms, 49.6 ms, **4.66 ms** | 9.45 ms, 1.12 ms | 292, 26 | 2 MB, 1 MB | 16 MB, 5 MB | 11 MB, 1 MB |
| Open and get, nothing in the page cache | 10 MB | 207 ms, 206 ms, **35.4 ms** | 57.4 ms, 8.20 ms | 611, 84 | 20 MB, 10 MB | 73 MB, 32 MB | 45 MB, 1 MB |
| Open and get, nothing in the page cache | 16 MB | 265 ms, 265 ms, **43.5 ms** | 73.9 ms, 10.1 ms | 734, 100 | 33 MB, 16 MB | 111 MB, 46 MB | 82 MB, 1 MB |
| Compaction | 1 KB | 5.32 s, 4.82 s, **322 ms** | 5.01 s, 336 ms | 10416, 390145 | 9 MB, 52 MB | 18 MB, 41 MB | 9 MB, 1 MB |
| Compaction | 100 KB | 3.43 s, 3.40 s, **772 ms** | 3.52 s, 805 ms | 7569, 17428 | 6 MB, 99 MB | 12 MB, 87 MB | 5 MB, 1 MB |
| Compaction | 1 MB | 3.34 s, 3.37 s, **766 ms** | 3.51 s, 798 ms | 7517, 3335 | 6 MB, 95 MB | 10 MB, 90 MB | 2 MB, 0 MB |
| Compaction | 10 MB | 3.29 s, 3.32 s, **886 ms** | 3.47 s, 933 ms | 7426, 2169 | 6 MB, 102 MB | 44 MB, 129 MB | 11 MB, 38 MB |
| Compaction | 16 MB | 3.58 s, 3.52 s, **922 ms** | 3.65 s, 974 ms | 7817, 2178 | 7 MB, 114 MB | 59 MB, 113 MB | 1 MB, 16 MB |

- **Finding a key is slow in SQLite for large values, even an absent one.** The table is an index with the values in it, and the binary search loads every row it compares as a whole, with all overflow pages (`sqlite3BtreeIndexMoveto`). `version` and `expires_at` are also stored after the value. In the tree a value is apart, so its size does not matter.
- **Values of about 1000 to 3500 bytes, as stored, waste space in SQLite.** The table is `WITHOUT ROWID`, so a row which is larger than a quarter of a page gets an overflow page of 4 KB for itself. The block with 1 GB of 1 KB values has 4.8 GB, the tree 1.09 GB. With 900 bytes SQLite needs 1.14 times the size of the values, and 1.15 times with 4000 bytes.
- **SQLite needs less memory during a compaction**, as it copies the changes without passing them through Go.
- **SQLite keeps more memory after large values**, as the C allocator does not return it.

The benchmarks in the repository compare both on 32 MiB of values, SQLite without a cache:

```bash
go test ./internal/block -run '^$' -bench Format -benchmem -timeout 0
```

### Compression

`CompactOptions.Compression` selects how the values of a tree block are stored:

| Setting | In the benchmark | What it does |
|---|---|---|
| `CompressionMinLZ` | `minlz` | What morodb does now: MinLZ from 1 KB, S2 above 8 MB |
| `CompressionS2` | `s2` | S2 from 1 KB |
| `CompressionZstd` | `zstd-key` | Every value on its own, from 256 bytes |
| `CompressionZstdDictionary` | `zstd-block` | Every value on its own from 64 bytes, up to 16 KB with a dictionary of the block, larger ones without |

`CompressionKeep` and `CompressionNone` keep the values as they are and decompress them.

**The dictionary** holds what the values have in common, such as field names, once per block. A value can still be read without any other.

- It has up to 16 KiB and is built from up to 1.6 MB of values from all over the current blocks and the merge log. All blocks written by one compaction get the same one.
- A later compaction keeps the dictionary it finds, so the values that did not change are copied as they are. `NewDictionary` builds a new one, for when the data has changed. **Nothing decides yet when to do that.**
- There is none when the values are too few or have too little in common.
- It is loaded with the first value that needs it, has a hash, and 128 KB of the 1.75 MB of the block are reserved for it and its decoder. The decoder for values without a dictionary is shared by all blocks, and is not part of that limit. It held up to about 2.4 MB here, after reading values of 16 MB on 12 threads.

Results on 32 MiB of values, the median of 3 runs, on an i7-8700K with the files in memory. Build compresses everything, rebuild is a compaction that finds the values compressed the same way already.

Documents, JSON with many fields which are the same in every value:

| Value size | | Size | Get | CPU of a get | Get, 12 threads | Memory, allocations | Scan | Build | Rebuild | Build, peak heap |
|---|---|---|---|---|---|---|---|---|---|---|
| 128B | `none` | 107.6% | 2.34 µs | 2.52 µs | 0.36 µs | 0.2 KB, 2 | 250 MB/s | 105 MB/s | 394 MB/s | 56 MB |
| 128B | `minlz` | 107.6% | 2.30 µs | 2.47 µs | 0.35 µs | 0.2 KB, 2 | 242 MB/s | 102 MB/s | 384 MB/s | 56 MB |
| 128B | `s2` | 107.6% | 2.31 µs | 2.48 µs | 0.35 µs | 0.2 KB, 2 | 251 MB/s | 102 MB/s | 392 MB/s | 55 MB |
| 128B | `zstd-key` | 107.6% | 2.33 µs | 2.51 µs | 0.36 µs | 0.2 KB, 2 | 246 MB/s | 103 MB/s | 387 MB/s | 56 MB |
| 128B | `zstd-block` | 43.0% | 2.67 µs | 2.86 µs | 0.48 µs | 0.3 KB, 2 | 134 MB/s | 32 MB/s | 489 MB/s | 59 MB |
| 512B | `none` | 103.6% | 2.03 µs | 2.12 µs | 0.30 µs | 0.6 KB, 2 | 798 MB/s | 301 MB/s | 872 MB/s | 36 MB |
| 512B | `minlz` | 103.6% | 1.99 µs | 2.12 µs | 0.30 µs | 0.6 KB, 2 | 800 MB/s | 299 MB/s | 837 MB/s | 35 MB |
| 512B | `s2` | 103.6% | 2.04 µs | 2.14 µs | 0.31 µs | 0.6 KB, 2 | 816 MB/s | 302 MB/s | 856 MB/s | 34 MB |
| 512B | `zstd-key` | 70.4% | 5.14 µs | 5.39 µs | 0.81 µs | 0.7 KB, 2 | 149 MB/s | 50 MB/s | 1083 MB/s | 32 MB |
| 512B | `zstd-block` | 26.9% | 3.01 µs | 3.14 µs | 0.52 µs | 0.7 KB, 2 | 354 MB/s | 49 MB/s | 1594 MB/s | 57 MB |
| 1KB | `none` | 101.8% | 1.67 µs | 1.78 µs | 0.26 µs | 1.1 KB, 2 | 1284 MB/s | 463 MB/s | 1180 MB/s | 43 MB |
| 1KB | `minlz` | 59.9% | 2.49 µs | 2.66 µs | 0.47 µs | 1.1 KB, 3 | 713 MB/s | 275 MB/s | 1495 MB/s | 40 MB |
| 1KB | `s2` | 59.7% | 2.51 µs | 2.68 µs | 0.48 µs | 1.1 KB, 3 | 689 MB/s | 267 MB/s | 1519 MB/s | 40 MB |
| 1KB | `zstd-key` | 45.0% | 5.55 µs | 5.85 µs | 0.82 µs | 1.3 KB, 2 | 261 MB/s | 80 MB/s | 1834 MB/s | 43 MB |
| 1KB | `zstd-block` | 21.2% | 3.56 µs | 3.79 µs | 0.57 µs | 1.2 KB, 2 | 512 MB/s | 64 MB/s | 2652 MB/s | 51 MB |
| 10KB | `none` | 100.2% | 3.92 µs | 4.44 µs | 1.03 µs | 10.1 KB, 2 | 3035 MB/s | 911 MB/s | 1696 MB/s | 38 MB |
| 10KB | `minlz` | 23.4% | 6.99 µs | 7.61 µs | 1.07 µs | 10.1 KB, 3 | 1844 MB/s | 601 MB/s | 6113 MB/s | 38 MB |
| 10KB | `s2` | 25.0% | 6.85 µs | 7.49 µs | 1.06 µs | 10.1 KB, 3 | 1852 MB/s | 617 MB/s | 5779 MB/s | 38 MB |
| 10KB | `zstd-key` | 16.0% | 12 µs | 12 µs | 1.68 µs | 10.7 KB, 2 | 1054 MB/s | 249 MB/s | 8237 MB/s | 34 MB |
| 10KB | `zstd-block` | 12.3% | 10 µs | 11 µs | 1.49 µs | 10.7 KB, 2 | 1145 MB/s | 99 MB/s | 9417 MB/s | 44 MB |
| 100KB | `none` | 100.0% | 25 µs | 30 µs | 9.79 µs | 104.1 KB, 2 | 3552 MB/s | 1234 MB/s | 1914 MB/s | 33 MB |
| 100KB | `minlz` | 17.8% | 45 µs | 50 µs | 8.24 µs | 104.2 KB, 3 | 2411 MB/s | 804 MB/s | 9651 MB/s | 33 MB |
| 100KB | `s2` | 19.0% | 46 µs | 52 µs | 8.67 µs | 104.2 KB, 3 | 2235 MB/s | 816 MB/s | 9168 MB/s | 33 MB |
| 100KB | `zstd-key` | 11.7% | 66 µs | 72 µs | 11 µs | 104.2 KB, 2 | 1654 MB/s | 388 MB/s | 14856 MB/s | 36 MB |
| 100KB | `zstd-block` | 11.7% | 64 µs | 70 µs | 11 µs | 104.1 KB, 2 | 1634 MB/s | 370 MB/s | 9341 MB/s | 37 MB |
| 1MB | `none` | 100.0% | 232 µs | 283 µs | 134 µs | 1024.1 KB, 2 | 4645 MB/s | 1185 MB/s | 1920 MB/s | 38 MB |
| 1MB | `minlz` | 16.2% | 447 µs | 522 µs | 129 µs | 1027.1 KB, 3 | 2520 MB/s | 669 MB/s | 10994 MB/s | 39 MB |
| 1MB | `s2` | 18.1% | 513 µs | 583 µs | 133 µs | 1028.4 KB, 3 | 2209 MB/s | 714 MB/s | 10031 MB/s | 38 MB |
| 1MB | `zstd-key` | 11.3% | 596 µs | 667 µs | 138 µs | 1036.6 KB, 2 | 1893 MB/s | 347 MB/s | 15704 MB/s | 73 MB |
| 1MB | `zstd-block` | 11.3% | 589 µs | 656 µs | 138 µs | 1034.7 KB, 2 | 1861 MB/s | 348 MB/s | 14460 MB/s | 73 MB |
| 10MB | `none` | 100.0% | 2.69 ms | 3.15 ms | 1.71 ms | 10240.1 KB, 2 | 3559 MB/s | 883 MB/s | 1517 MB/s | 60 MB |
| 10MB | `minlz` | 18.0% | 5.81 ms | 7.36 ms | 1.96 ms | 10344.0 KB, 4 | 2139 MB/s | 610 MB/s | 9076 MB/s | 80 MB |
| 10MB | `s2` | 18.0% | 5.92 ms | 7.67 ms | 2.14 ms | 10446.8 KB, 4 | 2140 MB/s | 594 MB/s | 9387 MB/s | 80 MB |
| 10MB | `zstd-key` | 11.2% | 6.62 ms | 7.30 ms | 2.13 ms | 10394.4 KB, 4 | 1843 MB/s | 349 MB/s | 14363 MB/s | 82 MB |
| 10MB | `zstd-block` | 11.2% | 6.95 ms | 7.75 ms | 2.10 ms | 10333.9 KB, 4 | 1896 MB/s | 350 MB/s | 13167 MB/s | 94 MB |

Items, JSON with few fields and a random identifier of 16 characters each:

| Value size | | Size | Get | CPU of a get | Get, 12 threads | Memory, allocations | Scan | Build | Rebuild | Build, peak heap |
|---|---|---|---|---|---|---|---|---|---|---|
| 128B | `none` | 107.6% | 2.32 µs | 2.52 µs | 0.35 µs | 0.2 KB, 2 | 241 MB/s | 104 MB/s | 401 MB/s | 55 MB |
| 128B | `minlz` | 107.6% | 2.30 µs | 2.47 µs | 0.35 µs | 0.2 KB, 2 | 245 MB/s | 103 MB/s | 383 MB/s | 56 MB |
| 128B | `s2` | 107.6% | 2.35 µs | 2.54 µs | 0.36 µs | 0.2 KB, 2 | 241 MB/s | 101 MB/s | 390 MB/s | 55 MB |
| 128B | `zstd-key` | 107.6% | 2.32 µs | 2.48 µs | 0.36 µs | 0.2 KB, 2 | 251 MB/s | 104 MB/s | 386 MB/s | 56 MB |
| 128B | `zstd-block` | 50.2% | 2.78 µs | 2.96 µs | 0.49 µs | 0.3 KB, 2 | 124 MB/s | 30 MB/s | 487 MB/s | 74 MB |
| 512B | `none` | 103.6% | 2.01 µs | 2.11 µs | 0.31 µs | 0.6 KB, 2 | 782 MB/s | 299 MB/s | 868 MB/s | 38 MB |
| 512B | `minlz` | 103.6% | 2.05 µs | 2.15 µs | 0.31 µs | 0.6 KB, 2 | 794 MB/s | 295 MB/s | 847 MB/s | 37 MB |
| 512B | `s2` | 103.6% | 2.03 µs | 2.12 µs | 0.31 µs | 0.6 KB, 2 | 807 MB/s | 296 MB/s | 851 MB/s | 36 MB |
| 512B | `zstd-key` | 44.4% | 4.60 µs | 4.80 µs | 0.73 µs | 0.7 KB, 2 | 170 MB/s | 58 MB/s | 1341 MB/s | 32 MB |
| 512B | `zstd-block` | 28.9% | 3.23 µs | 3.36 µs | 0.54 µs | 0.7 KB, 2 | 298 MB/s | 45 MB/s | 1567 MB/s | 68 MB |
| 1KB | `none` | 101.8% | 1.70 µs | 1.81 µs | 0.26 µs | 1.1 KB, 2 | 1325 MB/s | 478 MB/s | 1177 MB/s | 44 MB |
| 1KB | `minlz` | 50.8% | 3.40 µs | 3.56 µs | 0.55 µs | 1.1 KB, 3 | 665 MB/s | 282 MB/s | 1658 MB/s | 42 MB |
| 1KB | `s2` | 54.5% | 2.60 µs | 2.77 µs | 0.47 µs | 1.1 KB, 3 | 692 MB/s | 273 MB/s | 1574 MB/s | 40 MB |
| 1KB | `zstd-key` | 34.7% | 5.61 µs | 5.88 µs | 0.83 µs | 1.3 KB, 2 | 251 MB/s | 85 MB/s | 2114 MB/s | 43 MB |
| 1KB | `zstd-block` | 26.2% | 4.10 µs | 4.30 µs | 0.62 µs | 1.2 KB, 2 | 412 MB/s | 53 MB/s | 2397 MB/s | 78 MB |
| 10KB | `none` | 100.2% | 3.89 µs | 4.39 µs | 1.05 µs | 10.1 KB, 2 | 2964 MB/s | 900 MB/s | 1692 MB/s | 38 MB |
| 10KB | `minlz` | 41.5% | 9.17 µs | 9.81 µs | 1.26 µs | 10.1 KB, 3 | 1357 MB/s | 495 MB/s | 3797 MB/s | 38 MB |
| 10KB | `s2` | 44.8% | 8.84 µs | 9.46 µs | 1.23 µs | 10.1 KB, 3 | 1441 MB/s | 485 MB/s | 3550 MB/s | 38 MB |
| 10KB | `zstd-key` | 23.8% | 16 µs | 16 µs | 2.21 µs | 10.7 KB, 2 | 746 MB/s | 185 MB/s | 6044 MB/s | 34 MB |
| 10KB | `zstd-block` | 23.1% | 13 µs | 13 µs | 1.85 µs | 10.7 KB, 2 | 949 MB/s | 64 MB/s | 6051 MB/s | 70 MB |
| 100KB | `none` | 100.0% | 25 µs | 30 µs | 9.87 µs | 104.1 KB, 2 | 3547 MB/s | 1205 MB/s | 1914 MB/s | 33 MB |
| 100KB | `minlz` | 39.0% | 61 µs | 66 µs | 10 µs | 104.2 KB, 3 | 1776 MB/s | 607 MB/s | 4472 MB/s | 33 MB |
| 100KB | `s2` | 40.6% | 55 µs | 60 µs | 9.68 µs | 104.3 KB, 3 | 1955 MB/s | 601 MB/s | 4293 MB/s | 33 MB |
| 100KB | `zstd-key` | 23.4% | 92 µs | 99 µs | 15 µs | 104.4 KB, 2 | 1202 MB/s | 190 MB/s | 7105 MB/s | 32 MB |
| 100KB | `zstd-block` | 23.4% | 93 µs | 99 µs | 15 µs | 104.2 KB, 2 | 1193 MB/s | 187 MB/s | 6458 MB/s | 33 MB |
| 1MB | `none` | 100.0% | 235 µs | 285 µs | 137 µs | 1024.1 KB, 2 | 4718 MB/s | 1152 MB/s | 1916 MB/s | 38 MB |
| 1MB | `minlz` | 38.1% | 607 µs | 686 µs | 163 µs | 1028.5 KB, 3 | 1895 MB/s | 515 MB/s | 4788 MB/s | 39 MB |
| 1MB | `s2` | 40.2% | 565 µs | 636 µs | 150 µs | 1035.0 KB, 3 | 2069 MB/s | 553 MB/s | 4686 MB/s | 38 MB |
| 1MB | `zstd-key` | 23.6% | 860 µs | 926 µs | 184 µs | 1041.2 KB, 2 | 1319 MB/s | 196 MB/s | 7762 MB/s | 37 MB |
| 1MB | `zstd-block` | 23.6% | 872 µs | 940 µs | 182 µs | 1039.7 KB, 2 | 1242 MB/s | 192 MB/s | 7455 MB/s | 45 MB |
| 10MB | `none` | 100.0% | 2.74 ms | 3.22 ms | 1.71 ms | 10240.1 KB, 2 | 3310 MB/s | 831 MB/s | 1515 MB/s | 70 MB |
| 10MB | `minlz` | 40.2% | 6.11 ms | 7.39 ms | 2.43 ms | 10858.6 KB, 4 | 1956 MB/s | 493 MB/s | 4222 MB/s | 80 MB |
| 10MB | `s2` | 40.2% | 6.46 ms | 8.05 ms | 2.52 ms | 10674.7 KB, 4 | 1958 MB/s | 494 MB/s | 4253 MB/s | 80 MB |
| 10MB | `zstd-key` | 23.7% | 9.42 ms | 10.29 ms | 2.22 ms | 10520.1 KB, 4 | 1253 MB/s | 211 MB/s | 6781 MB/s | 61 MB |
| 10MB | `zstd-block` | 23.7% | 9.51 ms | 10.21 ms | 2.25 ms | 10438.3 KB, 4 | 1223 MB/s | 214 MB/s | 6549 MB/s | 58 MB |

```bash
go test ./internal/block -run '^$' -bench BenchmarkCompression -benchtime 100ms -timeout 0
```

- **Up to 1 KB the dictionary is better than zstd per key in both size and read speed.** Below 1 KB MinLZ and S2 are not used at all, as now.
- **At 10 KB it still helps when the values share a lot** (12.3% instead of 16.0%), and hardly when they do not (23.1% instead of 23.8%).
- **From 100 KB both are the same**, as the dictionary is not used. They take 60 to 70% of the size of MinLZ, and a get takes up to 1.5 times as long.
- **Building is the price:** from 1 KB zstd takes 1.5 to 3.5 times as long as MinLZ, with a dictionary 4 to 8 times at 1 and 10 KB. A rebuild is about as fast as with MinLZ or faster, as only the changes are compressed.
- **The values are generated**, and the dictionary fits them well. With the package descriptions of Debian, about 1 KB each, the values took 64% with MinLZ, 48% with zstd and 31% with a dictionary. With Go source code cut into 1 KB they took 47%, 38% and 26%.

#### Values above 8 MB

MinLZ has a limit of 8 MB, so morodb uses S2 for larger values. The codecs alone on a value of 16 MB, the size after compression, the time to decompress and to compress on one thread:

| Data | S2 | zstd | zstd with a dictionary | MinLZ in two pieces |
|---|---|---|---|---|
| Items | 40.2%, 6.9 ms, 21 ms | 23.7%, 12.6 ms, 66 ms | 23.7%, 12.4 ms, 70 ms | 38.1%, 7.9 ms, 25 ms |
| Documents | 18.0%, 6.9 ms, 15 ms | 11.3%, 8.3 ms, 36 ms | 11.3%, 8.3 ms, 37 ms | 15.9%, 5.9 ms, 18 ms |
| Go source code | 18.6%, 8.3 ms, 19 ms | 12.0%, 9.5 ms, 39 ms | 12.0%, 9.4 ms, 39 ms | 16.8%, 7.5 ms, 21 ms |

- **A dictionary changes nothing here**, even when it is used for such a value: 16 KB of common text is nothing compared with what repeats in the value itself.
- **zstd is 35 to 41% smaller than S2.** It takes 1.1 to 1.8 times as long to decompress, and 2 to 3 times as long to compress.
- 9 and 12 MB give the same picture.
- **Reading a key from a block** has the same order: a get of a 16 MB document takes 8.6 ms with S2 and 9.4 ms with zstd, of items 9.4 and 16.2 ms. On 12 threads at the same time they are about equal, 3.3 to 4.1 ms, as memory is the limit then.

**MinLZ in pieces:** a value is cut into parts which are compressed on their own, so the limit does not matter and several cores can work on one value. Only the benchmark has it, neither morodb nor the tree block does. Values of 16 MB, the median of 3 runs, as items / documents / Go source code:

| | Size | Decompress | CPU to decompress | Decompress, 12 values at once | Compress | CPU to compress |
|---|---|---|---|---|---|---|
| S2 | 40.2 / 18.0 / 18.6% | 7.2 / 7.2 / 8.9 ms | 8.4 / 8.2 / 10.7 ms | 2.8 / 2.7 / 2.8 ms | 20 / 15 / 18 ms | 23 / 17 / 21 ms |
| zstd | 23.7 / 11.3 / 12.0% | 12.6 / 9.0 / 9.8 ms | 15.1 / 10.5 / 12.0 ms | 3.4 / 3.4 / 2.7 ms | 67 / 36 / 38 ms | 77 / 40 / 43 ms |
| Pieces of 8 MB, one core | 38.0 / 15.9 / 16.8% | 8.1 / 6.1 / 7.6 ms | 10.3 / 7.8 / 9.5 ms | 2.8 / 2.6 / 2.9 ms | 25 / 18 / 20 ms | 29 / 21 / 25 ms |
| Pieces of 8 MB, parallel | the same | 4.8 / 3.8 / 5.5 ms | 9.6 / 7.7 / 9.1 ms | 2.7 / 2.5 / 2.6 ms | 14 / 10 / 14 ms | 28 / 20 / 22 ms |
| Pieces of 4 MB, parallel | 38.1 / 16.0 / 16.8% | 3.4 / 2.8 / 4.1 ms | 10.7 / 8.3 / 9.8 ms | 2.4 / 2.3 / 2.5 ms | 10 / 7 / 11 ms | 32 / 22 / 24 ms |
| Pieces of 1 MB, parallel | 38.1 / 16.3 / 17.1% | 2.5 / 2.2 / 2.3 ms | 14.7 / 12.6 / 12.0 ms | 2.3 / 2.1 / 2.1 ms | 6 / 4 / 5 ms | 37 / 25 / 28 ms |

- **Pieces of 1 MB in parallel are 3 to 4 times as fast as S2** for one value, and smaller. The CPU time is 1.1 to 1.8 times that of S2. Nothing limits the number of cores here, morodb would have to.
- **Pieces of 4 MB** take about as much CPU as on one core, and are 2 to 2.6 times as fast as S2.
- **Smaller pieces cost little space**, up to 0.4% of the original size.
- **When all cores are busy** the gain is much smaller.
- Every codec allocates the size of the value to decompress it.

```bash
go test ./internal/block -run '^$' -bench BenchmarkLargeValue -benchtime 100ms
```

#### Reading a part of a value

**Can 1 MB of an 8 MB value be decompressed without the rest?** Not as the values are stored now. MinLZ and S2 have two formats each: a block, which morodb and the tree block use, and a stream of parts which do not need each other, with an optional index to find them.

| | From the start, as a stream | Any 1 MB |
|---|---|---|
| MinLZ or S2 block | no | no |
| MinLZ or S2 stream with an index | yes | yes |
| zstd, with or without a dictionary | yes | no, everything before it is decompressed too |
| zstd in pieces | yes | yes, but the library has no index for it |

Reading 1 MB of one JSON document of 8 MB, from a single run of a test that is not in the repository:

| | Size | The first 1 MB | 1 MB at 5 MB | Allocated |
|---|---|---|---|---|
| MinLZ block, all of it | 15.9% | 4.0 ms | 3.7 ms | 8 MB |
| S2 block, all of it | 18.1% | 4.2 ms | 3.8 ms | 8 MB |
| MinLZ stream, parts of 1 MB | 16.3% | 0.9 ms | 1.1 ms | 3 MB |
| S2 stream, parts of 1 MB | 18.2% | 1.4 ms | 1.3 ms | 3 MB |
| zstd as in the tree block | 11.3% | 2.0 ms | 4.9 ms | 9.4 MB |
| zstd with a window of 1 MB | 11.3% | 1.2 ms | 3.9 ms | 2.4 MB |

- **The window of zstd** is how far back a value can refer to itself, and the decoder of a stream keeps that much in memory.
- **The MinLZ stream could replace the pieces above.** It has no limit of 8 MB and can also be decompressed on several cores. The two have not been compared.

Open questions:

- **Is a part of a value ever needed?** Every read returns whole values, so it takes a new call for a range or a stream to gain anything.
- **What checks a part?** The tree block has one hash for a whole value, which needs all of it. The streams have a checksum for every part.
- **Which format for values above 8 MB?** S2 as now, MinLZ in parts for the fastest reads, or zstd for the smallest size. zstd in parallel pieces has not been measured.

Also tried, on the same kinds of data:

- **Compressing neighbouring values together**, in groups of 16 or 64 KB. It is not smaller than a dictionary for most of the data, and a get has to decompress the whole group: about 17 or 50 µs instead of 1 to 2 µs.
- **A dictionary of 64 KiB** saved at most another 4% of the original size, mostly less than 2%, and made some data larger.
- **S2 with a dictionary** is 1.2 to 2 times larger than zstd with one, but decompresses small values up to 4 times faster.
- **Other levels of zstd:** the fastest one is larger with a dictionary, the better one saves less than 1% for most values and is slower to build.
- **The dictionary builder of the C library** gives about the same size, so the Go one is used.

### Values apart or not

A value which is apart costs a second read of the disk when the page of its key is not cached, but reading only the keys does not touch it. Measured with the tree on a block of 512 MB:

| Value size | Get, in the leaf / apart | First gets, in the leaf / apart | Scan of the keys, in the leaf / apart |
|---|---|---|---|
| 128 bytes | 2.3 / 3.1 µs | 0.56 / 0.78 ms | 255 / 215 ms |
| 256 bytes | 2.8 / 3.1 µs | 0.55 / 1.00 ms | 177 / 124 ms |
| 512 bytes | 2.7 / 3.1 µs | 0.58 / 0.79 ms | 135 / 61 ms |
| 900 bytes | 3.3 / 3.1 µs | 0.54 / 0.78 ms | 114 / 36 ms |

Pages of 2 KiB and 8 KiB were not better than 4 KiB overall.

### Pebble

An sstable of [Pebble](https://github.com/cockroachdb/pebble) was built and measured too, with the same compaction, and values of 1 KiB or more apart from the keys. It was removed, as the tree is faster in almost everything and Pebble adds 16 modules. The measurements which led to that:

A block of 1 GB, with values that are not compressed. The memory is the growth per block from 1 to 20 open blocks, after they were read by 12 threads, for the tree with the filter of every block loaded:

| Stored value size | Format | Get | Get, p99 | Absent | First gets, nothing in the page cache | Scan of the keys | Memory |
|---|---|---|---|---|---|---|---|
| 900 bytes | Pebble, in the table | 5.5 µs | 13 µs | 5.4 µs | **0.69 ms** | 4.5 s | 1.4 MB |
| 900 bytes | Tree, apart | **3.4 µs** | 7 µs | **0.08 µs** | 0.96 ms | **0.10 s** | 1.9 MB |
| 3000 bytes | Pebble, apart | 5.0 µs | 17 µs | 3.0 µs | 0.76 ms | 36 ms | 1.4 MB |
| 3000 bytes | Tree, apart | **3.7 µs** | 8 µs | **0.08 µs** | 0.62 ms | 25 ms | 1.9 MB |

The scans of the keys ran after the first gets, so a part of the file was in the page cache already.

Pebble was faster only at getting 100 keys of 1 KiB at once (177 instead of 223 µs), and at the first gets of small values, as they are in the table.

### Other trees and layouts

Prototypes on a block of 512 MB, with the same reads, hashes and a cache of 1 MB. They are not in the repository. The B+ tree is the one above before its filter and before leaves stopped replacing inner pages. The keys look like `key000000123`, longer ones (`tenant-042/users/<16 hex digits>/profile`) gave the same order, except that the radix tree lost its lead at 900 bytes:

| Value size | Layout | Get | Exist | First gets, nothing in the page cache | Scan | Scan of the keys |
|---|---|---|---|---|---|---|
| 100 bytes | B+ tree | 3.4 µs | 3.4 µs | 0.55 ms | 564 ms | 277 ms |
| 100 bytes | B-tree, records in the inner pages too | 3.8 µs | 3.9 µs | 0.85 ms | 489 ms | 270 ms |
| 100 bytes | Radix tree, packed into pages | **2.5 µs** | 2.4 µs | 0.57 ms | 536 ms | 376 ms |
| 900 bytes | B+ tree, value apart | 3.4 µs | 1.9 µs | 0.61 ms | 263 ms | **36 ms** |
| 900 bytes | B+ tree, value in the entry of its key | 3.6 µs | 3.4 µs | 0.54 ms | 255 ms | 117 ms |
| 900 bytes | B+ tree, values right after their leaf | 3.8 µs | 2.7 µs | 0.58 ms | 267 ms | 91 ms |
| 900 bytes | B-tree, value apart | 3.3 µs | 1.9 µs | 0.59 ms | 258 ms | 34 ms |
| 900 bytes | B-tree, value in the entry of its key | 7.8 µs | 7.5 µs | 1.25 ms | 332 ms | 152 ms |
| 900 bytes | Radix tree, value apart | **2.8 µs** | 1.5 µs | 0.65 ms | 264 ms | 44 ms |
| 10000 bytes | B+ tree, value apart | **3.8 µs** | 0.5 µs | 0.58 ms | 182 ms | **3.3 ms** |
| 10000 bytes | B+ tree, value in the entry of its key | 5.1 µs | 4.4 µs | 0.59 ms | 194 ms | 85 ms |
| 10000 bytes | B-tree, value in the entry of its key | 47 µs | 46 µs | 1.97 ms | 198 ms | 107 ms |
| 10000 bytes | Radix tree, value apart | 4.1 µs | 1.2 µs | 0.60 ms | 163 ms | 3.9 ms |

### Other algorithms

Finding one of 600000 keys, all in memory, without reading a value. The bytes per key are for the short keys and, after them, for the longer ones, and include the keys when the structure keeps them. The limit of 2 MB is 1.7 bytes per key in a block of 1.2 million keys:

| Structure | Library | Found, short keys | Bytes per key | In key order |
|---|---|---|---|---|
| Hash table | Go map | 138 ns | 59, 88 | No |
| Sorted array | | 545 ns | 28, 57 | Yes |
| Eytzinger array | | 458 ns | 28, 57 | Yes |
| Adaptive radix tree (ART) | plar/go-adaptive-radix-tree | 524 ns | 126, 194 | Yes |
| Immutable radix tree | hashicorp/go-immutable-radix | 561 ns | 430, 517 | Yes |
| B-tree | google/btree | 706 ns | 62, 91 | Yes |
| B-tree | tidwall/btree | 720 ns | 64, 93 | Yes |
| Skip list | huandu/skiplist | 2342 ns | 144, 173 | Yes |
| Finite state transducer | blevesearch/vellum | 458 ns | 1.2, 18 | Yes |
| Succinct trie | openacid/slim | 639 ns | 7.1, 34 | Yes |
| Perfect hash with a fingerprint | relab/bbhash | 5025 ns | 2.4, 2.4 | No |
| **First key of every page, as the tree does** | | 506 ns | 0.3, 0.3 | Yes |
| Learned index of the pages | | 504 ns | about 0.3, as it needs the first keys too | Yes |

The perfect hash is that slow because of the library, others are reported to be much faster.

Inside a block of 512 MB, with the leaf of a key given for free:

| Value size | Index | Get | Absent |
|---|---|---|---|
| 100 bytes | Tree before | 3.4 µs | 3.1 µs |
| 100 bytes | **Tree now** | 2.6 µs | 2.3 µs, the filter is too large for the limit |
| 100 bytes | Hash table on disk | 2.2 µs | 1.0 µs |
| 100 bytes | Free | 2.3 µs | 2.0 µs |
| 900 bytes | Tree before | 3.5 µs | 1.8 µs |
| 900 bytes | **Tree now** | 3.5 µs | 0.07 µs |
| 900 bytes | Hash table on disk | 2.4 µs | 1.0 µs |
| 900 bytes | Free | 3.4 µs | 1.8 µs |

So another index can make a get at most 3% faster at 900 bytes, and 15% at 100 bytes. About half of the time is the system call that reads the file, searching the pages is 9%. The hash table is faster as it reads less, but it has no order: the keys would have to be stored a second time for the scans.

Filters for 600000 keys:

| Filter | Asked | Bytes per key | Wrong for absent keys |
|---|---|---|---|
| **Binary fuse, 8 bits** | 150 ns | 1.1 | 0.41% |
| Binary fuse, 16 bits, the index of morodb now | 150 ns | 2.3 | 0.001% |
| Xor, 8 bits | 153 ns | 1.2 | 0.38% |
| Blocked bloom, 10 bits | 151 ns | 1.3 | 0.95% |
| Blocked bloom, 12 bits | 152 ns | 1.5 | 0.43% |
| Bloom, 10 bits | 208 ns | 1.3 | 0.82% |

### Open points

- **The tree is code of our own.** It has been fuzzed and tested as described above, but never used in production.
- **A value being read is not part of the 2 MB.** It is in memory as stored and decompressed, up to 16 MiB each.
- **The index filter of morodb is not part of the 2 MB.** It takes about 2.25 bytes per key and is loaded for every block, open or not. It saves downloading a block, which the filter in the tree cannot. With 8 bits it would take half of the memory.
- **The hashes of the keys of a block are in memory during a compaction**, 8 bytes per key, as they are when the SQLite index is built. The tree also keeps one entry per leaf until the block is finished.
- **When to build a new dictionary** is not decided, see [Compression](#compression). The changelog and the merge log would also have to keep MinLZ, or learn about zstd.
- **Missing for real use:** the block client, listing and presence reading the format, a compaction using it, and converting the existing blocks.
