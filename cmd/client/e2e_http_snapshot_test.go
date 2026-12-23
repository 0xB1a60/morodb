package main

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestSnapshotFreeze_NotExist(t *testing.T) {
	t.Parallel()

	res := newDeleteRequest(t, secondInstance, "/snapshot/xyz")
	requireStatus(t, res, http.StatusBadRequest)
}

func TestSnapshotFreeze(t *testing.T) {
	t.Parallel()

	requestKvs := make(map[string]endpoints.KVVersioned, 10)
	for i := range 10 {
		key := generateKeyName()
		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = endpoints.KVVersioned{
			Key:     key,
			Value:   toJson(t, val),
			Version: version,
		}
	}

	listRes := newGetRequest(t, secondInstance, listPath(t, "limit=1&snapshot=freeze"))
	requireStatus(t, listRes, http.StatusOK)

	listResponse := bodyAsT[endpoints.ListResponse](t, listRes)
	require.Len(t, listResponse.Values, 1)
	require.NotNil(t, listResponse.ContinuationToken)
	require.Equal(t, "true", listRes.Header.Get("X-Snapshot-Frozen"))

	id := listRes.Header.Get("X-Snapshot-Frozen-Id")

	res := newDeleteRequest(t, secondInstance, fmt.Sprintf("/snapshot/%s", id))
	requireStatus(t, res, http.StatusOK)

	res = newDeleteRequest(t, secondInstance, fmt.Sprintf("/snapshot/%s", id))
	requireStatus(t, res, http.StatusBadRequest)
}

// listing up to the last page releases the snapshot
func TestSnapshotFreeze_ReleasedByList(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"a", "b", "c"} {
		setKV(t, firstInstance, key, map[string]any{"key": key})
	}

	query := listPath(t, "limit=1&snapshot=freeze")
	res := newGetRequest(t, firstInstance, query)
	requireStatus(t, res, http.StatusOK)
	id := res.Header.Get("X-Snapshot-Frozen-Id")
	require.NotEmpty(t, id)

	token := bodyAsT[endpoints.ListResponse](t, res).ContinuationToken
	require.NotNil(t, token)

	// all pages share the snapshot
	res = newGetRequest(t, firstInstance, query+"&continuation-token="+*token)
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, "true", res.Header.Get("X-Snapshot-Frozen"))
	require.Equal(t, id, res.Header.Get("X-Snapshot-Frozen-Id"))

	res = newGetRequest(t, firstInstance, listPath(t, "snapshot=freeze&continuation-token="+*token))
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, "false", res.Header.Get("X-Snapshot-Frozen"))

	requireError(t, newDeleteRequest(t, firstInstance, "/snapshot/"+id), http.StatusBadRequest, "not found")
}

func TestSnapshotFreeze_OtherInstance(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"a", "b", "c"} {
		setKV(t, firstInstance, key, map[string]any{"key": key})
	}

	listRes := newGetRequest(t, secondInstance, listPath(t, "limit=1&snapshot=freeze"))
	requireStatus(t, listRes, http.StatusOK)
	id := listRes.Header.Get("X-Snapshot-Frozen-Id")
	require.NotEmpty(t, id)
	token := bodyAsT[endpoints.ListResponse](t, listRes).ContinuationToken
	require.NotNil(t, token)

	// not used on the first instance yet
	requireError(t, newDeleteRequest(t, firstInstance, "/snapshot/"+id), http.StatusBadRequest, "not found")

	listRes = newGetRequest(t, firstInstance, listPath(t, "limit=1&snapshot=freeze&continuation-token="+*token))
	requireStatus(t, listRes, http.StatusOK)
	require.Equal(t, "true", listRes.Header.Get("X-Snapshot-Frozen"))
	require.Equal(t, id, listRes.Header.Get("X-Snapshot-Frozen-Id"))

	requireStatus(t, newDeleteRequest(t, firstInstance, "/snapshot/"+id), http.StatusOK)
	requireStatus(t, newDeleteRequest(t, secondInstance, "/snapshot/"+id), http.StatusOK)
}
