package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
	lmcp "github.com/0xB1a60/morodb/cmd/client/http/mcp"
	"github.com/0xB1a60/morodb/pkg/morodb/writetimestamp"
)

func newMcpSession(t *testing.T, si serverInstance) *mcp.ClientSession {
	t.Helper()
	return connectMcp(t, instanceEndpoint(si))
}

func connectMcp(t *testing.T, endpoint string) *mcp.ClientSession {
	t.Helper()

	session, err := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint + lmcp.Path}, nil)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, session.Close())
	})
	return session
}

func callTool[T any](t *testing.T, session *mcp.ClientSession, name string, args any) T {
	t.Helper()
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)

	text := res.Content[0].(*mcp.TextContent).Text
	require.False(t, res.IsError, text)

	var out T
	require.NoError(t, sonic.Unmarshal([]byte(text), &out))
	return out
}

func callToolErr(t *testing.T, session *mcp.ClientSession, name string, args any) string {
	t.Helper()
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.True(t, res.IsError)
	return res.Content[0].(*mcp.TextContent).Text
}

func TestMcp_SetGetExist(t *testing.T) {
	t.Parallel()

	first := newMcpSession(t, firstInstance)
	second := newMcpSession(t, secondInstance)

	ks := keyspaceName(t)
	// larger than what float64 can represent
	value := []byte(`{"big":9007199254740993,"name":"a"}`)

	set := callTool[lmcp.VersionOutput](t, first, "set_kvs", lmcp.SetKVsInput{
		Values: []lmcp.KVSet{
			{Keyspace: ks, Key: "k1", Value: value, ExpectedVersion: new(uint64(0))},
			{Keyspace: ks, Key: "k2", Value: value, ExpiresAt: &lmcp.ExpiresAt{TTL: new(uint64(3600))}},
		},
	})

	keys := lmcp.KeysInput{
		Keys:           []lmcp.Key{{Keyspace: ks, Key: "k1"}, {Keyspace: ks, Key: "k2"}, {Keyspace: ks, Key: "missing"}},
		ReVerifyLatest: true,
	}
	get := callTool[lmcp.GetKVsOutput](t, second, "get_kvs", keys)
	require.Len(t, get.Values, 2)
	require.Equal(t, "k1", get.Values[0].Key)
	require.Equal(t, string(value), string(get.Values[0].Value))
	require.Equal(t, set.Version, get.Values[0].Version)
	require.Nil(t, get.Values[0].ExpiresAt)
	require.WithinDuration(t, time.Now().Add(time.Hour), *get.Values[1].ExpiresAt, 5*time.Minute)

	// version mismatch
	require.NotEmpty(t, callToolErr(t, first, "set_kvs", lmcp.SetKVsInput{
		Values: []lmcp.KVSet{{Keyspace: ks, Key: "k1", Value: value, ExpectedVersion: new(uint64(0))}},
	}))

	callTool[lmcp.VersionOutput](t, first, "set_kvs", lmcp.SetKVsInput{
		Values: []lmcp.KVSet{{Keyspace: ks, Key: "k1", IsDeleted: true, ExpectedVersion: &set.Version}},
	})

	exist := callTool[lmcp.ExistKVsOutput](t, second, "exist_kvs", keys)
	require.Len(t, exist.Keys, 1)
	require.Equal(t, "k2", exist.Keys[0].Key)

	keyspaces := callTool[lmcp.ListKeyspacesOutput](t, second, "list_keyspaces", lmcp.ListKeyspacesInput{ReVerifyLatest: true})
	require.Contains(t, keyspaces.Keyspaces, ks)
}

func TestMcp_ListAndExplain(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	ks := keyspaceName(t)

	in := lmcp.SetKVsInput{}
	for i := range 5 {
		in.Values = append(in.Values, lmcp.KVSet{
			Keyspace: ks,
			Key:      fmt.Sprintf("k%d", i),
			Value:    []byte(fmt.Sprintf(`{"n":%d}`, i)),
		})
	}
	callTool[lmcp.VersionOutput](t, session, "set_kvs", in)

	for _, tool := range []string{"new_snapshot_read", "new_snapshot_freeze"} {
		snapshot := callTool[lmcp.Snapshot](t, session, tool, nil)
		require.NotEmpty(t, snapshot.Id)
		require.Equal(t, tool == "new_snapshot_freeze", snapshot.Frozen)

		// not visible in the snapshot
		newKey := "k9_" + tool
		callTool[lmcp.VersionOutput](t, session, "set_kvs", lmcp.SetKVsInput{
			Values: []lmcp.KVSet{{Keyspace: ks, Key: newKey, Value: []byte(`{"n":9}`)}},
		})

		var keys []string
		list := lmcp.ListKVsInput{Keyspace: ks, Limit: 2, Filter: "n >= 1 AND n < 9", Snapshot: &snapshot}
		for {
			page := callTool[lmcp.ListKVsOutput](t, session, "list_kvs", list)
			for _, kv := range page.Values {
				keys = append(keys, kv.Key)
			}
			if page.NextStartKey == nil {
				break
			}
			list.StartKey = *page.NextStartKey
		}
		require.Equal(t, []string{"k1", "k2", "k3", "k4"}, keys)

		all := callTool[lmcp.ListKVsOutput](t, session, "list_kvs", lmcp.ListKVsInput{Keyspace: ks, Snapshot: &snapshot})
		for _, kv := range all.Values {
			require.NotEqual(t, newKey, kv.Key)
		}

		if !snapshot.Frozen {
			require.Equal(t, snapshot, callTool[lmcp.Snapshot](t, session, "get_snapshot_read", lmcp.SnapshotIdInput{
				Id: snapshot.Id,
			}))
			continue
		}

		require.Equal(t, snapshot, callTool[lmcp.Snapshot](t, session, "get_snapshot_freeze", lmcp.SnapshotIdInput{Id: snapshot.Id}))

		remove := lmcp.SnapshotIdInput{Id: snapshot.Id}
		callTool[lmcp.EmptyOutput](t, session, "remove_snapshot_freeze", remove)
		require.Contains(t, callToolErr(t, session, "remove_snapshot_freeze", remove), "not found")
	}

	explain := callTool[lmcp.ExplainFilterKVsOutput](t, session, "explain_filter_kvs", lmcp.ExplainFilterKVsInput{
		Filter: "n > 1",
		Keys:   []lmcp.Key{{Keyspace: ks, Key: "k1"}, {Keyspace: ks, Key: "k2"}},
	})
	require.Len(t, explain.Values, 2)
	for _, kv := range explain.Values {
		require.Equal(t, kv.Key == "k2", kv.Trace.Pass)
	}
}

func TestMcp_Settings(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)

	// settings are shared by all tests, so do not change them, TestServer_McpSettings does it on its own database
	callTool[lmcp.SettingsOutput](t, session, "get_settings", nil)
	require.NotEmpty(t, callToolErr(t, session, "set_settings", lmcp.SetSettingsInput{}))
}

func TestMcp_Server(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	require.Contains(t, session.InitializeResult().Instructions, "morodb")

	res, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.NotEmpty(t, res.Tools)

	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	require.ElementsMatch(t, []string{
		"list_keyspaces", "exist_kvs", "get_kvs", "list_kvs", "set_kvs", "explain_filter_kvs",
		"new_snapshot_read", "get_snapshot_read", "new_snapshot_freeze", "get_snapshot_freeze", "remove_snapshot_freeze",
		"get_settings", "set_settings",
	}, names)

	// clients use the hints to decide when to ask for a permission
	writeTools := []string{"set_kvs", "new_snapshot_freeze", "get_snapshot_freeze", "remove_snapshot_freeze", "set_settings"}
	for _, tool := range res.Tools {
		require.NotEmpty(t, tool.Description, tool.Name)
		require.NotNil(t, tool.Annotations, tool.Name)
		require.Equal(t, !slices.Contains(writeTools, tool.Name), tool.Annotations.ReadOnlyHint, tool.Name)
		require.NotNil(t, tool.Annotations.DestructiveHint, tool.Name)
		require.Equal(t, tool.Name == "set_kvs", *tool.Annotations.DestructiveHint, tool.Name)
	}

	_, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "unknown"})
	require.ErrorContains(t, err, "unknown tool")
}

func TestMcp_Transport(t *testing.T) {
	t.Parallel()

	// stateless, so there is no stream to open
	res := newGetRequest(t, firstInstance, lmcp.Path)
	requireStatus(t, res, http.StatusMethodNotAllowed)

	// a website must not be able to use the database through the browser of a user
	for name, value := range map[string]string{
		"Sec-Fetch-Site": "cross-site",
		"Origin":         "https://example.com",
	} {
		res = newRequest(t, firstInstance, http.MethodPost, lmcp.Path, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), map[string]string{
			"Content-Type": "application/json",
			"Accept":       "application/json, text/event-stream",
			name:           value,
		})
		requireStatus(t, res, http.StatusForbidden)
	}
}

// both APIs work with the same data
func TestMcp_Http(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, secondInstance)
	ks := keyspaceName(t)

	version := setKV(t, firstInstance, "http", map[string]any{"from": "http"})
	get := callTool[lmcp.GetKVsOutput](t, session, "get_kvs", lmcp.KeysInput{Keys: []lmcp.Key{{Keyspace: ks, Key: "http"}}})
	require.Len(t, get.Values, 1)
	require.Equal(t, version, get.Values[0].Version)
	require.JSONEq(t, `{"from":"http"}`, string(get.Values[0].Value))

	// bigger than the default limit of the sdk (4MB)
	value := toJson(t, map[string]any{"v": strings.Repeat("a", 5<<20)})
	set := callTool[lmcp.VersionOutput](t, session, "set_kvs", lmcp.SetKVsInput{
		Values: []lmcp.KVSet{{Keyspace: ks, Key: "mcp", Value: value}},
	})

	res := newGetRequest(t, firstInstance, kvPath(t, "get", "mcp"))
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, fmt.Sprint(set.Version), res.Header.Get(endpoints.VersionHeader))
	// not require.Equal, as it would print both values
	require.Equal(t, string(value), dumpBody(t, res))
}

func TestMcp_SetAtomic(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	ks := keyspaceName(t)
	value := []byte(`{"n":1}`)

	in := lmcp.SetKVsInput{Values: []lmcp.KVSet{
		{Keyspace: ks, Key: "a", Value: value},
		{Keyspace: ks + "_other", Key: "a", Value: value},
		{Keyspace: ks, Key: "b", Value: value, ExpectedVersion: new(uint64(1))},
	}}
	keys := lmcp.KeysInput{Keys: []lmcp.Key{{Keyspace: ks, Key: "a"}, {Keyspace: ks + "_other", Key: "a"}, {Keyspace: ks, Key: "b"}}}

	// a single mismatch rejects all changes
	require.Contains(t, callToolErr(t, session, "set_kvs", in), "does not exist")
	require.Empty(t, callTool[lmcp.ExistKVsOutput](t, session, "exist_kvs", keys).Keys)

	in.Values[2].ExpectedVersion = new(uint64(0))
	version := callTool[lmcp.VersionOutput](t, session, "set_kvs", in).Version

	exist := callTool[lmcp.ExistKVsOutput](t, session, "exist_kvs", keys)
	require.Len(t, exist.Keys, 3)
	for _, key := range exist.Keys {
		require.Equal(t, version, key.Version)
	}

	require.Contains(t, callToolErr(t, session, "set_kvs", in), "already exists")
}

func TestMcp_SetBatch(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	ks := keyspaceName(t)

	in := lmcp.SetKVsInput{
		Values: []lmcp.KVSet{{Keyspace: ks, Key: "key", Value: []byte(`{"n":1}`)}},
		Batch:  true,
	}
	version := callTool[lmcp.VersionOutput](t, session, "set_kvs", in).Version

	get := callTool[lmcp.GetKVsOutput](t, newMcpSession(t, secondInstance), "get_kvs", lmcp.KeysInput{Keys: []lmcp.Key{{Keyspace: ks, Key: "key"}}})
	require.Len(t, get.Values, 1)
	require.Equal(t, version, get.Values[0].Version)

	in.Values[0].ExpectedVersion = &version
	require.Contains(t, callToolErr(t, session, "set_kvs", in), "batch does not support")
}

func TestMcp_SetExpiresAtAndWriteTimestamp(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	ks := keyspaceName(t)
	value := []byte(`{"n":1}`)
	expiresAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	callTool[lmcp.VersionOutput](t, session, "set_kvs", lmcp.SetKVsInput{Values: []lmcp.KVSet{
		{Keyspace: ks, Key: "past", Value: value, ExpiresAt: &lmcp.ExpiresAt{Time: new(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))}},
		{Keyspace: ks, Key: "time", Value: value, ExpiresAt: &lmcp.ExpiresAt{Time: &expiresAt}},
		{Keyspace: ks, Key: "timestamp", Value: toJson(t, map[string]any{"at": writetimestamp.Build()})},
	}})

	list := callTool[lmcp.ListKVsOutput](t, newMcpSession(t, secondInstance), "list_kvs", lmcp.ListKVsInput{Keyspace: ks})
	require.Len(t, list.Values, 2)

	require.Equal(t, "time", list.Values[0].Key)
	require.NotNil(t, list.Values[0].ExpiresAt)
	require.WithinDuration(t, expiresAt, *list.Values[0].ExpiresAt, 0)

	require.Equal(t, "timestamp", list.Values[1].Key)
	var written struct {
		At time.Time `json:"at"`
	}
	require.NoError(t, sonic.Unmarshal(list.Values[1].Value, &written))
	require.WithinDuration(t, time.Now(), written.At, 5*time.Minute)
}

func TestMcp_ListLimit(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	ks := keyspaceName(t)

	empty := callTool[lmcp.ListKVsOutput](t, session, "list_kvs", lmcp.ListKVsInput{Keyspace: ks})
	require.Empty(t, empty.Values)
	require.Nil(t, empty.NextStartKey)

	in := lmcp.SetKVsInput{}
	for i := range 101 {
		in.Values = append(in.Values, lmcp.KVSet{Keyspace: ks, Key: fmt.Sprintf("k%03d", i), Value: []byte(`{}`)})
	}
	callTool[lmcp.VersionOutput](t, session, "set_kvs", in)

	// 100 is the default
	page := callTool[lmcp.ListKVsOutput](t, session, "list_kvs", lmcp.ListKVsInput{Keyspace: ks})
	require.Len(t, page.Values, 100)
	require.NotNil(t, page.NextStartKey)
	require.Equal(t, "k099", *page.NextStartKey)

	page = callTool[lmcp.ListKVsOutput](t, session, "list_kvs", lmcp.ListKVsInput{Keyspace: ks, StartKey: *page.NextStartKey})
	require.Len(t, page.Values, 1)
	require.Equal(t, "k100", page.Values[0].Key)
	require.Nil(t, page.NextStartKey)

	page = callTool[lmcp.ListKVsOutput](t, session, "list_kvs", lmcp.ListKVsInput{Keyspace: ks, Limit: 1000})
	require.Len(t, page.Values, 101)
	require.Nil(t, page.NextStartKey)
}

// a snapshot can be used on any instance, but it is frozen on each one that used it
func TestMcp_SnapshotOnOtherInstance(t *testing.T) {
	t.Parallel()

	first := newMcpSession(t, firstInstance)
	second := newMcpSession(t, secondInstance)
	ks := keyspaceName(t)

	setKV(t, firstInstance, "key", map[string]any{"n": 1})
	read := callTool[lmcp.Snapshot](t, first, "new_snapshot_read", nil)
	freeze := callTool[lmcp.Snapshot](t, first, "new_snapshot_freeze", nil)

	setKV(t, firstInstance, "key", map[string]any{"n": 2})
	setKV(t, firstInstance, "new", map[string]any{"n": 2})

	for _, snapshot := range []lmcp.Snapshot{read, freeze} {
		list := callTool[lmcp.ListKVsOutput](t, second, "list_kvs", lmcp.ListKVsInput{Keyspace: ks, Snapshot: &snapshot})
		require.Len(t, list.Values, 1)
		require.Equal(t, `{"n":1}`, string(list.Values[0].Value))
	}

	for _, session := range []*mcp.ClientSession{first, second} {
		callTool[lmcp.EmptyOutput](t, session, "remove_snapshot_freeze", lmcp.SnapshotIdInput{Id: freeze.Id})
	}
}

func TestMcp_ExplainTrace(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	ks := keyspaceName(t)
	setKV(t, firstInstance, "key", map[string]any{"n": 5, "name": strings.Repeat("a", 30)})

	explain := callTool[lmcp.ExplainFilterKVsOutput](t, session, "explain_filter_kvs", lmcp.ExplainFilterKVsInput{
		Filter: fmt.Sprintf(`n > 1 AND name = "%sb"`, strings.Repeat("a", 30)),
		Keys:   []lmcp.Key{{Keyspace: ks, Key: "key"}, {Keyspace: ks, Key: "missing"}},
	})
	require.Len(t, explain.Values, 1)

	trace := explain.Values[0].Trace
	require.False(t, trace.Pass)
	require.Len(t, trace.Children, 2)
	require.True(t, trace.Children[0].Pass)
	require.False(t, trace.Children[1].Pass)

	props := strings.Join(trace.Children[1].Props, " ")
	require.Contains(t, props, "Expected:")
	require.Contains(t, props, "Actual:")
	require.NotContains(t, props, "\x1b", "terminal colors must be removed")
}

// the validation of the tools themselves is covered by the unit tests, these errors come from the database
func TestMcp_InvalidInput(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	value := []byte(`{}`)

	set := func(values ...lmcp.KVSet) lmcp.SetKVsInput {
		return lmcp.SetKVsInput{Values: values}
	}

	for _, tc := range []struct {
		name     string
		tool     string
		args     any
		expected string
	}{
		{"get no keys", "get_kvs", lmcp.KeysInput{Keys: []lmcp.Key{}}, "at least 1 key"},
		{"get duplicate", "get_kvs", lmcp.KeysInput{Keys: []lmcp.Key{{Keyspace: "a", Key: "b"}, {Keyspace: "a", Key: "b"}}}, "duplicate key"},
		{"exist no keyspace", "exist_kvs", lmcp.KeysInput{Keys: []lmcp.Key{{Key: "b"}}}, "invalid keyspace"},
		{"explain no keys", "explain_filter_kvs", lmcp.ExplainFilterKVsInput{Filter: "n = 1", Keys: []lmcp.Key{}}, "at least 1 key"},
		{"list no keyspace", "list_kvs", lmcp.ListKVsInput{}, "invalid keyspace"},
		{"unknown argument", "list_kvs", map[string]any{"keyspace": "a", "unknown": 1}, "validating"},

		{"set nothing", "set_kvs", lmcp.SetKVsInput{Values: []lmcp.KVSet{}}, "at least one key"},
		{"set no value", "set_kvs", set(lmcp.KVSet{Keyspace: "a", Key: "b"}), "invalid value"},
		{"set duplicate", "set_kvs", set(lmcp.KVSet{Keyspace: "a", Key: "b", Value: value}, lmcp.KVSet{Keyspace: "a", Key: "b", Value: value}), "duplicate key"},
		{"set empty expiry", "set_kvs", set(lmcp.KVSet{Keyspace: "a", Key: "b", Value: value, ExpiresAt: &lmcp.ExpiresAt{}}), "time or ttl is required"},
		{"set zero ttl", "set_kvs", set(lmcp.KVSet{Keyspace: "a", Key: "b", Value: value, ExpiresAt: &lmcp.ExpiresAt{TTL: new(uint64(0))}}), "ttl must be bigger than 0"},
		{"delete with value", "set_kvs", set(lmcp.KVSet{Keyspace: "a", Key: "b", Value: value, IsDeleted: true}), "value must not be set"},
		{"delete new", "set_kvs", set(lmcp.KVSet{Keyspace: "a", Key: "b", IsDeleted: true, ExpectedVersion: new(uint64(0))}), "must be greater than zero"},

		{"snapshot no id", "get_snapshot_read", lmcp.SnapshotIdInput{}, "id must not be empty"},
		{"snapshot invalid", "get_snapshot_read", lmcp.SnapshotIdInput{Id: "unknown"}, "invalid id"},
		{"list snapshot no id", "list_kvs", lmcp.ListKVsInput{Keyspace: "a", Snapshot: &lmcp.Snapshot{Frozen: true}}, "snapshot id must not be empty"},
		{"list snapshot invalid", "list_kvs", lmcp.ListKVsInput{Keyspace: "a", Snapshot: &lmcp.Snapshot{Id: "unknown"}}, "invalid id"},
		{"freeze no id", "get_snapshot_freeze", lmcp.SnapshotIdInput{}, "id must not be empty"},
		{"freeze invalid", "get_snapshot_freeze", lmcp.SnapshotIdInput{Id: "unknown"}, "invalid id"},
		{"list freeze invalid", "list_kvs", lmcp.ListKVsInput{Keyspace: "a", Snapshot: &lmcp.Snapshot{Id: "unknown", Frozen: true}}, "invalid id"},
		{"freeze unknown", "remove_snapshot_freeze", lmcp.SnapshotIdInput{Id: "unknown"}, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, callToolErr(t, session, tc.tool, tc.args), tc.expected)
		})
	}
}

func TestMcp_SetExpectedPrecondition(t *testing.T) {
	t.Parallel()

	session := newMcpSession(t, firstInstance)
	in := lmcp.SetKVsInput{Values: []lmcp.KVSet{
		{Keyspace: keyspaceName(t), Key: "key", Value: []byte(`{"n":2}`), ExpectedPrecondition: new("n = 1")},
	}}

	require.Contains(t, callToolErr(t, session, "set_kvs", in), "does not exist")
	setKV(t, firstInstance, "key", map[string]any{"n": 1})
	callTool[lmcp.VersionOutput](t, session, "set_kvs", in)
	require.Contains(t, callToolErr(t, session, "set_kvs", in), "does not match")

	in.Values[0].ExpectedPrecondition = new("n >")
	require.Contains(t, callToolErr(t, session, "set_kvs", in), "invalid expected_precondition")
}
