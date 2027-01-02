package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
	"github.com/0xB1a60/morodb/pkg/morodb/writemarker"
)

func TestSet_Conditional(t *testing.T) {
	t.Parallel()

	key := generateKeyName()

	version := setConditionalKV(t, firstInstance, key, map[string]any{"k1": "v1"}, 0)
	require.NotZero(t, version)

	requireKV(t, firstInstance, key, version, `{"k1":"v1"}`)

	version = setConditionalKV(t, secondInstance, key, map[string]any{"k2": "v2"}, version)
	require.NotZero(t, version)

	requireKV(t, firstInstance, key, version, `{"k2":"v2"}`)
}

func TestSet_FromBody(t *testing.T) {
	t.Parallel()

	key := generateKeyName()

	version := setKV(t, firstInstance, key, map[string]any{"k1": "v1"})
	require.NotZero(t, version)

	httpRes := newJSONPostRequest(t, secondInstance, "/kvs/set", []endpoints.KVSet{
		{
			Keyspace: keyspaceName(t),
			Key:      "key1",
			Value:    toJson(t, map[string]any{"k1": "v2"}),
		},
		{
			Keyspace: keyspaceName(t) + "_plus",
			Key:      "key1",
			Value:    toJson(t, map[string]any{"k3": "k4"}),
		},
		{
			Keyspace:        keyspaceName(t),
			Key:             key,
			Value:           toJson(t, map[string]any{"k5": "k7"}),
			ExpectedVersion: &version,
		},
	})
	requireStatus(t, httpRes, http.StatusOK)

	v := bodyAsT[endpoints.SetVersion](t, httpRes)

	getRes := newGetRequest(t, firstInstance, fmt.Sprintf("/kvs/get?%s=key1&%s=%s&%s=%s", keyspaceName(t), keyspaceName(t), key, keyspaceName(t)+"_plus", "key1"))
	requireStatus(t, getRes, http.StatusOK)

	responseKvs := bodyAsT[[]endpoints.KVVersioned](t, getRes)
	require.Len(t, responseKvs, 3)

	require.Equal(t, v.Version, responseKvs[0].Version)
	require.Equal(t, v.Version, responseKvs[1].Version)
	require.Equal(t, v.Version, responseKvs[2].Version)
}

func TestSet_Put(t *testing.T) {
	t.Parallel()

	res := newRequest(t, firstInstance, http.MethodPut, kvPath(t, "set", "key1"), []byte(`{"n":1}`), nil)
	requireStatus(t, res, http.StatusOK)
	require.NotZero(t, bodyAsT[endpoints.SetVersion](t, res).Version)

	res = newRequest(t, firstInstance, http.MethodPut, "/kvs/set", toJson(t, []endpoints.KVSet{
		{Keyspace: keyspaceName(t), Key: "key2", Value: []byte(`{"n":2}`)},
	}), nil)
	requireStatus(t, res, http.StatusOK)

	require.Equal(t, `{"n":1}`, dumpBody(t, newGetRequest(t, secondInstance, kvPath(t, "get", "key1"))))
	require.Equal(t, `{"n":2}`, dumpBody(t, newGetRequest(t, secondInstance, kvPath(t, "get", "key2"))))
}

func TestSet_VersionMismatch(t *testing.T) {
	t.Parallel()

	value := []byte(`{"n":2}`)
	set := func(params string, body []byte) *http.Response {
		return newPostRequest(t, secondInstance, kvPath(t, "set", "key")+params, body)
	}

	requireError(t, set("?expect-version=1", value), http.StatusPreconditionFailed, "does not exist")

	first := setConditionalKV(t, firstInstance, "key", map[string]any{"n": 1}, 0)
	requireError(t, set("?expect-version=0", value), http.StatusPreconditionFailed, "already exists")

	current := setKV(t, firstInstance, "key", map[string]any{"n": 1})
	require.Greater(t, current, first)
	requireError(t, set(fmt.Sprintf("?expect-version=%d", first), value), http.StatusPreconditionFailed, "differs from the current version")
	requireError(t, set(fmt.Sprintf("?delete=true&expect-version=%d", first), nil), http.StatusPreconditionFailed, "differs from the current version")

	// nothing was written
	requireKV(t, firstInstance, "key", current, `{"n":1}`)

	// a deleted key can be created again
	requireStatus(t, set(fmt.Sprintf("?delete=true&expect-version=%d", current), nil), http.StatusOK)
	setConditionalKV(t, firstInstance, "key", map[string]any{"n": 3}, 0)
}

func TestSet_Atomic(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	existing := setKV(t, firstInstance, "existing", map[string]any{"n": 1})
	removed := setKV(t, firstInstance, "removed", map[string]any{"n": 1})

	kvSets := []endpoints.KVSet{
		{Keyspace: ks, Key: "new", Value: []byte(`{"n":2}`)},
		{Keyspace: ks, Key: "removed", IsDeleted: true, ExpectedVersion: &removed},
		{Keyspace: ks, Key: "existing", Value: []byte(`{"n":2}`), ExpectedVersion: new(uint64(0))},
	}
	getUrl := fmt.Sprintf("/kvs/get?%s=existing&%s=new&%s=removed", ks, ks, ks)

	// a single mismatch rejects all changes
	requireError(t, newJSONPostRequest(t, secondInstance, "/kvs/set", kvSets), http.StatusPreconditionFailed, "already exists")

	kvs := bodyAsT[[]endpoints.KVVersioned](t, newGetRequest(t, firstInstance, getUrl))
	require.Len(t, kvs, 2)
	require.Equal(t, "existing", kvs[0].Key)
	require.Equal(t, existing, kvs[0].Version)
	require.Equal(t, "removed", kvs[1].Key)
	require.Equal(t, removed, kvs[1].Version)

	kvSets[2].ExpectedVersion = &existing
	res := newJSONPostRequest(t, secondInstance, "/kvs/set", kvSets)
	requireStatus(t, res, http.StatusOK)
	version := bodyAsT[endpoints.SetVersion](t, res).Version

	kvs = bodyAsT[[]endpoints.KVVersioned](t, newGetRequest(t, firstInstance, getUrl))
	require.Len(t, kvs, 2)
	require.Equal(t, "existing", kvs[0].Key)
	require.Equal(t, version, kvs[0].Version)
	require.Equal(t, "new", kvs[1].Key)
	require.Equal(t, version, kvs[1].Version)
}

// only one of many concurrent writers can create a key, even when they use different instances
func TestSet_ConcurrentConditional(t *testing.T) {
	t.Parallel()

	statuses, bodies := postConcurrently(t, slices.Repeat([]string{kvPath(t, "set", "key") + "?expect-version=0"}, 10), []byte(`{"n":1}`), nil)

	winners := 0
	for i, status := range statuses {
		if status == http.StatusOK {
			winners++
			continue
		}
		require.Equal(t, http.StatusPreconditionFailed, status, string(bodies[i]))
		require.Contains(t, string(bodies[i]), "already exists")
	}
	require.Equal(t, 1, winners)
}

func TestSet_Concurrent(t *testing.T) {
	t.Parallel()

	urls := make([]string, 0, 20)
	for i := range 20 {
		urls = append(urls, kvPath(t, "set", fmt.Sprintf("key%02d", i)))
	}
	statuses, bodies := postConcurrently(t, urls, []byte(`{"n":1}`), nil)

	listRes := newGetRequest(t, secondInstance, "/kvs/list/"+keyspaceName(t))
	requireStatus(t, listRes, http.StatusOK)
	kvs := bodyAsT[endpoints.ListResponse](t, listRes).Values
	require.Len(t, kvs, len(urls))

	versions := make(map[uint64]struct{}, len(urls))
	for i, kv := range kvs {
		require.Equal(t, http.StatusOK, statuses[i], string(bodies[i]))
		require.Equal(t, fmt.Sprintf("key%02d", i), kv.Key)
		require.Equal(t, fromJson[endpoints.SetVersion](t, bytes.NewReader(bodies[i])).Version, kv.Version)
		versions[kv.Version] = struct{}{}
	}
	require.Len(t, versions, len(urls), "every write must have its own version")
}

func TestSet_Batch(t *testing.T) {
	t.Parallel()

	urls := make([]string, 0, 10)
	for i := range 10 {
		urls = append(urls, kvPath(t, "set", fmt.Sprintf("key%d", i)))
	}
	statuses, bodies := postConcurrently(t, urls, []byte(`{"n":1}`), map[string]string{"X-BATCH": "true"})

	listRes := newGetRequest(t, secondInstance, "/kvs/list/"+keyspaceName(t))
	requireStatus(t, listRes, http.StatusOK)
	kvs := bodyAsT[endpoints.ListResponse](t, listRes).Values
	require.Len(t, kvs, len(urls))

	for i, kv := range kvs {
		require.Equal(t, http.StatusOK, statuses[i], string(bodies[i]))
		require.Equal(t, fromJson[endpoints.SetVersion](t, bytes.NewReader(bodies[i])).Version, kv.Version)
	}

	requireError(t, newRequest(t, firstInstance, http.MethodPost, kvPath(t, "set", "key0")+"?expect-version=1", []byte(`{"n":2}`),
		map[string]string{"X-BATCH": "true"}), http.StatusBadRequest, "batch does not support")
}

func TestSet_BatchSameKey(t *testing.T) {
	t.Parallel()

	statuses, bodies := postConcurrently(t, slices.Repeat([]string{kvPath(t, "set", "key")}, 4), []byte(`{"n":1}`), map[string]string{"X-BATCH": "true"})
	for i, status := range statuses {
		require.Equal(t, http.StatusOK, status, string(bodies[i]))
	}
}

func TestSet_ExpiresAt(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	value := map[string]any{"n": 1}
	expiresAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	setKVWithParams(t, firstInstance, "time", value, "?expires-at="+expiresAt.Format(time.RFC3339))
	setKVWithParams(t, firstInstance, "ttl", value, "?expires-at="+url.QueryEscape("+3600"))
	setKVWithParams(t, firstInstance, "past", value, "?expires-at=2020-01-01T00:00:00Z")

	res := newJSONPostRequest(t, firstInstance, "/kvs/set", []endpoints.KVSet{
		{Keyspace: ks, Key: "body_time", Value: []byte(`{"n":1}`), ExpiresAt: &endpoints.ExpireMarker{Time: &expiresAt}},
		{Keyspace: ks, Key: "body_ttl", Value: []byte(`{"n":1}`), ExpiresAt: &endpoints.ExpireMarker{TTL: new(uint64(3600))}},
	})
	requireStatus(t, res, http.StatusOK)

	query := fmt.Sprintf("?%s=time&%s=ttl&%s=past&%s=body_time&%s=body_ttl", ks, ks, ks, ks, ks)

	// all reads return the same expiry, and omit the expired key
	actual := make(map[string][]*time.Time)
	for _, kv := range bodyAsT[[]endpoints.KVVersioned](t, newGetRequest(t, secondInstance, "/kvs/get"+query)) {
		actual[kv.Key] = append(actual[kv.Key], kv.ExpiresAt)
	}
	for _, kv := range bodyAsT[[]endpoints.KeyWithVersion](t, newGetRequest(t, secondInstance, "/kvs/exist"+query)) {
		actual[kv.Key] = append(actual[kv.Key], kv.ExpiresAt)
	}
	for _, kv := range bodyAsT[endpoints.ListResponse](t, newGetRequest(t, secondInstance, "/kvs/list/"+ks)).Values {
		actual[kv.Key] = append(actual[kv.Key], kv.ExpiresAt)
	}

	require.ElementsMatch(t, []string{"time", "ttl", "body_time", "body_ttl"}, slices.Collect(maps.Keys(actual)))
	for key, values := range actual {
		require.Len(t, values, 3, key)
		for _, v := range values {
			require.NotNil(t, v, key)
			if strings.HasSuffix(key, "time") {
				require.WithinDuration(t, expiresAt, *v, 0, key)
			} else {
				require.WithinDuration(t, expiresAt, *v, 5*time.Minute, key)
			}
		}
	}

	requireStatus(t, newGetRequest(t, secondInstance, kvPath(t, "get", "past")), http.StatusNotFound)
	requireStatus(t, newHeadRequest(t, secondInstance, kvPath(t, "exist", "past")), http.StatusNotFound)

	// an expired key does not exist for conditional writes, and a write without an expiry removes it
	setConditionalKV(t, secondInstance, "past", value, 0)
	setKV(t, secondInstance, "time", value)
	for _, kv := range bodyAsT[[]endpoints.KVVersioned](t, newGetRequest(t, firstInstance, fmt.Sprintf("/kvs/get?%s=past&%s=time", ks, ks))) {
		require.Nil(t, kv.ExpiresAt, kv.Key)
	}
}

func TestSet_Expires(t *testing.T) {
	t.Parallel()

	setKVWithParams(t, firstInstance, "key", map[string]any{"n": 1}, "?expires-at="+url.QueryEscape("+2"))

	deadline := time.Now().Add(time.Minute)
	for newHeadRequest(t, secondInstance, kvPath(t, "exist", "key")).StatusCode != http.StatusNotFound {
		require.True(t, time.Now().Before(deadline), "the key must expire")
		time.Sleep(500 * time.Millisecond)
	}
}

func TestSet_WriteTimestamp(t *testing.T) {
	t.Parallel()

	marker := writemarker.Timestamp()
	setKV(t, firstInstance, "key", map[string]any{
		"n":      1,
		"at":     marker,
		"nested": map[string]any{"items": []any{map[string]any{"at": marker}}},
	})

	type value struct {
		N      int       `json:"n"`
		At     time.Time `json:"at"`
		Nested struct {
			Items []struct {
				At time.Time `json:"at"`
			} `json:"items"`
		} `json:"nested"`
	}

	// the time is resolved on read, but it has to be the same on all instances
	first := bodyAsT[value](t, newGetRequest(t, firstInstance, kvPath(t, "get", "key")))
	second := bodyAsT[value](t, newGetRequest(t, secondInstance, kvPath(t, "get", "key")))
	require.Equal(t, first, second)

	require.Equal(t, 1, first.N)
	require.WithinDuration(t, time.Now(), first.At, 5*time.Minute)
	require.Len(t, first.Nested.Items, 1)
	require.Equal(t, first.At, first.Nested.Items[0].At)
}

func TestSet_WriteVersion(t *testing.T) {
	t.Parallel()

	setKV(t, firstInstance, "key", map[string]any{"v": writemarker.Version()})

	res := newGetRequest(t, secondInstance, kvPath(t, "get", "key"))
	requireStatus(t, res, http.StatusOK)
	version := res.Header.Get("X-VERSION")
	require.NotEmpty(t, version)
	require.Equal(t, `{"v":`+version+`}`, dumpBody(t, res))

	res = newPostRequest(t, firstInstance, kvPath(t, "set", "key"),
		[]byte(`{"a":1,"a":{"morodb_internal":true,"type":"write_version"}}`))
	requireError(t, res, http.StatusBadRequest, `the field name "a" is repeated`)
}

func TestSet_LargeValue(t *testing.T) {
	t.Parallel()

	value := map[string]any{"v": strings.Repeat("a", 15<<20)}
	setKV(t, firstInstance, "key", value)

	getRes := newGetRequest(t, secondInstance, kvPath(t, "get", "key"))
	requireStatus(t, getRes, http.StatusOK)
	// not require.Equal, as it would print both values
	require.True(t, bytes.Equal(toJson(t, value), []byte(dumpBody(t, getRes))))

	res := newPostRequest(t, firstInstance, kvPath(t, "set", "key"), toJson(t, map[string]any{"v": strings.Repeat("a", 16<<20)}))
	requireError(t, res, http.StatusBadRequest, "value too large")
}

func TestSet_ExpectedPrecondition(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t)
	pending := "?expect-precondition=" + url.QueryEscape(`status = "pending"`)

	requireError(t, newPostRequest(t, secondInstance, kvPath(t, "set", "key")+pending, []byte(`{}`)),
		http.StatusPreconditionFailed, "does not exist")

	created := setKV(t, firstInstance, "key", map[string]any{"status": "pending"})
	running := setKVWithParams(t, secondInstance, "key", map[string]any{"status": "running"}, pending)
	require.Greater(t, running, created)

	requireError(t, newPostRequest(t, firstInstance, kvPath(t, "set", "key")+pending+"&delete=true", nil),
		http.StatusPreconditionFailed, "does not match")

	kvSets := []endpoints.KVSet{
		{Keyspace: ks, Key: "new", Value: []byte(`{"n":1}`)},
		{Keyspace: ks, Key: "key", Value: []byte(`{"status":"done"}`), ExpectedPrecondition: new(`status = "pending"`)},
	}
	res := newJSONPostRequest(t, firstInstance, "/kvs/set", kvSets)
	requireStatus(t, res, http.StatusPreconditionFailed)
	failed := bodyAsT[endpoints.PreconditionFailedResponse](t, res).Failures
	require.Len(t, failed, 1)
	require.Equal(t, ks, failed[0].Keyspace)
	require.Equal(t, "key", failed[0].Key)
	require.Equal(t, running, failed[0].CurrentVersion)
	require.NotEmpty(t, failed[0].Reason)

	// nothing was written
	requireKV(t, secondInstance, "key", running, `{"status":"running"}`)
	requireStatus(t, newGetRequest(t, secondInstance, kvPath(t, "get", "new")), http.StatusNotFound)

	kvSets[1].ExpectedPrecondition = new(`status = "running"`)
	requireStatus(t, newJSONPostRequest(t, firstInstance, "/kvs/set", kvSets), http.StatusOK)
	requireStatus(t, newGetRequest(t, secondInstance, kvPath(t, "get", "new")), http.StatusOK)
}
