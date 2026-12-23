package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

func TestList(t *testing.T) {
	t.Parallel()

	requestKvs := make(map[string]endpoints.ListedKV, 1_000)
	for i := range 1_001 {
		key := generateKeyName()
		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = endpoints.ListedKV{
			Key:     key,
			Value:   toJson(t, val),
			Version: version,
		}
	}

	var nextToken *string
	responseKvs := make([]endpoints.ListedKV, 0)
	for {
		var continuationTokenQueryParam string
		if nextToken != nil {
			continuationTokenQueryParam = fmt.Sprintf("&continuation-token=%s", *nextToken)
		}

		listResponse := listKVs(t, secondInstance, "limit=10"+continuationTokenQueryParam)

		if listResponse.ContinuationToken != nil {
			require.Len(t, listResponse.Values, 10)
		} else {
			// the last response will have only 1 item as there are 1001 items
			require.Len(t, listResponse.Values, 1)
		}

		responseKvs = append(responseKvs, listResponse.Values...)

		if listResponse.ContinuationToken != nil {
			nextToken = listResponse.ContinuationToken
			continue
		}
		break
	}

	require.Len(t, responseKvs, len(requestKvs))

	for _, kv := range responseKvs {
		k, ok := requestKvs[kv.Key]
		require.True(t, ok)
		require.Equal(t, k, kv)
	}
}

func TestList_Filter(t *testing.T) {
	t.Parallel()

	requestKvs := make(map[string]endpoints.KVVersioned, 10)
	for i := range 50 {
		key := generateKeyName()
		val := map[string]any{
			fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i),
			"age":                 i,
		}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = endpoints.KVVersioned{
			Key:     key,
			Value:   toJson(t, val),
			Version: version,
		}
	}

	listResponse := listKVs(t, secondInstance, "filter="+url.QueryEscape("age >= 20"))
	require.Len(t, listResponse.Values, 30)
	require.Nil(t, listResponse.ContinuationToken)

	for _, value := range listResponse.Values {
		v, err := value.Value.MarshalJSON()
		require.NoError(t, err)

		data := fromJson[map[string]any](t, bytes.NewBuffer(v))
		require.GreaterOrEqual(t, data["age"].(float64), float64(20))
	}
}

func TestList_SnapshotRead(t *testing.T) {
	t.Parallel()

	requestKvs := make(map[string]endpoints.ListedKV, 10)
	for i := range 10 {
		key := generateKeyName()
		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = endpoints.ListedKV{
			Key:     key,
			Value:   toJson(t, val),
			Version: version,
		}
	}

	listResponse := listKVs(t, secondInstance, "limit=1&snapshot=read")
	require.Len(t, listResponse.Values, 1)
	require.NotNil(t, listResponse.ContinuationToken)

	originalKVs := make([]endpoints.ListedKV, 0)
	originalKVs = append(originalKVs, listResponse.Values...)

	// the key should be equal to the one from the start
	for _, originalKV := range originalKVs {
		for _, requestKv := range requestKvs {
			if requestKv.Key == originalKV.Key {
				require.Equal(t, requestKv, originalKV)
			}
		}
	}

	counter := 0
	for _, versioned := range requestKvs {
		counter++
		val := map[string]any{fmt.Sprintf("p%d", counter): fmt.Sprintf("t%d", counter)}
		setKV(t, firstInstance, versioned.Key, val)
	}

	for i := range 10 {
		key := generateKeyName()
		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		setKV(t, firstInstance, key, val)
	}

	listResponse = listKVs(t, firstInstance, "continuation-token="+*listResponse.ContinuationToken+"&snapshot=read")
	require.Nil(t, listResponse.ContinuationToken)
	originalKVs = append(originalKVs, listResponse.Values...)

	require.Len(t, originalKVs, 10)
	for _, v := range originalKVs {
		require.Equal(t, requestKvs[v.Key], v)
	}
}

func TestList_SnapshotFreeze(t *testing.T) {
	t.Parallel()

	requestKvs := make(map[string]endpoints.ListedKV, 10)
	for i := range 10 {
		key := generateKeyName()
		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		version := setKV(t, firstInstance, key, val)

		requestKvs[key] = endpoints.ListedKV{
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

	originalKVs := make([]endpoints.ListedKV, 0)
	originalKVs = append(originalKVs, listResponse.Values...)

	// the key should be equal to the one from the start
	for _, originalKV := range originalKVs {
		for _, requestKv := range requestKvs {
			if requestKv.Key == originalKV.Key {
				require.Equal(t, requestKv, originalKV)
			}
		}
	}

	counter := 0
	for _, versioned := range requestKvs {
		counter++
		val := map[string]any{fmt.Sprintf("p%d", counter): fmt.Sprintf("t%d", counter)}
		setKV(t, firstInstance, versioned.Key, val)
	}

	for i := range 10 {
		key := generateKeyName()
		val := map[string]any{fmt.Sprintf("k%d", i): fmt.Sprintf("v%d", i)}
		setKV(t, firstInstance, key, val)
	}

	listRes = newGetRequest(t, firstInstance, listPath(t, "continuation-token="+*listResponse.ContinuationToken+"&snapshot=freeze"))
	requireStatus(t, listRes, http.StatusOK)

	listResponse = bodyAsT[endpoints.ListResponse](t, listRes)
	require.Nil(t, listResponse.ContinuationToken)
	require.Equal(t, "false", listRes.Header.Get("X-Snapshot-Frozen"))

	originalKVs = append(originalKVs, listResponse.Values...)

	require.Len(t, originalKVs, 10)
	for _, v := range originalKVs {
		require.Equal(t, requestKvs[v.Key], v)
	}
}

func TestList_Order(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"c", "a", "deleted", "b"} {
		setKV(t, firstInstance, key, map[string]any{"key": key})
	}
	deleteKV(t, firstInstance, "deleted")

	list := func(params string) ([]string, *string) {
		body := listKVs(t, secondInstance, params)
		return lo.Map(body.Values, func(item endpoints.ListedKV, _ int) string {
			return item.Key
		}), body.ContinuationToken
	}

	// 0 is no limit
	for _, params := range []string{"", "limit=0", "limit=4"} {
		keys, token := list(params)
		require.Equal(t, []string{"a", "b", "c"}, keys)
		require.Nil(t, token)
	}

	// a full page has a token even when it is the last one
	keys, token := list("limit=3")
	require.Equal(t, []string{"a", "b", "c"}, keys)
	require.NotNil(t, token)

	keys, token = list("limit=3&continuation-token=" + *token)
	require.Empty(t, keys)
	require.Nil(t, token)
}

func TestList_UnknownKeyspace(t *testing.T) {
	t.Parallel()

	res := newGetRequest(t, firstInstance, "/kvs/list/"+keyspaceName(t))
	requireStatus(t, res, http.StatusOK)
	require.JSONEq(t, `{"values":[]}`, dumpBody(t, res))
}

func TestList_FilterPagination(t *testing.T) {
	t.Parallel()

	kvSets := make([]endpoints.KVSet, 0, 20)
	for i := range 20 {
		kvSets = append(kvSets, endpoints.KVSet{
			Keyspace: keyspaceName(t),
			Key:      fmt.Sprintf("key%02d", i),
			Value:    toJson(t, map[string]any{"n": i}),
		})
	}
	requireStatus(t, newJSONPostRequest(t, firstInstance, "/kvs/set", kvSets), http.StatusOK)

	// the limit is on matching keys, not on the checked ones
	query := "limit=4&filter=" + url.QueryEscape("n < 3 OR n >= 17")

	page := listKVs(t, secondInstance, query)
	require.Len(t, page.Values, 4)
	require.Equal(t, "key17", page.Values[3].Key)
	require.NotNil(t, page.ContinuationToken)

	page = listKVs(t, secondInstance, query+"&continuation-token="+*page.ContinuationToken)
	require.Len(t, page.Values, 2)
	require.Equal(t, "key18", page.Values[0].Key)
	require.Equal(t, "key19", page.Values[1].Key)
	require.Nil(t, page.ContinuationToken)
}

// a token from a snapshot listing needs a snapshot type and the other way around, the snapshot type itself can change
func TestList_ContinuationTokenMismatch(t *testing.T) {
	t.Parallel()

	setKV(t, firstInstance, "a", map[string]any{"n": 1})
	setKV(t, firstInstance, "b", map[string]any{"n": 2})

	snapshotParams := map[string]string{
		"none":   "",
		"read":   "&snapshot=read",
		"freeze": "&snapshot=freeze",
	}
	for tokenType, tokenParam := range snapshotParams {
		res := newGetRequest(t, firstInstance, listPath(t, "limit=1"+tokenParam))
		requireStatus(t, res, http.StatusOK)
		token := bodyAsT[endpoints.ListResponse](t, res).ContinuationToken
		require.NotNil(t, token)

		for requestType, requestParam := range snapshotParams {
			if requestType == tokenType {
				continue
			}
			if requestType != "none" && tokenType != "none" {
				requireStatus(t, newGetRequest(t, firstInstance, listPath(t, "continuation-token="+*token+requestParam)), http.StatusOK)
				continue
			}
			requireError(t, newGetRequest(t, firstInstance, listPath(t, "continuation-token="+*token+requestParam)), http.StatusBadRequest, "continuation token is")
		}

		if tokenType == "freeze" {
			requireStatus(t, newDeleteRequest(t, firstInstance, "/snapshot/"+res.Header.Get("X-Snapshot-Frozen-Id")), http.StatusOK)
		}
	}
}

func TestList_HugeLimit(t *testing.T) {
	t.Parallel()

	setKV(t, firstInstance, "key", map[string]any{"n": 1})

	res := newGetRequest(t, firstInstance, listPath(t, "limit=18446744073709551615"))
	require.Contains(t, []int{http.StatusOK, http.StatusBadRequest}, res.StatusCode, dumpBody(t, res))
}

func TestList_EscapedKeyspace(t *testing.T) {
	t.Parallel()

	ks := keyspaceName(t) + "/a b"
	value := toJson(t, map[string]any{"n": 1})
	res := newJSONPostRequest(t, firstInstance, "/kvs/set", []endpoints.KVSet{{Keyspace: ks, Key: "key", Value: value}})
	requireStatus(t, res, http.StatusOK)
	version := bodyAsT[endpoints.SetVersion](t, res).Version

	res = newGetRequest(t, secondInstance, "/kvs/list/"+url.PathEscape(ks))
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, []endpoints.ListedKV{{Key: "key", Value: value, Version: version}}, bodyAsT[endpoints.ListResponse](t, res).Values)
}
