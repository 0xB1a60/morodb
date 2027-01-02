package main

import (
	"bufio"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

func newQueryRequest(t *testing.T, si serverInstance, url string, body any) *http.Response {
	t.Helper()
	return newRequest(t, si, "QUERY", url, toJson(t, body), map[string]string{"Content-Type": "application/json"})
}

// longVectorFilter has a query vector of the longest length, which does not fit in most URLs
func longVectorFilter() (map[string]any, []float32) {
	query := make([]float32, 4096)
	for i := range query {
		query[i] = 1 / float32(i+3)
	}
	return map[string]any{"filter": "v cosine(< 0.1) " + jqf.FormatVector(query)}, query
}

func TestQuery(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	body, query := longVectorFilter()
	opposite := make([]float32, len(query))
	for i := range query {
		opposite[i] = -query[i]
	}

	watch := newQueryRequest(t, secondInstance, "/kvs/watch/"+ks, body)
	requireStatus(t, watch, http.StatusOK)

	setKV(t, firstInstance, "far", map[string]any{"v": writemarker.Vector(opposite)})
	version := setKV(t, firstInstance, "near", map[string]any{"v": writemarker.Vector(query)})

	// only the near one is sent
	lines := bufio.NewReader(watch.Body)
	event, err := lines.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "event: change\n", event)
	data, err := lines.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, data, `"key":"near"`)

	res := newQueryRequest(t, secondInstance, "/kvs/list/"+ks+"?limit=5", body)
	requireStatus(t, res, http.StatusOK)
	list := bodyAsT[endpoints.ListResponse](t, res)
	require.Len(t, list.Values, 1)
	require.Equal(t, "near", list.Values[0].Key)
	require.Equal(t, version, list.Values[0].Version)
	require.NotContains(t, string(list.Values[0].Value), "morodb_internal")

	res = newQueryRequest(t, secondInstance, "/kvs/explain/"+ks+"/far", body)
	requireStatus(t, res, http.StatusOK)
	trace := bodyAsT[endpoints.KVWithTrace](t, res).Trace.Children[0]
	require.True(t, strings.HasSuffix(trace.Label, "… 4093 more]"), trace.Label)
	require.Equal(t, []string{"FAIL", "Expected: cosine < 0.1", "Actual: 2"}, trace.Props)

	res = newQueryRequest(t, secondInstance, "/kvs/explain?"+ks+"=far&"+ks+"=near", body)
	requireStatus(t, res, http.StatusOK)
	traces := bodyAsT[[]endpoints.KVWithTrace](t, res)
	require.Len(t, traces, 2)
	require.False(t, traces[0].Trace.Pass)
	require.True(t, traces[1].Trace.Pass)
}

func TestQuery_Invalid(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	for _, path := range []string{"/kvs/list/" + ks, "/kvs/watch/" + ks, "/kvs/explain/" + ks + "/key", "/kvs/explain?" + ks + "=key"} {
		requireError(t, newQueryRequest(t, firstInstance, path, map[string]any{}), http.StatusBadRequest, "filter is required in the body")
		requireError(t, newQueryRequest(t, firstInstance, path, map[string]any{"filtr": "a = 1"}), http.StatusBadRequest, "")
		requireError(t, newQueryRequest(t, firstInstance, path, map[string]any{"filter": "a ="}), http.StatusBadRequest, "parsing filter")
		requireError(t, newQueryRequest(t, firstInstance, path, "a = 1"), http.StatusBadRequest, "")
	}
	// the content type is optional
	requireError(t, newRequest(t, firstInstance, "QUERY", "/kvs/list/"+ks, []byte(`{"filter":"a ="}`), nil), http.StatusBadRequest, "parsing filter")
	requireError(t, newQueryRequest(t, firstInstance, "/kvs/explain/"+ks+"/key", map[string]any{"filter": "a = 1"}), http.StatusNotFound, "key not found")
}
