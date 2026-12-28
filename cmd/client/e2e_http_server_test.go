package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"

	"github.com/0xB1a60/morodb/cmd/client/http/mcp"
)

func TestHealth(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/readyz", "/healthz"} {
		res := newGetRequest(t, firstInstance, path)
		requireStatus(t, res, http.StatusOK)
		require.JSONEq(t, `{"status":"ok"}`, dumpBody(t, res))
	}
}

func TestRouting(t *testing.T) {
	t.Parallel()

	requireStatus(t, newGetRequest(t, firstInstance, "/unknown"), http.StatusNotFound)
	requireStatus(t, newDeleteRequest(t, firstInstance, "/kvs/get/a/b"), http.StatusMethodNotAllowed)
}

func TestSwagger(t *testing.T) {
	t.Parallel()

	res := newGetRequest(t, firstInstance, "/swagger/index.html")
	requireStatus(t, res, http.StatusOK)
	require.Contains(t, res.Header.Get("Content-Type"), "text/html")
}

func TestSwagger_Doc(t *testing.T) {
	t.Parallel()

	res := newGetRequest(t, firstInstance, "/swagger/doc.json")
	requireStatus(t, res, http.StatusOK)
	require.Contains(t, dumpBody(t, res), "/kvs/get/{keyspace}/{key}")
}

func TestUI(t *testing.T) {
	t.Parallel()

	// redirected to the directory, relatively so that it also works behind a proxy which serves the API under a path
	res := newGetRequest(t, firstInstance, "/ui")
	requireStatus(t, res, http.StatusOK)
	require.Equal(t, "/ui/", res.Request.URL.Path)
	require.Contains(t, res.Header.Get("Content-Type"), "text/html")
	require.Contains(t, res.Header.Get("Content-Security-Policy"), "default-src 'self'")
	require.Equal(t, "nosniff", res.Header.Get("X-Content-Type-Options"))
	require.Contains(t, dumpBody(t, res), `src="js/main.js"`)

	for path, contentType := range map[string]string{
		"/ui/app.css":     "text/css",
		"/ui/js/main.js":  "javascript",
		"/ui/js/api.js":   "javascript",
		"/ui/js/watch.js": "javascript",
	} {
		res = newGetRequest(t, firstInstance, path)
		requireStatus(t, res, http.StatusOK)
		require.Contains(t, res.Header.Get("Content-Type"), contentType, path)
		require.Equal(t, "no-cache", res.Header.Get("Cache-Control"), path)
	}

	requireStatus(t, newGetRequest(t, firstInstance, "/ui/unknown.js"), http.StatusNotFound)
}

func TestServer_HttpOnly(t *testing.T) {
	t.Parallel()

	endpoint := startIsolatedApp(t, "http-only", map[string]string{
		"MORODB_HTTP_MCP_ENABLED":          "false",
		"MORODB_HTTP_SWAGGER_DOCS_ENABLED": "false",
		"MORODB_HTTP_UI_ENABLED":           "false",
	})

	for path, status := range map[string]int{
		"/readyz":             http.StatusOK,
		"/keyspaces":          http.StatusOK,
		"/swagger/index.html": http.StatusNotFound,
		mcp.Path:              http.StatusNotFound,
		"/ui/":                http.StatusNotFound,
	} {
		requireStatus(t, newEndpointRequest(t, endpoint, http.MethodGet, path, nil, nil), status)
	}
}

// a watch never ends on its own, so it must not block the shutdown
func TestServer_HttpShutdown(t *testing.T) {
	t.Parallel()

	container, endpoint, err := startApp(t.Context(), "http-shutdown", map[string]string{
		"MORODB_OBJECT_STORAGE_BUCKET_NAME": "testbucket-http-shutdown",
	})
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err)

	sse := newEndpointRequest(t, endpoint, http.MethodGet, "/kvs/watch/default", nil, nil)
	requireStatus(t, sse, http.StatusOK)

	conn, _, err := websocket.Dial(t.Context(), strings.Replace(endpoint, "http", "ws", 1)+"/kvs/watch/default", nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()

	closed := make(chan error, 1)
	go func() {
		_, _, readErr := conn.Read(t.Context())
		closed <- readErr
	}()

	// less than the graceful timeout of the server
	start := time.Now()
	require.NoError(t, container.Stop(t.Context(), new(time.Minute)))
	require.Less(t, time.Since(start), 12*time.Second)

	require.Empty(t, dumpBody(t, sse))
	require.Equal(t, websocket.StatusGoingAway, websocket.CloseStatus(<-closed))

	state, err := container.State(t.Context())
	require.NoError(t, err)
	require.Zero(t, state.ExitCode)
}

// mcp is served by the HTTP server, so it cannot be enabled without it
func TestServer_McpSettings(t *testing.T) {
	t.Parallel()

	endpoint := startIsolatedApp(t, "mcp-settings", map[string]string{})

	session := connectMcp(t, endpoint)

	// an empty database
	require.Empty(t, callTool[mcp.ListKeyspacesOutput](t, session, "list_keyspaces", nil).Keyspaces)

	// other tests depend on the settings of the shared instances
	settings := callTool[mcp.SettingsOutput](t, session, "get_settings", nil)
	require.Equal(t, mcp.SettingsOutput{Compression: true, BlockIndex: true}, settings)

	require.Contains(t, callToolErr(t, session, "set_settings", mcp.SetSettingsInput{Compression: new(true)}), "compression is already")

	first := callTool[mcp.VersionOutput](t, session, "set_settings", mcp.SetSettingsInput{Compression: new(false)})
	settings.NextCompression = new(false)
	require.Equal(t, settings, callTool[mcp.SettingsOutput](t, session, "get_settings", nil))

	second := callTool[mcp.VersionOutput](t, session, "set_settings", mcp.SetSettingsInput{BlockIndex: new(false)})
	require.Greater(t, second.Version, first.Version)
	settings.NextBlockIndex = new(false)
	require.Equal(t, settings, callTool[mcp.SettingsOutput](t, session, "get_settings", nil))

	require.Contains(t, callToolErr(t, session, "set_settings", mcp.SetSettingsInput{Compression: new(false)}), "next compression is already")

	// the current value cancels the pending change
	callTool[mcp.VersionOutput](t, session, "set_settings", mcp.SetSettingsInput{Compression: new(true)})
	settings.NextCompression = nil
	require.Equal(t, settings, callTool[mcp.SettingsOutput](t, session, "get_settings", nil))
}

// startIsolatedApp runs an instance with its own database and returns its endpoint
func startIsolatedApp(t *testing.T, name string, env map[string]string) string {
	env["MORODB_OBJECT_STORAGE_BUCKET_NAME"] = "testbucket-" + name

	container, endpoint, err := startApp(t.Context(), name, env)
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err)
	return endpoint
}
