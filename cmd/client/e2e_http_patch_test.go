package main

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func patchRequest(t *testing.T, si serverInstance, path string, body string) *http.Response {
	t.Helper()
	return newRequest(t, si, http.MethodPatch, path, []byte(body), nil)
}

func TestPatchKey(t *testing.T) {
	t.Parallel()

	path := kvPath(t, "patch", "key")

	// a value of every type, null is not the same as no value
	res := patchRequest(t, firstInstance, path, `[
		{"op": "set", "path": "phone", "value": null},
		{"op": "set", "path": "address.city", "value": "Sofia"},
		{"op": "set", "path": "tags", "value": ["admin","dev"]},
		{"op": "increment", "path": "credits", "value": 9007199254740993},
		{"op": "remove", "path": "legacy"}
	]`)
	requireStatus(t, res, http.StatusOK)
	created := bodyAsT[endpoints.VersionWithValues](t, res)
	require.Len(t, created.Values, 1)
	require.Equal(t, created.Version, created.Values[0].Version)
	requireKV(t, secondInstance, "key", created.Version,
		`{"phone":null,"address":{"city":"Sofia"},"tags":["admin","dev"],"credits":9007199254740993}`)

	// a patch keeps the expiry of the key
	requireStatus(t, newPostRequest(t, secondInstance, kvPath(t, "set", "key")+"?expires-at="+url.QueryEscape("+3600"),
		[]byte(`{"phone":null,"tags":["admin","dev"],"credits":9007199254740993}`)), http.StatusOK)
	res = patchRequest(t, firstInstance, path+"?expect-precondition="+url.QueryEscape(`tags[0] = "admin"`),
		`[{"op": "remove", "path": "tags[0]"}, {"op": "increment", "path": "credits", "value": -5}]`)
	requireStatus(t, res, http.StatusOK)
	updated := bodyAsT[endpoints.VersionWithValues](t, res)
	require.Len(t, updated.Values, 1)
	require.Equal(t, updated.Version, updated.Values[0].Version)
	require.JSONEq(t, `{"phone":null,"tags":["dev"],"credits":9007199254740988}`, string(updated.Values[0].Value))
	require.NotNil(t, updated.Values[0].ExpiresAt)
	requireWithinHour(t, *updated.Values[0].ExpiresAt)

	// the condition no longer holds
	res = patchRequest(t, secondInstance, path+"?expect-version=0", `[{"op": "remove", "path": "tags"}]`)
	requireError(t, res, http.StatusPreconditionFailed, "already exists")

	res = patchRequest(t, firstInstance, path, `[{"op": "increment", "path": "tags", "value": 1}]`)
	requireStatus(t, res, http.StatusPreconditionFailed)
	failed := bodyAsT[endpoints.PreconditionFailedResponse](t, res)
	require.Len(t, failed.Failures, 1)
	require.Equal(t, updated.Version, failed.Failures[0].CurrentVersion)
	require.Contains(t, failed.Failures[0].Reason, "operation 0 (increment tags) does not fit")
	requireKV(t, secondInstance, "key", updated.Version, `{"phone":null,"tags":["dev"],"credits":9007199254740988}`)
}

func TestPatchFromBody(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	first := setKV(t, secondInstance, "a", map[string]any{"n": 1})
	patch := func(version string) *http.Response {
		return patchRequest(t, firstInstance, "/kvs/patch", `[
			{"keyspace": "`+ks+`", "key": "a", "expected_version": `+version+`, "ops": [{"op": "increment", "path": "n", "value": 1}]},
			{"keyspace": "`+ks+`", "key": "b", "ops": [{"op": "set", "path": "n", "value": 5}]}
		]`)
	}

	// nothing is written
	requireError(t, patch("0"), http.StatusPreconditionFailed, "already exists")
	requireStatus(t, newGetRequest(t, secondInstance, kvPath(t, "get", "b")), http.StatusNotFound)

	res := patch(string(toJson(t, first)))
	requireStatus(t, res, http.StatusOK)
	patched := bodyAsT[endpoints.VersionWithValues](t, res)
	require.Greater(t, patched.Version, first)
	require.Len(t, patched.Values, 2)
	require.Equal(t, "b", patched.Values[1].Key)
	require.Nil(t, patched.Values[1].ExpiresAt)
	requireKV(t, secondInstance, "a", patched.Version, `{"n":2}`)
	requireKV(t, secondInstance, "b", patched.Version, `{"n":5}`)
}

func TestTransact_Patches(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	setKV(t, secondInstance, "stock", map[string]any{"left": 1})

	buy := func() *http.Response {
		return newRequest(t, firstInstance, http.MethodPost, "/kvs/transact", []byte(`{
			"checks": [{"keyspace": "`+ks+`", "key": "stock", "expected_precondition": "left > 0"}],
			"writes": [{"keyspace": "`+ks+`", "key": "order", "value": {"item":"book"}}],
			"patches": [{"keyspace": "`+ks+`", "key": "stock", "ops": [{"op": "increment", "path": "left", "value": -1}]}]
		}`), map[string]string{"X-RETURN-VALUES": "true"})
	}

	res := buy()
	requireStatus(t, res, http.StatusOK)
	bought := bodyAsT[endpoints.VersionWithValues](t, res)
	require.Len(t, bought.Values, 2)
	require.Equal(t, "order", bought.Values[0].Key)
	require.Equal(t, `{"left":0}`, string(bought.Values[1].Value))
	requireKV(t, secondInstance, "order", bought.Version, `{"item":"book"}`)
	requireKV(t, secondInstance, "stock", bought.Version, `{"left":0}`)

	requireError(t, buy(), http.StatusPreconditionFailed, "does not match")
}
