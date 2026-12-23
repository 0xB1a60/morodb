package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestExist(t *testing.T) {
	t.Parallel()

	key := generateKeyName()
	version := setKV(t, firstInstance, key, map[string]any{"k1": "v1"})

	existRes := newHeadRequest(t, secondInstance, fmt.Sprintf("/kvs/exist/%s/%s", keyspaceName(t), key))
	requireStatus(t, existRes, http.StatusOK)

	require.Equal(t, strconv.FormatUint(version, 10), existRes.Header.Get(endpoints.VersionHeader))

	deleteKV(t, secondInstance, key)

	existRes = newHeadRequest(t, firstInstance, kvPath(t, "exist", key))
	requireStatus(t, existRes, http.StatusNotFound)
	require.Empty(t, existRes.Header.Get(endpoints.VersionHeader))

	// missing keys are omitted
	existRes = newGetRequest(t, firstInstance, fmt.Sprintf("/kvs/exist?%s=%s", keyspaceName(t), key))
	requireStatus(t, existRes, http.StatusOK)
	require.Equal(t, "[]", dumpBody(t, existRes))
}

func TestExist_InvalidHeader(t *testing.T) {
	t.Parallel()

	// a HEAD response has no body, so the error is in a header
	existRes := newRequest(t, firstInstance, http.MethodHead, kvPath(t, "exist", "key"), nil, map[string]string{"X-RE-VERIFY-LATEST": "maybe"})
	requireStatus(t, existRes, http.StatusBadRequest)
	require.Contains(t, existRes.Header.Get(endpoints.ErrorHeader), "must be a boolean")
}

func TestExist_QueryParams(t *testing.T) {
	t.Parallel()

	pairs := make([]string, 0, 100)
	requestKvs := make(map[string]uint64, 100)
	for i := range 100 {
		key := generateKeyName()

		pairs = append(pairs, fmt.Sprintf("%s=%s", keyspaceName(t), key))

		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = version
	}

	existRes := newGetRequest(t, secondInstance, "/kvs/exist?"+strings.Join(pairs, "&"))
	requireStatus(t, existRes, http.StatusOK)

	responseKvs := bodyAsT[[]endpoints.KeyWithVersion](t, existRes)
	require.Len(t, responseKvs, len(requestKvs))

	for _, kv := range responseKvs {
		version, ok := requestKvs[kv.Key]
		require.True(t, ok)
		require.Equal(t, version, kv.Version)
	}
}

func TestExist_Body(t *testing.T) {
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

	existRes := newJSONPostRequest(t, secondInstance, "/kvs/exist", keysWithSpace)
	requireStatus(t, existRes, http.StatusOK)

	responseKvs := bodyAsT[[]endpoints.KeyWithVersion](t, existRes)
	require.Len(t, responseKvs, len(requestKvs))

	for _, kv := range responseKvs {
		version, ok := requestKvs[kv.Key]
		require.True(t, ok)
		require.Equal(t, version, kv.Version)
	}
}
