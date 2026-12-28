package morodb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/objectstorage"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

// lossyProxy forwards everything to the object storage. Once armed, it closes the connection instead of
// answering the next changelog upload that the object storage has accepted.
type lossyProxy struct {
	*httptest.Server

	armed   atomic.Bool
	dropped atomic.Uint64
	// changelog uploads that reached the object storage, including the refused ones
	uploads atomic.Uint64
}

func newLossyProxy(t *testing.T, target string) *lossyProxy {
	targetURL, err := url.Parse(target)
	require.NoError(t, err)

	p := &lossyProxy{}
	transport := &http.Transport{}

	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(targetURL)
			// the host is part of the request signature
			r.Out.Host = r.In.Host
		},
		ModifyResponse: func(resp *http.Response) error {
			req := resp.Request
			if req.Method != http.MethodPut || !strings.Contains(req.URL.Path, "/"+changelog.Dir+"/") {
				return nil
			}

			p.uploads.Add(1)
			isDropped := resp.StatusCode == http.StatusOK && p.armed.CompareAndSwap(true, false)
			t.Logf("object storage: PUT %s -> %d, reply lost: %t", req.URL.Path, resp.StatusCode, isDropped)
			if !isDropped {
				return nil
			}

			p.dropped.Add(1)
			return io.ErrUnexpectedEOF
		},
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) {
			// closes the connection without a reply
			panic(http.ErrAbortHandler)
		},
	}

	p.Server = httptest.NewServer(proxy)
	t.Cleanup(func() {
		p.Close()
		transport.CloseIdleConnections()
	})
	return p
}

// A log is uploaded only once. If it was sent again after its reply is lost, the second upload would be refused as the
// log already exists, and taken for a write of someone else. Whether the write is stored is not known, so it must be
// reported as an internal error: not as a success, a version mismatch or a write that can be retried.
func TestSet_LostResponse(t *testing.T) {
	t.Parallel()

	if objectStorageURL == nil {
		t.Skip("needs a real object storage, set TESTS_DEPLOY_OBJECT_STORAGE=true")
	}

	for name, storageType := range map[string]objectstorage.Type{
		"generic": objectstorage.Generic,
		"s3":      objectstorage.S3,
	} {
		open := func(t *testing.T) (Database, *lossyProxy) {
			proxy := newLossyProxy(t, *objectStorageURL)

			db, err := Open(t.Context(), ObjectStorageConfig{
				Type:            storageType,
				Endpoint:        proxy.URL,
				Region:          "eu01",
				AccessKeyId:     "minioadmin",
				SecretAccessKey: "minioadmin",
				BucketName:      uuid.NewString(),
				UsePathStyle:    true,
			}, WithDataDirectory(t.TempDir()))
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, db.Close(context.Background()))
			})
			return db, proxy
		}

		t.Run(name+"/expected version", func(t *testing.T) {
			t.Parallel()

			db, proxy := open(t)
			job := types.KVGet{Keyspace: "jobs", Key: "a"}

			created, err := db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: job.Keyspace, Key: job.Key, Value: types.JSON(`{"status":"pending"}`)},
			})
			require.NoError(t, err)

			uploads := proxy.uploads.Load()
			proxy.armed.Store(true)
			_, setErr := db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: job.Keyspace, Key: job.Key, Value: types.JSON(`{"status":"running"}`), ExpectedVersion: &created.Version},
			})
			require.EqualValues(t, 1, proxy.dropped.Load())
			requireUnknownOutcome(t, setErr)
			require.Equal(t, uploads+1, proxy.uploads.Load(), "the log must not be sent again")

			kvs, err := db.GetKVs(t.Context(), []types.KVGet{job})
			require.NoError(t, err)
			require.Len(t, kvs, 1)
			t.Logf("SetKVs returned: %v", setErr)
			t.Logf("stored: %s at version %d", kvs[0].Value, kvs[0].Version)

			require.JSONEq(t, `{"status":"running"}`, string(kvs[0].Value))

			// the instance goes on from the write it did not know about
			_, err = db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: job.Keyspace, Key: job.Key, Value: types.JSON(`{"status":"done"}`), ExpectedVersion: &kvs[0].Version},
			})
			require.NoError(t, err)
		})

		t.Run(name+"/transact", func(t *testing.T) {
			t.Parallel()

			db, proxy := open(t)
			order := types.KVGet{Keyspace: "orders", Key: "42"}

			_, err := db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: "customers", Key: "alice", Value: types.JSON(`{"status":"active"}`)},
			})
			require.NoError(t, err)

			create := func() error {
				_, transactErr := db.TransactKVs(t.Context(), []types.KVCheck{
					{Keyspace: "customers", Key: "alice", MustExist: true},
					{Keyspace: order.Keyspace, Key: order.Key, ExpectedVersion: new(uint64(0))},
				}, []types.KVWrite{
					{Keyspace: order.Keyspace, Key: order.Key, Value: types.JSON(`{"customer":"alice"}`)},
				}, nil)
				return transactErr
			}

			uploads := proxy.uploads.Load()
			proxy.armed.Store(true)
			createErr := create()
			require.EqualValues(t, 1, proxy.dropped.Load())
			requireUnknownOutcome(t, createErr)
			require.Equal(t, uploads+1, proxy.uploads.Load(), "the log must not be sent again")

			kvs, err := db.GetKVs(t.Context(), []types.KVGet{order})
			require.NoError(t, err)
			require.Len(t, kvs, 1)

			// sending it again is safe, as it checks a version that it also changes
			failures := requirePreconditionFailed(t, create())
			require.Len(t, failures, 1)
			require.Equal(t, kvs[0].Version, failures[0].CurrentVersion)
		})

		t.Run(name+"/patch", func(t *testing.T) {
			t.Parallel()

			db, proxy := open(t)
			counter := types.KVGet{Keyspace: "counters", Key: "a"}
			requirePatch(t, db, counter, patchIncrement("n", `1`))

			uploads := proxy.uploads.Load()
			proxy.armed.Store(true)
			_, patchErr := db.PatchKVs(t.Context(), []types.KVPatch{
				{Keyspace: counter.Keyspace, Key: counter.Key, Ops: []types.PatchOp{patchIncrement("n", `1`)}},
			})
			require.EqualValues(t, 1, proxy.dropped.Load())
			requireUnknownOutcome(t, patchErr)
			require.Equal(t, uploads+1, proxy.uploads.Load(), "the log must not be sent again")
			require.Equal(t, `{"n":2}`, string(requireGet(t, db, counter).Value), "a single increment was applied more than once")
		})

		t.Run(name+"/get and transact", func(t *testing.T) {
			t.Parallel()

			db, proxy := open(t)
			counter := types.KVGet{Keyspace: "counters", Key: "a"}

			type value struct {
				Count int `json:"count"`
			}

			_, err := db.SetKVs(t.Context(), []types.KVSet{
				{Keyspace: counter.Keyspace, Key: counter.Key, Value: toJson(t, value{Count: 0})},
			})
			require.NoError(t, err)

			read, err := db.GetKVs(t.Context(), []types.KVGet{counter})
			require.NoError(t, err)
			require.Len(t, read, 1)

			uploads := proxy.uploads.Load()
			proxy.armed.Store(true)
			_, incrementErr := db.TransactKVs(t.Context(), []types.KVCheck{
				{Keyspace: counter.Keyspace, Key: counter.Key, ExpectedVersion: &read[0].Version},
			}, []types.KVWrite{
				{Keyspace: counter.Keyspace, Key: counter.Key, Value: toJson(t, value{Count: fromJson[value](t, read[0].Value).Count + 1})},
			}, nil)
			require.EqualValues(t, 1, proxy.dropped.Load())
			requireUnknownOutcome(t, incrementErr)
			require.Equal(t, uploads+1, proxy.uploads.Load(), "the log must not be sent again")
			t.Logf("TransactKVs returned: %v", incrementErr)

			kvs, err := db.GetKVs(t.Context(), []types.KVGet{counter})
			require.NoError(t, err)
			require.Len(t, kvs, 1)
			require.Equal(t, 1, fromJson[value](t, kvs[0].Value).Count, "a single increment was applied more than once")
		})
	}
}

func requireUnknownOutcome(t *testing.T, err error) {
	require.Error(t, err)

	_, ok := errors.AsType[*Error](err)
	require.False(t, ok, "must be an internal error, got: %v", err)
}
