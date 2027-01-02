<div align="center">

# morodb

**A JSON document database that lives in your object storage bucket.**

Point several instances at one S3-compatible bucket and you get a shared, durable database:
no cluster to run, no consensus protocol and no backups to manage.

![Status: Experimental](https://img.shields.io/badge/status-experimental-orange)
![Go](https://img.shields.io/badge/Go-library-00ADD8?logo=go&logoColor=white)
![HTTP · gRPC · MCP](https://img.shields.io/badge/API-HTTP%20%C2%B7%20gRPC%20%C2%B7%20MCP-blue)

[Quick start](#quick-start) · [Features](#features) · [How it works](#how-it-works) · [Examples](EXAMPLES.md) · [Architecture](ARCHITECTURE.md)

</div>

---

## Why morodb?

Some data is small, read now and then, and expensive to lose: configuration, user profiles, workflow state, audit records, metadata. A full database cluster is too much for it, and a pile of JSON files in a bucket gives you no versioning, no queries and no safe concurrent writes.

morodb sits in between:

- **Your bucket is the database.** Every write is stored in object storage before it is acknowledged, so the bucket's durability is your durability.
- **Many writers, no coordination service.** Instances never talk to each other. Conditional requests on the bucket settle concurrent writes (first write wins), and no clock synchronization is needed.
- **Data is read locally.** Each instance keeps a local copy on disk. A read only makes a small request to the bucket to check for newer changes, and downloads just those.
- **Little to operate.** A new instance rebuilds its state from the bucket. Losing a node's disk loses nothing.

## Features

| | |
|---|---|
| **JSON documents** | Strict JSON objects, organized as `keyspace → key → value`. Keyspaces appear and disappear on their own. |
| **Versioning & compare-and-set** | Every write gets a version; write only when the version you expect is still current. |
| **Partial updates** | Set or remove a field, or add to a number, without reading the document or sending it as a whole. |
| **Transactions with checks** | Write and patch several documents together, only if other documents are in the state you expect. |
| **Queries with JQF** | Filter documents by their content (`age >= 30 AND name starts "A"`) and ask *why* a document did or did not match. |
| **Vector search** | Find documents by the cosine or euclidean distance of their embeddings, together with any other condition. |
| **Watch** | Subscribe to changes on everything, a keyspace, specific keys, or documents matching a filter. A watch of specific keys can be resumed without missing changes. |
| **TTL** | Expire documents after a number of seconds or at a set time, judged by object storage time. |
| **Consistent scans** | Snapshots, which can be frozen to hold compaction back, keep paginated listings on one state of the database. |
| **Write timestamps and versions** | Have the commit time or the version of a write placed into the document. |
| **Batching** | Group writes into fewer object storage requests. |
| **Compression** | Large documents are compressed with MinLZ or S2. |
| **Low memory** | Data is split into blocks that are loaded only when needed. |

### Available as

- **Go library**: embed it directly in your application.
- **HTTP API**, with Swagger docs at `/swagger/`.
- **gRPC API**: see [`morodb.proto`](cmd/client/grpc/morodbv1/morodb.proto).
- **MCP server** at `/mcp`, so AI assistants can read and write your data.
- **Web UI** at `/ui` for browsing data.

## Quick start

### With Docker Compose

This runs morodb next to Silo (`pgsty/silo`), a MinIO-compatible object storage. The bucket is created on start.

<details>
<summary><code>docker-compose.yml</code></summary>

```yaml
services:
  silo:
    image: pgsty/silo
    command: server /data --console-address ":9001"
    environment:
      MINIO_ROOT_USER: minioadmin
      MINIO_ROOT_PASSWORD: minioadmin
    ports:
      - "9000:9000"
      - "9001:9001"
    volumes:
      - silo-data:/data
    healthcheck:
      test: ["CMD", "mc", "ready", "local"]
      interval: 5s
      retries: 10

  morodb:
    build: .
    depends_on:
      silo:
        condition: service_healthy
    environment:
      MORODB_OBJECT_STORAGE_TYPE: generic
      MORODB_OBJECT_STORAGE_ENDPOINT: http://silo:9000
      MORODB_OBJECT_STORAGE_REGION: us-east-1
      MORODB_OBJECT_STORAGE_ACCESS_KEY_ID: minioadmin
      MORODB_OBJECT_STORAGE_SECRET_ACCESS_KEY: minioadmin
      MORODB_OBJECT_STORAGE_BUCKET_NAME: morodb
      MORODB_OBJECT_STORAGE_USE_PATH_STYLE: "true"
    ports:
      - "8080:8080"   # HTTP API, MCP and UI
      - "50051:50051" # gRPC API
    volumes:
      - morodb-data:/app/data

volumes:
  silo-data:
  morodb-data:
```

</details>

```bash
docker compose up -d
```

Store a document:

```bash
curl -X PUT localhost:8080/kvs/set/users/alice -d '{"name":"Alice","age":30}'
```

Read it back:

```bash
curl localhost:8080/kvs/get/users/alice
```

Find documents by their content:

```bash
curl -G localhost:8080/kvs/list/users --data-urlencode 'filter=age >= 30'
```

Then open <http://localhost:8080/ui> to browse your data.

### With Helm

The chart is published as an OCI artifact with every release, with the same version as morodb:

```bash
helm install morodb oci://ghcr.io/0xb1a60/charts/morodb \
  --set objectStorage.type=s3 \
  --set objectStorage.endpoint=https://s3.us-east-1.amazonaws.com \
  --set objectStorage.region=us-east-1 \
  --set objectStorage.bucketName=morodb \
  --set objectStorage.existingSecret=morodb-credentials
```

`morodb-credentials` is a Secret with the keys `access-key-id` and `secret-access-key`. Every option is in [`values.yaml`](charts/morodb/values.yaml).

#### A separate instance for compaction

Compaction can be kept away from the instances that serve requests, by installing the chart twice with the same bucket. For example, 3 instances for reads and writes and 1 that does all of the compaction:

```yaml
# shared.yaml
objectStorage:
  type: s3
  endpoint: https://s3.us-east-1.amazonaws.com
  region: us-east-1
  bucketName: morodb
  existingSecret: morodb-credentials
```

```yaml
# read-write.yaml
replicaCount: 3
config:
  # never compacts or collects garbage, morodb-compaction does
  MAINTENANCE_ENABLED: false
```

```yaml
# compaction.yaml
replicaCount: 1
persistence:
  # compaction needs temporary disk space, depending on the size of the data
  size: 50Gi
```

```bash
helm install morodb oci://ghcr.io/0xb1a60/charts/morodb -f shared.yaml -f read-write.yaml
helm install morodb-compaction oci://ghcr.io/0xb1a60/charts/morodb -f shared.yaml -f compaction.yaml
```

- Every release has its own Service. Send requests to `morodb`, so that `morodb-compaction` gets none.
- Only one instance compacts at a time, so more replicas of `morodb-compaction` do not make it faster.
- Nothing is compacted or garbage collected while `morodb-compaction` is down. Reads and writes go on, and it catches up once it is back.

### As a Go library

```bash
go get github.com/0xB1a60/morodb
```

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

func main() {
	ctx := context.Background()

	db, err := morodb.Open(ctx, morodb.ObjectStorageConfig{
		Type:            "generic",
		Endpoint:        "http://localhost:9000",
		Region:          "us-east-1",
		AccessKeyId:     "minioadmin",
		SecretAccessKey: "minioadmin",
		BucketName:      "morodb",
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

	// acknowledged once the write is stored in object storage
	res, err := db.SetKVs(ctx, []types.KVSet{
		{Keyspace: "users", Key: "alice", Value: types.JSON(`{"name":"Alice","age":30}`)},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("written at version", res.Version)

	kvs, err := db.GetKVs(ctx, []types.KVGet{
		{Keyspace: "users", Key: "alice"},
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, kv := range kvs {
		fmt.Println(kv.Key, kv.Version, string(kv.Value))
	}
}
```

> [!NOTE]
> morodb uses SQLite through cgo, so building needs a C compiler and `CGO_ENABLED=1`.

See **[EXAMPLES.md](EXAMPLES.md)** for the full API as a Go library, over HTTP and over gRPC.

## How it works

```mermaid
flowchart LR
    A[App] -->|read / write| I1[morodb instance]
    B[App] -->|read / write| I2[morodb instance]
    I1 <-->|local reads| D1[(Local disk)]
    I2 <-->|local reads| D2[(Local disk)]
    I1 -->|conditional PUT| S[(Object storage bucket)]
    I2 -->|conditional PUT| S
    S -->|sync changes| I1
    S -->|sync changes| I2
```

1. A write is appended to a **changelog** in the bucket with a conditional PUT. If two instances race, the first one wins.
2. The write is acknowledged only after the PUT succeeds.
3. Every instance picks up new changelogs and applies them to its **local copy**, which serves all reads.
4. **Compaction** merges old changelogs into immutable blocks, so new instances catch up quickly, and **garbage collection** removes what is no longer needed.

The details are in [ARCHITECTURE.md](ARCHITECTURE.md).

## Is morodb right for you?

**A good fit** for data that:

- must be stored durably in object storage
- is read and written now and then rather than constantly
- would otherwise take real effort to back up and maintain
- is shared by several services or instances that should not need a database cluster

## Documentation

- **[EXAMPLES.md](EXAMPLES.md)**: every operation, as a Go library, over HTTP and over gRPC
- **[ARCHITECTURE.md](ARCHITECTURE.md)**: internals, features, guarantees and limits
- **[JQF spec](pkg/jqf/jqf-spec.md)**: the JSON query filter language
- **[gRPC API](cmd/client/grpc/morodbv1/morodb.proto)**: the protobuf definition
