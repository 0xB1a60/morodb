package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestTransact(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	body := endpoints.Transaction{
		Checks: []endpoints.KVCheck{
			{Keyspace: ks, Key: "customer", ExpectedPrecondition: new(`status = "active"`)},
			{Keyspace: ks, Key: "team", MustExist: true},
			{Keyspace: ks, Key: "order", ExpectedVersion: new(uint64(0))},
		},
		Writes: []endpoints.KVWrite{
			{Keyspace: ks, Key: "order", Value: []byte(`{"customer":"alice"}`), ExpiresAt: &endpoints.ExpireMarker{TTL: new(uint64(3600))}},
			{Keyspace: ks, Key: "draft", IsDeleted: true},
		},
	}
	transact := func() *http.Response {
		return newJSONPostRequest(t, firstInstance, "/kvs/transact", body)
	}

	customer := setKV(t, secondInstance, "customer", map[string]any{"status": "inactive"})
	draft := setKV(t, secondInstance, "draft", map[string]any{"n": 1})

	res := transact()
	requireStatus(t, res, http.StatusPreconditionFailed)
	failed := bodyAsT[endpoints.PreconditionFailedResponse](t, res)
	require.Contains(t, failed.Error, "precondition failed for "+ks+"/customer: ")
	require.Len(t, failed.Failures, 2)
	require.Equal(t, "customer", failed.Failures[0].Key)
	require.Equal(t, customer, failed.Failures[0].CurrentVersion)
	require.Contains(t, failed.Failures[0].Reason, "does not match")
	require.Equal(t, "team", failed.Failures[1].Key)
	require.Zero(t, failed.Failures[1].CurrentVersion)

	// nothing was written
	requireKV(t, secondInstance, "draft", draft, `{"n":1}`)
	requireStatus(t, newGetRequest(t, secondInstance, kvPath(t, "get", "order")), http.StatusNotFound)

	customer = setKV(t, secondInstance, "customer", map[string]any{"status": "active"})
	setKV(t, secondInstance, "team", map[string]any{"n": 1})

	res = transact()
	requireStatus(t, res, http.StatusOK)
	version := bodyAsT[endpoints.SetVersion](t, res).Version
	require.Greater(t, version, customer)
	requireKV(t, secondInstance, "order", version, `{"customer":"alice"}`)
	requireStatus(t, newGetRequest(t, secondInstance, kvPath(t, "get", "draft")), http.StatusNotFound)

	// a key that is only checked is not written
	requireKV(t, secondInstance, "customer", customer, `{"status":"active"}`)

	requireError(t, transact(), http.StatusPreconditionFailed, "already exists")

	// PUT does the same
	body.Checks[2].ExpectedVersion = &version
	res = newRequest(t, firstInstance, http.MethodPut, "/kvs/transact", toJson(t, body), map[string]string{"Content-Type": "application/json"})
	requireStatus(t, res, http.StatusOK)
	requireKV(t, secondInstance, "order", bodyAsT[endpoints.SetVersion](t, res).Version, `{"customer":"alice"}`)
}
