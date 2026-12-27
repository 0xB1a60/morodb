package endpoints

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type watchDb struct {
	morodb.Database

	results []types.WatchResult
	err     error

	cfg morodb.WatchConfig
}

func (d *watchDb) WatchKVs(_ context.Context, _ types.WatchFilter, opts ...morodb.WatchOption) (<-chan types.WatchResult, error) {
	d.cfg = primitive.OptsToCfg[morodb.WatchConfig](opts...)
	if d.err != nil {
		return nil, d.err
	}

	ch := make(chan types.WatchResult, len(d.results))
	for _, result := range d.results {
		ch <- result
	}
	close(ch)
	return ch, nil
}

func serve(t *testing.T, db *watchDb) string {
	t.Helper()

	e := echo.New()
	New(db).Register(e)
	server := httptest.NewServer(e)
	t.Cleanup(server.Close)
	return server.URL + "/kvs/watch/default/key"
}

func getSSE(t *testing.T, url string, headers map[string]string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	for name, value := range headers {
		req.Header.Set(name, value)
	}

	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()

	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(body)
}

func dialWebsocket(t *testing.T, url string, headers map[string]string) (*websocket.Conn, *http.Response, error) {
	t.Helper()

	header := http.Header{}
	for name, value := range headers {
		header.Set(name, value)
	}
	conn, res, err := websocket.Dial(t.Context(), strings.Replace(url, "http", "ws", 1), &websocket.DialOptions{HTTPHeader: header})
	if err == nil {
		t.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, res, err
}

func newSnapshotText(t *testing.T, version uint64) (types.SnapshotRead, string) {
	t.Helper()

	snapshot := types.NewSnapshotRead(version, time.Now().UTC().Truncate(time.Second))
	text, err := types.EncodeSnapshotRead(snapshot)
	require.NoError(t, err)
	return snapshot, text
}

func TestWatch_SnapshotIsSentAfterTheValues(t *testing.T) {
	t.Parallel()

	first, firstText := newSnapshotText(t, 1)
	second, secondText := newSnapshotText(t, 2)
	db := &watchDb{results: []types.WatchResult{
		{Values: []types.WatchedKV{{Keyspace: "default", Key: "key", Version: 1, IsDeleted: true}}, Snapshot: &first},
		{Snapshot: &second},
	}}
	url := serve(t, db)
	const change = `{"keyspace":"default","key":"key","is_deleted":true,"version":1}`

	status, body := getSSE(t, url, nil)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, fmt.Sprintf("event: change\ndata: %s\n\nevent: snapshot\ndata: %s\n\nevent: snapshot\ndata: %s\n\n", change, firstText, secondText), body)

	conn, _, err := dialWebsocket(t, url, nil)
	require.NoError(t, err)
	for _, expected := range []string{"[" + change + "]", `{"snapshot":"` + firstText + `"}`, `{"snapshot":"` + secondText + `"}`} {
		_, msg, readErr := conn.Read(t.Context())
		require.NoError(t, readErr)
		require.Equal(t, expected, string(msg))
	}
}

func TestWatch_OptionsFromHeaders(t *testing.T) {
	t.Parallel()

	_, snapshot := newSnapshotText(t, 1)

	for name, tc := range map[string]struct {
		headers        map[string]string
		version        uint64
		includeInitial bool
	}{
		"none":     {},
		"snapshot": {headers: map[string]string{"X-SNAPSHOT": snapshot}, version: 1},
		"both": {
			headers: map[string]string{"X-SNAPSHOT": snapshot, "X-INCLUDE-INITIAL": "true"},
			version: 1, includeInitial: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			db := &watchDb{}
			url := serve(t, db)

			requireCfg := func() {
				t.Helper()
				require.Equal(t, tc.includeInitial, db.cfg.IncludeInitial)
				if tc.version == 0 {
					require.Nil(t, db.cfg.Snapshot)
					return
				}
				require.NotNil(t, db.cfg.Snapshot)
				require.Equal(t, tc.version, db.cfg.Snapshot.Version())
			}

			status, _ := getSSE(t, url, tc.headers)
			require.Equal(t, http.StatusOK, status)
			requireCfg()

			db.cfg = morodb.WatchConfig{}
			_, _, err := dialWebsocket(t, url, tc.headers)
			require.NoError(t, err)
			requireCfg()
		})
	}
}

func TestWatch_SnapshotErrors(t *testing.T) {
	t.Parallel()

	_, snapshot := newSnapshotText(t, 1)
	tooOld := &morodb.Error{Kind: morodb.KindUser, Err: fmt.Errorf("%w, version", morodb.ErrSnapshotTooOld)}
	headers := map[string]string{"X-SNAPSHOT": snapshot}

	url := serve(t, &watchDb{err: tooOld})
	status, body := getSSE(t, url, headers)
	require.Equal(t, http.StatusGone, status)
	require.Contains(t, body, "snapshot is too old")

	// before the upgrade
	_, res, err := dialWebsocket(t, url, headers)
	require.Error(t, err)
	require.Equal(t, http.StatusGone, res.StatusCode)

	status, body = getSSE(t, serve(t, &watchDb{}), map[string]string{"X-SNAPSHOT": "unknown"})
	require.Equal(t, http.StatusBadRequest, status)
	require.Contains(t, body, "parsing X-SNAPSHOT header: invalid snapshot")
}
