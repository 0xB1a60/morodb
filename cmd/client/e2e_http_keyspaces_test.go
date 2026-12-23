package main

import (
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestListKeyspaces(t *testing.T) {
	t.Parallel()

	listKsReq := newGetRequest(t, firstInstance, "/keyspaces")
	requireStatus(t, listKsReq, http.StatusOK)

	responseKs := bodyAsT[[]endpoints.Keyspace](t, listKsReq)
	require.NotContains(t, lo.Map(responseKs, func(item endpoints.Keyspace, index int) string {
		return item.Name
	}), keyspaceName(t))

	key := generateKeyName()
	version := setKV(t, firstInstance, key, map[string]any{"k1": "v1"})
	require.NotZero(t, version)

	listKsReq = newGetRequest(t, secondInstance, "/keyspaces")
	requireStatus(t, listKsReq, http.StatusOK)

	responseKs = bodyAsT[[]endpoints.Keyspace](t, listKsReq)
	require.NotEmpty(t, responseKs)

	require.Contains(t, lo.Map(responseKs, func(item endpoints.Keyspace, index int) string {
		return item.Name
	}), keyspaceName(t))

	// a keyspace exists only while it has keys
	deleteKV(t, secondInstance, key)

	listKsReq = newGetRequest(t, firstInstance, "/keyspaces")
	requireStatus(t, listKsReq, http.StatusOK)
	require.NotContains(t, bodyAsT[[]endpoints.Keyspace](t, listKsReq), endpoints.Keyspace{Name: keyspaceName(t)})
}
