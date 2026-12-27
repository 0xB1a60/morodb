package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bytedance/sonic"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
)

type watchTestCase string

const (
	sseTestCase       watchTestCase = "sse"
	websocketTestCase watchTestCase = "websocket"
)

var testCases = []watchTestCase{
	sseTestCase,
	websocketTestCase,
}

const watchTimeout = time.Minute

// watcher collects the changes of the keyspace of a test
type watcher struct {
	keyspace string
	cancel   context.CancelFunc
	done     chan struct{}

	mu      sync.Mutex
	changes []endpoints.WatchKV
	// snapshot is the last one, only received when keys are watched
	snapshot string
	err      error

	// changes up to this version are not interesting to the test
	ignoreVersion uint64
}

// newWatcher starts watching path (with the query) and returns once changes are being received.
// There is no other signal for this: the SSE headers are sent with the first change, and the websocket handshake
// is completed before the subscription. So probeKey, which must be covered by the watch, is written until it is received.
func newWatcher(t *testing.T, tc watchTestCase, path string, probeKey string, probeValue any) *watcher {
	t.Helper()

	w := startWatcher(t, tc, firstInstance, path, nil)

	deadline := time.Now().Add(watchTimeout)
	for {
		version := setKV(t, firstInstance, probeKey, probeValue)

		for range 10 {
			if w.pending(t) != 0 {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.ignoreVersion = version
				return w
			}
			time.Sleep(100 * time.Millisecond)
		}
		require.True(t, time.Now().Before(deadline), "watch did not start")
	}
}

// startWatcher does not wait until changes are being received
func startWatcher(t *testing.T, tc watchTestCase, si serverInstance, path string, header http.Header) *watcher {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	w := &watcher{
		keyspace: keyspaceName(t),
		cancel:   cancel,
		done:     make(chan struct{}),
	}

	target := instanceEndpoint(si) + "/kvs/watch" + path
	go func() {
		defer close(w.done)

		var err error
		if tc == sseTestCase {
			err = w.readSSE(ctx, target, header)
		} else {
			err = w.readWebsocket(ctx, target, header)
		}

		// the test is done
		if ctx.Err() != nil {
			return
		}

		w.mu.Lock()
		defer w.mu.Unlock()
		w.err = fmt.Errorf("watch ended: %w", err)
	}()
	t.Cleanup(w.stop)
	return w
}

func (w *watcher) stop() {
	w.cancel()
	<-w.done
}

func (w *watcher) readSSE(ctx context.Context, target string, header http.Header) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	for name, values := range header {
		req.Header[http.CanonicalHeaderKey(name)] = values
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status: %d", res.StatusCode)
	}
	if contentType := res.Header.Get("Content-Type"); contentType != "text/event-stream" {
		return fmt.Errorf("unexpected content type: %s", contentType)
	}

	var event string
	reader := bufio.NewReader(res.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		line = strings.TrimSuffix(line, "\n")

		if name, ok := strings.CutPrefix(line, "event: "); ok {
			event = name
			continue
		}

		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			if line != "" {
				return fmt.Errorf("unexpected line: %s", line)
			}
			event = ""
			continue
		}
		if event == "snapshot" {
			w.setSnapshot(data)
			continue
		}
		if event != "change" {
			return fmt.Errorf("unexpected event %q: %s", event, data)
		}

		var change endpoints.WatchKV
		if err = sonic.Unmarshal([]byte(data), &change); err != nil {
			return fmt.Errorf("parsing %s: %w", data, err)
		}
		w.add(change)
	}
}

func (w *watcher) readWebsocket(ctx context.Context, target string, header http.Header) error {
	conn, _, err := websocket.Dial(ctx, strings.Replace(target, "http", "ws", 1), &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()

	// a message contains all changes since the last one, so it can be bigger than the default limit
	conn.SetReadLimit(-1)

	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return err
		}

		if msg[0] == '{' {
			var res endpoints.WatchSnapshot
			if err = sonic.Unmarshal(msg, &res); err != nil {
				return fmt.Errorf("parsing %s: %w", msg, err)
			}
			if res.Snapshot == "" {
				return fmt.Errorf("unexpected message: %s", msg)
			}
			w.setSnapshot(res.Snapshot)
			continue
		}

		var changes []endpoints.WatchKV
		if err = sonic.Unmarshal(msg, &changes); err != nil {
			return fmt.Errorf("parsing %s: %w", msg, err)
		}
		w.add(changes...)
	}
}

func (w *watcher) setSnapshot(snapshot string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.snapshot = snapshot
}

func (w *watcher) add(changes ...endpoints.WatchKV) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, change := range changes {
		// watching everything includes the changes of other tests
		if change.Keyspace == w.keyspace {
			w.changes = append(w.changes, change)
		}
	}
}

// take waits for exactly the expected number of changes and returns them by key
func (w *watcher) take(t *testing.T, expected int) map[string]endpoints.WatchKV {
	t.Helper()

	deadline := time.Now().Add(watchTimeout)
	for w.pending(t) < expected && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	result := make(map[string]endpoints.WatchKV, expected)
	for _, change := range w.changes {
		if change.Version > w.ignoreVersion {
			require.NotContains(t, result, change.Key)
			result[change.Key] = change
		}
	}
	require.Len(t, result, expected)
	w.changes = nil
	return result
}

// pending is the number of changes after the ignored ones, which can be received late
func (w *watcher) pending(t *testing.T) int {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()

	require.NoError(t, w.err)
	count := 0
	for _, change := range w.changes {
		if change.Version > w.ignoreVersion {
			count++
		}
	}
	return count
}

func requireChange(t *testing.T, change endpoints.WatchKV, version uint64, value string) {
	t.Helper()
	require.Equal(t, keyspaceName(t), change.Keyspace)
	require.Equal(t, version, change.Version)
	require.False(t, change.IsDeleted)
	require.Equal(t, value, string(change.Value))
}

func requireDeleted(t *testing.T, change endpoints.WatchKV, version uint64) {
	t.Helper()
	require.Equal(t, keyspaceName(t), change.Keyspace)
	require.Equal(t, version, change.Version)
	require.True(t, change.IsDeleted)
	require.Empty(t, change.Value)
}

func forEachTransport(t *testing.T, test func(t *testing.T, tc watchTestCase)) {
	t.Parallel()

	for _, testCase := range testCases {
		t.Run(string(testCase), func(t *testing.T) {
			t.Parallel()
			test(t, testCase)
		})
	}
}

func TestWatch_Keyspace(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		w := newWatcher(t, tc, "/"+keyspaceName(t), "probe", map[string]any{"n": 0})

		versions := make(map[string]uint64, 10)
		for i := range 10 {
			key := fmt.Sprintf("key%d", i)
			// both the changes of this instance and of others are received
			versions[key] = setKV(t, serverInstance(i%2), key, map[string]any{"key": key})

			// spread the changes over multiple messages
			if i%4 == 0 {
				time.Sleep(time.Second)
			}
		}

		changes := w.take(t, 10)
		for key, version := range versions {
			requireChange(t, changes[key], version, fmt.Sprintf(`{"key":"%s"}`, key))
			require.Nil(t, changes[key].ExpiresAt)
		}

		for i := range 5 {
			key := fmt.Sprintf("key%d", i)
			versions[key] = deleteKV(t, secondInstance, key)
		}

		for key, change := range w.take(t, 5) {
			requireDeleted(t, change, versions[key])
		}
	})
}

func TestWatch_Key(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		w := newWatcher(t, tc, "/"+keyspaceName(t)+"/key", "key", map[string]any{"n": 0})

		setKV(t, firstInstance, "other", map[string]any{"n": 1})
		version := setKV(t, secondInstance, "key", map[string]any{"n": 1})
		requireChange(t, w.take(t, 1)["key"], version, `{"n":1}`)

		version = deleteKV(t, firstInstance, "key")
		requireDeleted(t, w.take(t, 1)["key"], version)

		version = setKV(t, firstInstance, "key", map[string]any{"n": 2})
		requireChange(t, w.take(t, 1)["key"], version, `{"n":2}`)
	})
}

func TestWatch_QueryParams(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		ks := keyspaceName(t)
		w := newWatcher(t, tc, fmt.Sprintf("?%s=first&%s=second", ks, ks), "first", map[string]any{"n": 0})

		setKV(t, firstInstance, "third", map[string]any{"n": 3})
		first := setKV(t, secondInstance, "first", map[string]any{"n": 1})
		second := setKV(t, firstInstance, "second", map[string]any{"n": 2})

		changes := w.take(t, 2)
		requireChange(t, changes["first"], first, `{"n":1}`)
		requireChange(t, changes["second"], second, `{"n":2}`)

		setKV(t, firstInstance, "third", map[string]any{"n": 33})
		first = deleteKV(t, secondInstance, "first")
		second = setKV(t, firstInstance, "second", map[string]any{"n": 22})

		changes = w.take(t, 2)
		requireDeleted(t, changes["first"], first)
		requireChange(t, changes["second"], second, `{"n":22}`)
	})
}

// not parallel: it receives the changes of every test, the floods of the slow client tests would drop it as too slow
func TestWatch_Everything(t *testing.T) {
	for _, tc := range testCases {
		t.Run(string(tc), func(t *testing.T) {
			t.Parallel()

			w := newWatcher(t, tc, "", "probe", map[string]any{"n": 0})

			first := setKV(t, secondInstance, "first", map[string]any{"n": 1})
			second := setKV(t, firstInstance, "second", map[string]any{"n": 2})

			changes := w.take(t, 2)
			requireChange(t, changes["first"], first, `{"n":1}`)
			requireChange(t, changes["second"], second, `{"n":2}`)
		})
	}
}

func TestWatch_Filter(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		path := fmt.Sprintf("/%s?filter=%s", keyspaceName(t), url.QueryEscape("n > 10"))
		w := newWatcher(t, tc, path, "probe", map[string]any{"n": 100})

		setKV(t, firstInstance, "low", map[string]any{"n": 10})
		version := setKV(t, firstInstance, "high", map[string]any{"n": 11})
		requireChange(t, w.take(t, 1)["high"], version, `{"n":11}`)

		// the filter is on the new value, not on the previous one
		setKV(t, firstInstance, "high", map[string]any{"n": 1})
		version = setKV(t, secondInstance, "low", map[string]any{"n": 12})
		requireChange(t, w.take(t, 1)["low"], version, `{"n":12}`)
	})
}

func TestWatch_ExpiresAt(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		w := newWatcher(t, tc, "/"+keyspaceName(t), "probe", map[string]any{"n": 0})

		version := setKVWithParams(t, firstInstance, "key", map[string]any{"n": 1}, "?expires-at="+url.QueryEscape("+3600"))
		change := w.take(t, 1)["key"]
		requireChange(t, change, version, `{"n":1}`)
		require.NotNil(t, change.ExpiresAt)
		require.WithinDuration(t, time.Now().Add(time.Hour), *change.ExpiresAt, 5*time.Minute)
	})
}

func TestWatch_KeyExpires(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		w := newWatcher(t, tc, "/"+keyspaceName(t)+"/key", "key", map[string]any{"n": 0})

		version := setKVWithParams(t, secondInstance, "key", map[string]any{"n": 1}, "?expires-at="+url.QueryEscape("+10"))
		requireChange(t, w.take(t, 1)["key"], version, `{"n":1}`)
		requireDeleted(t, w.take(t, 1)["key"], version)
	})
}

// a client that leaves must not affect the others
func TestWatch_Disconnect(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		path := "/" + keyspaceName(t)
		staying := newWatcher(t, tc, path, "probe", map[string]any{"n": 0})
		leaving := newWatcher(t, tc, path, "probe", map[string]any{"n": 0})

		// the probes of the second watcher
		staying.mu.Lock()
		staying.ignoreVersion = leaving.ignoreVersion
		staying.mu.Unlock()

		version := setKV(t, firstInstance, "key", map[string]any{"n": 1})
		requireChange(t, staying.take(t, 1)["key"], version, `{"n":1}`)
		requireChange(t, leaving.take(t, 1)["key"], version, `{"n":1}`)

		leaving.stop()

		version = setKV(t, firstInstance, "key", map[string]any{"n": 2})
		requireChange(t, staying.take(t, 1)["key"], version, `{"n":2}`)
	})
}

func TestWatch_InvalidWebsocket(t *testing.T) {
	t.Parallel()

	// the handshake must fail, as an error cannot be returned after it
	for _, path := range []string{
		"?a=b&a=b",
		"/a?filter=" + url.QueryEscape("age >"),
	} {
		conn, res, err := websocket.Dial(t.Context(), strings.Replace(firstHttpServerEndpoint, "http", "ws", 1)+"/kvs/watch"+path, nil)
		if err == nil {
			_ = conn.CloseNow()
		}
		require.Error(t, err)
		require.NotNil(t, res)
		requireStatus(t, res, http.StatusBadRequest)
	}
}

func TestWatch_IncludeInitial(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		ks := keyspaceName(t)
		b := setKV(t, firstInstance, "b", map[string]any{"n": 2})
		a := setKV(t, firstInstance, "a", map[string]any{"n": 1})

		target := instanceEndpoint(firstInstance) + fmt.Sprintf("/kvs/watch?%s=b&%s=missing&%s=a", ks, ks, ks)
		header := http.Header{"X-INCLUDE-INITIAL": {"true"}}

		// so that a missing value fails the test instead of blocking it
		ctx, cancel := context.WithTimeout(t.Context(), watchTimeout)
		defer cancel()

		var initial []endpoints.WatchKV
		if tc == websocketTestCase {
			conn, _, err := websocket.Dial(ctx, strings.Replace(target, "http", "ws", 1), &websocket.DialOptions{HTTPHeader: header})
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()

			_, msg, err := conn.Read(ctx)
			require.NoError(t, err)
			require.NoError(t, sonic.Unmarshal(msg, &initial))
		} else {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			require.NoError(t, err)
			req.Header = header

			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			requireStatus(t, res, http.StatusOK)

			// the initial values are ordinary change events, the stream goes on after them
			reader := bufio.NewReader(res.Body)
			for len(initial) < 2 {
				line, err := reader.ReadString('\n')
				require.NoError(t, err)

				data, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "data: ")
				if !ok {
					continue
				}

				var change endpoints.WatchKV
				require.NoError(t, sonic.Unmarshal([]byte(data), &change))
				initial = append(initial, change)
			}
		}

		require.Len(t, initial, 2)
		requireChange(t, initial[0], a, `{"n":1}`)
		requireChange(t, initial[1], b, `{"n":2}`)
	})
}

// the changes made while no instance was watched for them are received from the other instance
func TestWatch_Resume(t *testing.T) {
	forEachTransport(t, func(t *testing.T, tc watchTestCase) {
		ks := keyspaceName(t)
		path := fmt.Sprintf("?%s=a&%s=b", ks, ks)
		w := newWatcher(t, tc, path, "a", map[string]any{"n": 0})

		// the snapshot is sent after the changes, so it can still be on its way
		var snapshot string
		require.Eventually(t, func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			snapshot = w.snapshot
			return snapshot != ""
		}, watchTimeout, 50*time.Millisecond)
		w.stop()

		a := setKV(t, firstInstance, "a", map[string]any{"n": 1})
		setKV(t, firstInstance, "other", map[string]any{"n": 1})
		b := setKV(t, secondInstance, "b", map[string]any{"n": 2})

		resumed := startWatcher(t, tc, secondInstance, path, http.Header{"X-SNAPSHOT": {snapshot}})
		resumed.ignoreVersion = w.ignoreVersion

		changes := resumed.take(t, 2)
		requireChange(t, changes["a"], a, `{"n":1}`)
		requireChange(t, changes["b"], b, `{"n":2}`)

		a = deleteKV(t, firstInstance, "a")
		requireDeleted(t, resumed.take(t, 1)["a"], a)
	})
}

func TestWatch_IncludeInitialInvalidWebsocket(t *testing.T) {
	t.Parallel()

	// the handshake must fail, as an error cannot be returned after it
	conn, res, err := websocket.Dial(t.Context(), strings.Replace(firstHttpServerEndpoint, "http", "ws", 1)+"/kvs/watch/a",
		&websocket.DialOptions{HTTPHeader: http.Header{"X-INCLUDE-INITIAL": {"true"}}})
	if err == nil {
		_ = conn.CloseNow()
	}
	require.Error(t, err)
	require.NotNil(t, res)
	requireStatus(t, res, http.StatusBadRequest)
}

func TestWatch_WebsocketCloseIsAnswered(t *testing.T) {
	t.Parallel()

	conn, _, err := websocket.Dial(t.Context(), strings.Replace(firstHttpServerEndpoint, "http", "ws", 1)+"/kvs/watch/"+keyspaceName(t), nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()

	require.NoError(t, conn.Close(websocket.StatusNormalClosure, ""), "the server did not answer the close handshake")
}

func TestWatch_SlowSSEClient(t *testing.T) {
	t.Parallel()

	// a client that is not dropped would read forever
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, firstHttpServerEndpoint+"/kvs/watch/"+keyspaceName(t), nil)
	require.NoError(t, err)

	// the headers are sent with the first change, so the probe is written until they are received
	resCh := make(chan *http.Response, 1)
	go func() {
		res, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			res = nil
		}
		resCh <- res
	}()

	var res *http.Response
	for res == nil {
		setKV(t, firstInstance, "probe", map[string]any{"n": 0})
		select {
		case res = <-resCh:
			require.NotNil(t, res, "the watch failed")
		case <-time.After(time.Second):
		}
	}
	defer func() { _ = res.Body.Close() }()

	// nothing is read while more changes are written than the connection can hold (tens of MB, as its buffers grow),
	// all of them sooner than the send timeout (5s), so the watch is dropped by the watcher and not by the timeout
	start := time.Now()
	body := toJson(t, map[string]any{"v": strings.Repeat("a", 4<<20)})
	for i := range 20 {
		requireStatus(t, newPostRequest(t, firstInstance, kvPath(t, "set", fmt.Sprintf("key%d", i)), body), http.StatusOK)
	}
	require.Less(t, time.Since(start), 5*time.Second, "the changes were written slower than the send timeout")

	events, err := io.ReadAll(res.Body)
	require.NoError(t, err, "the slow client was not dropped")
	_, errEvent, found := strings.Cut(string(events), "event: internal_error")
	require.False(t, found, "the slow client got an internal error:%s", errEvent)
	require.True(t, strings.HasSuffix(string(events), "event: unavailable\ndata: the client is too slow\n\n"),
		"the slow client was not told that it is too slow")
}

func TestWatch_SlowWebsocketClient(t *testing.T) {
	t.Parallel()

	conn, _, err := websocket.Dial(t.Context(), strings.Replace(firstHttpServerEndpoint, "http", "ws", 1)+"/kvs/watch/"+keyspaceName(t), nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(-1)

	// the handshake is completed before the subscription, so the probe is written until the first message is received
	readCh := make(chan error, 1)
	go func() {
		_, _, readErr := conn.Read(t.Context())
		readCh <- readErr
	}()
	for received := false; !received; {
		setKV(t, firstInstance, "probe", map[string]any{"n": 0})
		select {
		case err = <-readCh:
			require.NoError(t, err)
			received = true
		case <-time.After(time.Second):
		}
	}

	// nothing is read while more changes are written than the connection can hold (tens of MB, as its buffers grow),
	// all of them sooner than the send timeout (5s), so the watch is dropped by the watcher and not by the timeout
	start := time.Now()
	body := toJson(t, map[string]any{"v": strings.Repeat("a", 4<<20)})
	for i := range 20 {
		requireStatus(t, newPostRequest(t, firstInstance, kvPath(t, "set", fmt.Sprintf("key%d", i)), body), http.StatusOK)
	}
	require.Less(t, time.Since(start), 5*time.Second, "the changes were written slower than the send timeout")

	// a client that is not dropped would read forever
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	// the changes that were sent before are still delivered, the error is the last message before the close
	var last []byte
	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			require.Equal(t, websocket.StatusNormalClosure, websocket.CloseStatus(err), "the slow client was not dropped: %v", err)
			break
		}
		last = msg
	}

	var errRes endpoints.ErrorResponse
	require.NoError(t, sonic.Unmarshal(last, &errRes), "the last message is not an error")
	require.Contains(t, errRes.Error, "cannot keep up")
}
