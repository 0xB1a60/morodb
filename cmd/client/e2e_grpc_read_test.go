package main

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func TestGrpc_ListKeyspaces(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	list := func(client morodbv1.MoroDBClient, reVerify bool) []string {
		res, err := client.ListKeyspaces(t.Context(), &morodbv1.ListKeyspacesRequest{ReVerifyLatest: reVerify})
		require.NoError(t, err)
		return lo.Map(res.GetKeyspaces(), func(item *morodbv1.Keyspace, _ int) string {
			return item.GetName()
		})
	}

	require.NotContains(t, list(first, false), keyspaceName(t))

	grpcSetKey(t, first, "key", `{"n":1}`)
	for _, reVerify := range []bool{false, true} {
		keyspaces := list(second, reVerify)
		require.Contains(t, keyspaces, keyspaceName(t))
		require.IsIncreasing(t, keyspaces)
	}

	// a keyspace exists only while it has keys
	grpcDeleteKey(t, second, "key")
	require.NotContains(t, list(first, false), keyspaceName(t))
}

func TestGrpc_Exist(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	a := grpcSetKey(t, first, "a", `{"n":1}`)
	b := grpcSetKey(t, first, "b", `{"n":1}`)
	grpcSetKey(t, first, "deleted", `{"n":1}`)
	grpcDeleteKey(t, first, "deleted")

	for _, reVerify := range []bool{false, true} {
		res, err := second.ExistKVs(t.Context(), &morodbv1.ExistKVsRequest{
			Keys:           grpcKeys(t, "missing", "deleted", "b", "a"),
			ReVerifyLatest: reVerify,
		})
		require.NoError(t, err)
		require.Len(t, res.GetKeys(), 2)

		for i, expected := range []struct {
			key     string
			version uint64
		}{{"a", a}, {"b", b}} {
			require.Equal(t, keyspaceName(t), res.GetKeys()[i].GetKeyspace())
			require.Equal(t, expected.key, res.GetKeys()[i].GetKey())
			require.Equal(t, expected.version, res.GetKeys()[i].GetVersion())
			require.Nil(t, res.GetKeys()[i].GetExpiresAt())
		}
	}

	res, err := second.ExistKVs(t.Context(), &morodbv1.ExistKVsRequest{Keys: grpcKeys(t, "missing")})
	require.NoError(t, err)
	require.Empty(t, res.GetKeys())
}

func TestGrpc_Get(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	// keys are free-form
	a := grpcSetKey(t, first, "a/b,c d", `{"k1":"v1"}`)
	b := grpcSetKey(t, first, "ключ", `{"k2":"v2"}`)
	grpcSetKey(t, first, "deleted", `{"n":1}`)
	grpcDeleteKey(t, first, "deleted")

	for _, reVerify := range []bool{false, true} {
		res, err := second.GetKVs(t.Context(), &morodbv1.GetKVsRequest{
			Keys:           grpcKeys(t, "missing", "deleted", "ключ", "a/b,c d"),
			ReVerifyLatest: reVerify,
		})
		require.NoError(t, err)
		require.Len(t, res.GetValues(), 2)
		requireGrpcKV(t, res.GetValues()[0], "a/b,c d", a, `{"k1":"v1"}`)
		requireGrpcKV(t, res.GetValues()[1], "ключ", b, `{"k2":"v2"}`)
		require.Nil(t, res.GetValues()[0].GetExpiresAt())
	}

	require.Empty(t, grpcGet(t, second, "missing"))
}

func TestGrpc_List(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)

	// more than the default page of the HTTP API, as here there is no limit by default
	const count = 1_500
	values := make([]*morodbv1.KVSet, 0, count)
	for i := range count {
		values = append(values, &morodbv1.KVSet{Key: fmt.Sprintf("key%04d", i), Change: &morodbv1.KVSet_Value{Value: fmt.Appendf(nil, `{"n":%d}`, i)}})
	}
	version := grpcSet(t, first, values...)

	kvs := grpcList(t, second, &morodbv1.ListKVsRequest{})
	require.Len(t, kvs, count)
	for i, kv := range kvs {
		requireGrpcKV(t, kv, fmt.Sprintf("key%04d", i), version, fmt.Sprintf(`{"n":%d}`, i))
	}

	// resumed from the last received key
	var resumed []*morodbv1.KV
	req := &morodbv1.ListKVsRequest{Limit: 400}
	for {
		page := grpcList(t, second, req)
		resumed = append(resumed, page...)
		if len(page) < 400 {
			break
		}
		req.StartKey = new(page[len(page)-1].GetKey())
	}
	require.Equal(t, grpcKeyNames(kvs), grpcKeyNames(resumed))
}

func TestGrpc_List_Order(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	require.Empty(t, grpcList(t, first, &morodbv1.ListKVsRequest{}))

	for _, key := range []string{"c", "a", "deleted", "b"} {
		grpcSetKey(t, first, key, `{"n":1}`)
	}
	grpcDeleteKey(t, first, "deleted")

	for _, tc := range []struct {
		limit    uint64
		startKey *string
		expected []string
	}{
		{0, nil, []string{"a", "b", "c"}},
		{2, nil, []string{"a", "b"}},
		{3, nil, []string{"a", "b", "c"}},
		{4, nil, []string{"a", "b", "c"}},
		{0, new("a"), []string{"b", "c"}},
		// does not have to exist
		{1, new("aa"), []string{"b"}},
		{0, new("c"), []string{}},
	} {
		kvs := grpcList(t, second, &morodbv1.ListKVsRequest{Limit: tc.limit, StartKey: tc.startKey})
		require.Equal(t, tc.expected, grpcKeyNames(kvs))
	}
}

func TestGrpc_List_Filter(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	values := make([]*morodbv1.KVSet, 0, 20)
	for i := range 20 {
		values = append(values, &morodbv1.KVSet{Key: fmt.Sprintf("key%02d", i), Change: &morodbv1.KVSet_Value{Value: fmt.Appendf(nil, `{"n":%d}`, i)}})
	}
	grpcSet(t, first, values...)

	// the limit is on matching keys, not on the checked ones
	req := &morodbv1.ListKVsRequest{Limit: 4, Filter: new("n < 3 OR n >= 17")}
	require.Equal(t, []string{"key00", "key01", "key02", "key17"}, grpcKeyNames(grpcList(t, second, req)))

	req.StartKey = new("key17")
	require.Equal(t, []string{"key18", "key19"}, grpcKeyNames(grpcList(t, second, req)))
}

func TestGrpc_ExplainFilter(t *testing.T) {
	t.Parallel()

	first, second := newGrpcClient(t, firstInstance), newGrpcClient(t, secondInstance)
	version := grpcSet(t, first,
		&morodbv1.KVSet{Key: "admin", Change: &morodbv1.KVSet_Value{Value: []byte(`{"age":30,"role":"admin"}`)}},
		&morodbv1.KVSet{Key: "user", Change: &morodbv1.KVSet_Value{Value: []byte(`{"age":30,"role":"user"}`)}},
	)

	for _, reVerify := range []bool{false, true} {
		res, err := second.ExplainFilterKVs(t.Context(), &morodbv1.ExplainFilterKVsRequest{
			Filter:         `age > 18 AND role = "admin"`,
			Keys:           grpcKeys(t, "admin", "user", "missing"),
			ReVerifyLatest: reVerify,
		})
		require.NoError(t, err)
		require.Len(t, res.GetValues(), 2)

		traces := lo.KeyBy(res.GetValues(), func(item *morodbv1.TracedKV) string {
			return item.GetValue().GetKey()
		})
		requireGrpcKV(t, traces["admin"].GetValue(), "admin", version, `{"age":30,"role":"admin"}`)
		requireGrpcKV(t, traces["user"].GetValue(), "user", version, `{"age":30,"role":"user"}`)
		require.True(t, traces["admin"].GetTrace().GetPass())

		// each condition has its own result
		trace := traces["user"].GetTrace()
		require.Equal(t, "AND", trace.GetLabel())
		require.False(t, trace.GetPass())
		require.Len(t, trace.GetChildren(), 2)
		require.Contains(t, trace.GetChildren()[0].GetLabel(), "age")
		require.True(t, trace.GetChildren()[0].GetPass())
		require.Contains(t, trace.GetChildren()[1].GetLabel(), "role")
		require.False(t, trace.GetChildren()[1].GetPass())
		require.NotEmpty(t, trace.GetChildren()[1].GetProps())
	}
}

func TestGrpc_List_KeyWithInvalidUtf8WrittenOverHttp(t *testing.T) {
	t.Parallel()

	client := newGrpcClient(t, firstInstance)

	res := newPostRequest(t, firstInstance, "/kvs/set/"+keyspaceName(t)+"/%FF", []byte(`{"n":1}`))
	require.Contains(t, []int{http.StatusOK, http.StatusBadRequest}, res.StatusCode, dumpBody(t, res))

	grpcSetKey(t, client, "valid", `{"n":2}`)

	kvs, err := grpcTryList(t, client, &morodbv1.ListKVsRequest{Keyspace: keyspaceName(t)})
	require.NoError(t, err, "the listing failed on the key written over HTTP")
	require.Contains(t, grpcKeyNames(kvs), "valid")
}
