package main

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestExplainFilter(t *testing.T) {
	t.Parallel()

	key1 := generateKeyName()
	setKV(t, firstInstance, key1, map[string]any{"k1": "v1"})

	key2 := generateKeyName()
	setKV(t, firstInstance, key2, map[string]any{"k1": 1})

	key3 := generateKeyName()
	setKV(t, firstInstance, key3, map[string]any{"k1": 500})

	res := newGetRequest(t, secondInstance, fmt.Sprintf("/kvs/explain/%s?%s=%s&%s=%s&%s=%s",
		url.PathEscape("k1 >= 20"), keyspaceName(t), key1, keyspaceName(t), key2, keyspaceName(t), key3))
	requireStatus(t, res, http.StatusOK)

	traces := bodyAsT[[]endpoints.KVWithTrace](t, res)
	require.Len(t, traces, 3)

	for _, trace := range traces {
		if trace.Key == key3 {
			require.True(t, trace.Trace.Pass)
			continue
		}
		require.False(t, trace.Trace.Pass)
	}
}

func TestExplainFilter_Key(t *testing.T) {
	t.Parallel()

	version := setKV(t, firstInstance, "key", map[string]any{"age": 30, "role": "user"})
	path := fmt.Sprintf("/kvs/explain/%s/%s/", url.PathEscape(`age > 18 AND role = "admin"`), keyspaceName(t))

	res := newGetRequest(t, secondInstance, path+"key")
	requireStatus(t, res, http.StatusOK)

	kv := bodyAsT[endpoints.KVWithTrace](t, res)
	require.Equal(t, keyspaceName(t), kv.Keyspace)
	require.Equal(t, "key", kv.Key)
	require.Equal(t, version, kv.Version)
	require.JSONEq(t, `{"age":30,"role":"user"}`, string(kv.Value))

	// each condition has its own result
	require.Equal(t, "AND", kv.Trace.Label)
	require.False(t, kv.Trace.Pass)
	require.Len(t, kv.Trace.Children, 2)
	require.Contains(t, kv.Trace.Children[0].Label, "age")
	require.True(t, kv.Trace.Children[0].Pass)
	require.Contains(t, kv.Trace.Children[1].Label, "role")
	require.False(t, kv.Trace.Children[1].Pass)

	requireError(t, newGetRequest(t, secondInstance, path+"missing"), http.StatusNotFound, "key not found")
}

func TestExplainFilter_Body(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	setKV(t, firstInstance, "low", map[string]any{"n": 1})
	setKV(t, firstInstance, "high", map[string]any{"n": 10})

	res := newJSONPostRequest(t, secondInstance, "/kvs/explain/"+url.PathEscape("n > 5"), []endpoints.KVGet{
		{Keyspace: ks, Key: "low"},
		{Keyspace: ks, Key: "high"},
		{Keyspace: ks, Key: "missing"},
	})
	requireStatus(t, res, http.StatusOK)

	traces := bodyAsT[[]endpoints.KVWithTrace](t, res)
	require.Len(t, traces, 2)
	for _, trace := range traces {
		require.Equal(t, trace.Key == "high", trace.Trace.Pass)
	}
}

func TestExplainFilter_Pretty(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	setKV(t, firstInstance, "key", map[string]any{"n": 1})

	path := "/kvs/explain/" + url.PathEscape("n > 5")
	for _, target := range []string{
		fmt.Sprintf("%s/%s/key", path, ks),
		fmt.Sprintf("%s?%s=key", path, ks),
	} {
		res := newRequest(t, secondInstance, http.MethodGet, target, nil, map[string]string{"X-PRETTY": "true"})
		requireStatus(t, res, http.StatusOK)
		require.Contains(t, res.Header.Get("Content-Type"), "text/html")

		html := dumpBody(t, res)
		require.Contains(t, html, ks+"/key")
		require.Contains(t, html, "FAIL")
	}
}

func TestExplainFilter_EscapedFilter(t *testing.T) {
	t.Parallel()

	version := setKV(t, firstInstance, "key", map[string]any{"path": "a/b c"})

	res := newGetRequest(t, secondInstance, fmt.Sprintf("/kvs/explain/%s/%s/key", url.PathEscape(`path = "a/b c"`), keyspaceName(t)))
	requireStatus(t, res, http.StatusOK)

	trace := bodyAsT[endpoints.KVWithTrace](t, res)
	require.Equal(t, version, trace.Version)
	require.True(t, trace.Trace.Pass)
}
