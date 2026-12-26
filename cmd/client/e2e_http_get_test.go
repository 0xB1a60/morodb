package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestGet(t *testing.T) {
	t.Parallel()

	key := generateKeyName()
	requireError(t, newGetRequest(t, secondInstance, kvPath(t, "get", key)), http.StatusNotFound, "key not found")

	version := setKV(t, firstInstance, key, map[string]any{"k1": "v1"})

	getRes := newGetRequest(t, secondInstance, kvPath(t, "get", key))
	requireStatus(t, getRes, http.StatusOK)
	require.Equal(t, strconv.FormatUint(version, 10), getRes.Header.Get(endpoints.VersionHeader))
	require.Contains(t, getRes.Header.Get("Content-Type"), "application/json")
	require.JSONEq(t, `{"k1":"v1"}`, dumpBody(t, getRes))

	etag := getRes.Header.Get("ETag")
	require.NotEmpty(t, etag)

	// the etag does not depend on the instance
	ifNoneMatch := map[string]string{"If-None-Match": etag}
	getRes = newRequest(t, firstInstance, http.MethodGet, kvPath(t, "get", key), nil, ifNoneMatch)
	requireStatus(t, getRes, http.StatusNotModified)
	require.Empty(t, dumpBody(t, getRes))

	// the same value under a new version is a new etag
	setKV(t, firstInstance, key, map[string]any{"k1": "v1"})
	getRes = newRequest(t, secondInstance, http.MethodGet, kvPath(t, "get", key), nil, ifNoneMatch)
	requireStatus(t, getRes, http.StatusOK)
	require.NotEqual(t, etag, getRes.Header.Get("ETag"))

	deleteKV(t, firstInstance, key)
	getRes = newRequest(t, secondInstance, http.MethodGet, kvPath(t, "get", key), nil, ifNoneMatch)
	requireStatus(t, getRes, http.StatusNotFound)
}

func TestGet_OmitsMissing(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	setKV(t, firstInstance, "exists", map[string]any{"k1": "v1"})
	setKV(t, firstInstance, "deleted", map[string]any{"k1": "v1"})
	deleteKV(t, firstInstance, "deleted")

	requestURL := fmt.Sprintf("/kvs/get?%s=exists&%s=deleted&%s=missing", ks, ks, ks)
	getRes := newGetRequest(t, secondInstance, requestURL)
	requireStatus(t, getRes, http.StatusOK)

	kvs := bodyAsT[[]endpoints.KVVersioned](t, getRes)
	require.Len(t, kvs, 1)
	require.Equal(t, "exists", kvs[0].Key)

	getRes = newRequest(t, firstInstance, http.MethodGet, requestURL, nil, map[string]string{"If-None-Match": getRes.Header.Get("ETag")})
	requireStatus(t, getRes, http.StatusNotModified)

	getRes = newGetRequest(t, secondInstance, fmt.Sprintf("/kvs/get?%s=missing", ks))
	requireStatus(t, getRes, http.StatusOK)
	require.Equal(t, "[]", dumpBody(t, getRes))
}

// keys are free-form, so the ones that must be escaped in a URL have to be the same key on all endpoints
func TestGet_EscapedKey(t *testing.T) {
	t.Parallel()

	key := "a/b,c d"
	setKV(t, firstInstance, url.PathEscape(key), map[string]any{"k1": "v1"})

	getRes := newJSONPostRequest(t, secondInstance, "/kvs/get", []endpoints.KVGet{{Keyspace: keyspaceName(t), Key: key}})
	requireStatus(t, getRes, http.StatusOK)

	kvs := bodyAsT[[]endpoints.KVVersioned](t, getRes)
	require.Len(t, kvs, 1)
	require.Equal(t, key, kvs[0].Key)
}

// re-verifying must return the same results, on all endpoints which support it
func TestReVerifyLatest(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	version := setKV(t, firstInstance, "key", map[string]any{"n": 1})
	headers := map[string]string{"X-RE-VERIFY-LATEST": "true"}

	res := newRequest(t, secondInstance, http.MethodHead, kvPath(t, "exist", "key"), nil, headers)
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, strconv.FormatUint(version, 10), res.Header.Get(endpoints.VersionHeader))

	res = newRequest(t, secondInstance, http.MethodGet, kvPath(t, "get", "key"), nil, headers)
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, strconv.FormatUint(version, 10), res.Header.Get(endpoints.VersionHeader))

	res = newRequest(t, secondInstance, http.MethodGet, fmt.Sprintf("/kvs/explain/%s/%s/key", url.PathEscape("n = 1"), ks), nil, headers)
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, version, bodyAsT[endpoints.KVWithTrace](t, res).Version)

	res = newRequest(t, secondInstance, http.MethodGet, "/keyspaces", nil, headers)
	requireStatus(t, res, http.StatusOK)
	require.Contains(t, bodyAsT[[]endpoints.Keyspace](t, res), endpoints.Keyspace{Name: ks})
}

func TestGetFromQueryParams(t *testing.T) {
	t.Parallel()

	pairs := make([]string, 0, 100)
	requestKvs := make(map[string]endpoints.KVVersioned, 100)
	for i := range 100 {
		keyspace := keyspaceName(t)
		key := generateKeyName()

		pairs = append(pairs, fmt.Sprintf("%s=%s", keyspace, key))

		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = endpoints.KVVersioned{
			Keyspace: keyspace,
			Key:      key,
			Value:    toJson(t, val),
			Version:  version,
		}
	}

	getRes := newGetRequest(t, secondInstance, "/kvs/get?"+strings.Join(pairs, "&"))
	requireStatus(t, getRes, http.StatusOK)

	responseKvs := bodyAsT[[]endpoints.KVVersioned](t, getRes)
	require.Len(t, responseKvs, len(requestKvs))

	for _, kv := range responseKvs {
		k, ok := requestKvs[kv.Key]
		require.True(t, ok)
		require.Equal(t, k, kv)
	}
}

func TestGet_Body(t *testing.T) {
	t.Parallel()

	requestKvs := make(map[string]uint64, 100)
	keysWithSpace := make([]endpoints.KVGet, 0, 100)
	for i := range 100 {
		key := generateKeyName()

		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = version

		keysWithSpace = append(keysWithSpace, endpoints.KVGet{
			Key:      key,
			Keyspace: keyspaceName(t),
		})
	}

	getRes := newJSONPostRequest(t, secondInstance, "/kvs/get", keysWithSpace)
	requireStatus(t, getRes, http.StatusOK)

	etag := getRes.Header.Get("Etag")
	require.NotEmpty(t, etag)

	responseKvs := bodyAsT[[]endpoints.KeyWithVersion](t, getRes)
	require.Len(t, responseKvs, len(requestKvs))

	for _, kv := range responseKvs {
		version, ok := requestKvs[kv.Key]
		require.True(t, ok)
		require.Equal(t, version, kv.Version)
	}

	getRes = newRequest(t, firstInstance, "POST", "/kvs/get", toJson(t, keysWithSpace),
		map[string]string{
			"Content-Type":  "application/json",
			"If-None-Match": etag,
		})
	requireStatus(t, getRes, http.StatusNotModified)

	for i := range 100 {
		key := generateKeyName()

		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, secondInstance, key, val)

		requestKvs[key] = version

		keysWithSpace = append(keysWithSpace, endpoints.KVGet{
			Key:      key,
			Keyspace: keyspaceName(t),
		})
	}

	getRes = newJSONPostRequest(t, firstInstance, "/kvs/get", keysWithSpace)
	requireStatus(t, getRes, http.StatusOK)

	responseKvs = bodyAsT[[]endpoints.KeyWithVersion](t, getRes)
	require.Len(t, responseKvs, len(requestKvs))

	for _, kv := range responseKvs {
		version, ok := requestKvs[kv.Key]
		require.True(t, ok)
		require.Equal(t, version, kv.Version)
	}
}

func TestGet_BodyWithoutContentType(t *testing.T) {
	t.Parallel()

	version := setKV(t, firstInstance, "key", map[string]any{"n": 1})

	res := newPostRequest(t, secondInstance, "/kvs/get", toJson(t, []endpoints.KVGet{{Keyspace: keyspaceName(t), Key: "key"}}))
	requireStatus(t, res, http.StatusOK)

	kvs := bodyAsT[[]endpoints.KVVersioned](t, res)
	require.Len(t, kvs, 1)
	require.Equal(t, version, kvs[0].Version)
	require.Equal(t, `{"n":1}`, string(kvs[0].Value))
}
