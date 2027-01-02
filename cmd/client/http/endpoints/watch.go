package endpoints

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/coder/websocket"
	"github.com/labstack/echo/v5"
	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type WatchKV struct {
	Keyspace string `json:"keyspace" validate:"required"`
	Key      string `json:"key" validate:"required"`

	// Absent when is_deleted is true
	Value sonic.NoCopyRawMessage `json:"value,omitempty" swaggertype:"object"`

	IsDeleted bool   `json:"is_deleted,omitempty"`
	Version   uint64 `json:"version" validate:"required"`

	// Only present for keys that expire. Once it expires, a delete is sent only when specific keys are watched
	ExpiresAt *time.Time `json:"expires_at,omitempty" format:"date-time"`
}

// WatchSnapshot is sent over a WebSocket after the changes it includes
type WatchSnapshot struct {
	// Resumes the watch, as the X-SNAPSHOT header
	Snapshot string `json:"snapshot" validate:"required"`
}

// watchKeyspace godoc
//
//	@Summary      Watch a keyspace for changes
//	@Description  Streams changes to the keys of a keyspace as they happen, optionally limited to values matching a jqf filter.
//	@Description  With a filter, deletes are never sent, as they have no value to match: the client is not told that a key
//	@Description  was deleted, nor that it changed to a value that no longer matches.
//	@Description  The transport depends on the request. If it is a WebSocket upgrade request (Upgrade: websocket and
//	@Description  a Connection header that contains upgrade), the connection is upgraded and each change is sent as a text message
//	@Description  containing a JSON array of WatchKV objects. Otherwise the response is a Server-Sent Events stream.
//	@Description  In the SSE stream, each changed key is sent as its own event with `event: change` and a WatchKV JSON object as data.
//	@Description  A value that was stored with line breaks has a `data:` field for each line, which SSE clients join again.
//	@Description  If a change cannot be delivered, SSE clients get an `event: internal_error` event with the error text as data,
//	@Description  and WebSocket clients get a text message containing an ErrorResponse object instead of an array.
//	@Description  The stream is then closed, as the changes after the last received one can be missed.
//	@Description  A client too slow to take its changes is dropped: SSE clients then get an `event: unavailable` event,
//	@Description  and WebSocket clients get an ErrorResponse message before the connection is closed.
//	@Description  Nothing is sent when a key expires, watch the specific key to be told about it.
//	@Description  A filter that is too long for the URL can be sent with the method QUERY instead of GET, in a JSON body: `{"filter": "..."}`.
//	@Description  This is not possible with a WebSocket.
//	@Description  The stream stays open until the client disconnects or the server closes it.
//	@Tags         watch
//	@Produce      text/event-stream
//	@Produce      json
//	@Param        keyspace    path    string  true   "Keyspace to watch"
//	@Param        filter      query   string  false  "jqf filter expression (URL-encoded) applied to each value"
//	@Param        Upgrade     header  string  false  "Set to websocket to receive changes over a WebSocket instead of SSE"
//	@Param        Connection  header  string  false  "Must contain upgrade together with Upgrade: websocket"
//	@Success      200  {object}  WatchKV        "SSE stream of change events (text/event-stream)"
//	@Success      101                           "Switching protocols to WebSocket"
//	@Failure      400  {object}  ErrorResponse  "Invalid filter, or user error; a failed WebSocket handshake returns the error as plain text"
//	@Failure      403  {string}  string         "WebSocket only: the Origin is not allowed (plain text)"
//	@Failure      406  {object}  ErrorResponse  "Client does not support streaming"
//	@Failure      426  {string}  string         "WebSocket only: the request is older than HTTP/1.1 (plain text)"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/watch/{keyspace} [get]
func (e *Endpoints) watchKeyspace(c *echo.Context) error {
	valueFilter, ok, err := filterFromRequest(c)
	if !ok {
		return err
	}

	filter := types.WatchKeyspace(c.Param(keyspacePathParam))
	filter.ValueFilter = valueFilter
	return e.watch(c, filter)
}

// watchKey godoc
//
//	@Summary      Watch a single key for changes
//	@Description  Streams changes to one key in one keyspace as they happen.
//	@Description  With the X-INCLUDE-INITIAL header set to true, the current values of the keys are sent first,
//	@Description  as ordinary changes, before any change: missing and expired keys are left out, so nothing may be sent.
//	@Description  With the X-SNAPSHOT header, the watch is resumed: it starts after the snapshot, what has changed since then is sent
//	@Description  first, and the keys that have expired since then are sent as deletes. It cannot be combined with X-INCLUDE-INITIAL.
//	@Description  New snapshots are sent after the changes, and regularly when there are none, store the last one
//	@Description  once the changes before it are processed. In the SSE stream it is sent with `event: snapshot` and the snapshot as data,
//	@Description  over a WebSocket it is a text message containing an object, `{"snapshot": "..."}`.
//	@Description  EventSource cannot set headers, so it cannot resume: the changes made while it reconnects are missed.
//	@Description  A snapshot that a compaction went past is rejected with 410, watch with X-INCLUDE-INITIAL instead
//	@Description  and treat the watched keys that are not in the current values as deleted.
//	@Description  The transport depends on the request. If it is a WebSocket upgrade request (Upgrade: websocket and
//	@Description  a Connection header that contains upgrade), the connection is upgraded and each change is sent as a text message
//	@Description  containing a JSON array of WatchKV objects. Otherwise the response is a Server-Sent Events stream.
//	@Description  In the SSE stream, each changed key is sent as its own event with `event: change` and a WatchKV JSON object as data.
//	@Description  A value that was stored with line breaks has a `data:` field for each line, which SSE clients join again.
//	@Description  If a change cannot be delivered, SSE clients get an `event: internal_error` event with the error text as data,
//	@Description  and WebSocket clients get a text message containing an ErrorResponse object instead of an array.
//	@Description  The stream is then closed, as the changes after the last received one can be missed.
//	@Description  A client too slow to take its changes is dropped: SSE clients then get an `event: unavailable` event,
//	@Description  and WebSocket clients get an ErrorResponse message before the connection is closed.
//	@Description  A key that expires is sent as a delete, with the version it was last set at.
//	@Description  The stream stays open until the client disconnects or the server closes it.
//	@Tags         watch
//	@Produce      text/event-stream
//	@Produce      json
//	@Param        keyspace    path    string  true   "Keyspace containing the key"
//	@Param        key         path    string  true   "Key to watch"
//	@Param        X-INCLUDE-INITIAL  header  bool  false  "Set to true to first receive the current values of the keys"
//	@Param        X-SNAPSHOT     header  string  false  "Snapshot to resume the watch from"
//	@Param        Upgrade     header  string  false  "Set to websocket to receive changes over a WebSocket instead of SSE"
//	@Param        Connection  header  string  false  "Must contain upgrade together with Upgrade: websocket"
//	@Success      200  {object}  WatchKV        "SSE stream of change events (text/event-stream)"
//	@Success      101                           "Switching protocols to WebSocket"
//	@Failure      400  {object}  ErrorResponse  "User error; a failed WebSocket handshake returns the error as plain text"
//	@Failure      403  {string}  string         "WebSocket only: the Origin is not allowed (plain text)"
//	@Failure      406  {object}  ErrorResponse  "Client does not support streaming"
//	@Failure      410  {object}  ErrorResponse  "A compaction went past the snapshot"
//	@Failure      426  {string}  string         "WebSocket only: the request is older than HTTP/1.1 (plain text)"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/watch/{keyspace}/{key} [get]
func (e *Endpoints) watchKey(c *echo.Context) error {
	return e.watch(c, types.WatchSpecificKeys([]types.KVGet{
		{
			Key:      c.Param(keyPathParam),
			Keyspace: c.Param(keyspacePathParam),
		},
	}))
}

// watchFromQueryParams godoc
//
//	@Summary      Watch multiple keys, or everything, for changes
//	@Description  Streams changes to one or more keys across one or more keyspaces as they happen.
//	@Description  Without any query parameter, the changes of every key in every keyspace are streamed.
//	@Description  Every query parameter name is treated as a keyspace, and each value as a key in that keyspace.
//	@Description  A value filter cannot be used here, watch a keyspace with a filter instead.
//	@Description  A parameter can be repeated to watch several keys in the same keyspace,
//	@Description  e.g. `?users=alice&users=bob&sessions=abc123`.
//	@Description  At most 10240 distinct keys can be given.
//	@Description  With the X-INCLUDE-INITIAL header set to true, the current values of the keys are sent first,
//	@Description  as ordinary changes, before any change: missing and expired keys are left out, so nothing may be sent.
//	@Description  This header, and X-SNAPSHOT, are rejected when no keys are given.
//	@Description  With the X-SNAPSHOT header, the watch is resumed: it starts after the snapshot, what has changed since then is sent
//	@Description  first, and the keys that have expired since then are sent as deletes. It cannot be combined with X-INCLUDE-INITIAL.
//	@Description  New snapshots are sent after the changes, and regularly when there are none, store the last one
//	@Description  once the changes before it are processed. In the SSE stream it is sent with `event: snapshot` and the snapshot as data,
//	@Description  over a WebSocket it is a text message containing an object, `{"snapshot": "..."}`.
//	@Description  EventSource cannot set headers, so it cannot resume: the changes made while it reconnects are missed.
//	@Description  A snapshot that a compaction went past is rejected with 410, watch with X-INCLUDE-INITIAL instead
//	@Description  and treat the watched keys that are not in the current values as deleted.
//	@Description  The transport depends on the request. If it is a WebSocket upgrade request (Upgrade: websocket and
//	@Description  a Connection header that contains upgrade), the connection is upgraded and each change is sent as a text message
//	@Description  containing a JSON array of WatchKV objects. Otherwise the response is a Server-Sent Events stream.
//	@Description  In the SSE stream, each changed key is sent as its own event with `event: change` and a WatchKV JSON object as data.
//	@Description  A value that was stored with line breaks has a `data:` field for each line, which SSE clients join again.
//	@Description  If a change cannot be delivered, SSE clients get an `event: internal_error` event with the error text as data,
//	@Description  and WebSocket clients get a text message containing an ErrorResponse object instead of an array.
//	@Description  The stream is then closed, as the changes after the last received one can be missed.
//	@Description  A client too slow to take its changes is dropped: SSE clients then get an `event: unavailable` event,
//	@Description  and WebSocket clients get an ErrorResponse message before the connection is closed.
//	@Description  When keys are given, a key that expires is sent as a delete, with the version it was last set at.
//	@Description  The stream stays open until the client disconnects or the server closes it.
//	@Tags         watch
//	@Produce      text/event-stream
//	@Produce      json
//	@Param        keyspace    query   []string  false  "Dynamic: the parameter NAME is the keyspace and each VALUE is a key (repeatable). Swagger UI cannot render arbitrary parameter names; use the Try it out URL directly."  collectionFormat(multi)
//	@Param        X-INCLUDE-INITIAL  header  bool  false  "Set to true to first receive the current values of the keys"
//	@Param        X-SNAPSHOT     header  string  false  "Snapshot to resume the watch from"
//	@Param        Upgrade     header  string    false  "Set to websocket to receive changes over a WebSocket instead of SSE"
//	@Param        Connection  header  string    false  "Must contain upgrade together with Upgrade: websocket"
//	@Success      200  {object}  WatchKV        "SSE stream of change events (text/event-stream)"
//	@Success      101                           "Switching protocols to WebSocket"
//	@Failure      400  {object}  ErrorResponse  "User error; a failed WebSocket handshake returns the error as plain text"
//	@Failure      403  {string}  string         "WebSocket only: the Origin is not allowed (plain text)"
//	@Failure      406  {object}  ErrorResponse  "Client does not support streaming"
//	@Failure      410  {object}  ErrorResponse  "A compaction went past the snapshot"
//	@Failure      426  {string}  string         "WebSocket only: the request is older than HTTP/1.1 (plain text)"
//	@Failure      500  {object}  ErrorResponse  "Internal server error"
//	@Router       /kvs/watch [get]
func (e *Endpoints) watchFromQueryParams(c *echo.Context) error {
	keys := kvsFromQuery(c)
	if len(keys) == 0 {
		return e.watch(c, types.WatchAll())
	}
	return e.watch(c, types.WatchSpecificKeys(keys))
}

func (e *Endpoints) watch(c *echo.Context, filter types.WatchFilter) error {
	opts, err := watchOptionsFromHeaders(c)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorBody(err))
	}

	if isWebSocketRequest(c) {
		return e.watchWebsocket(c, filter, opts)
	}
	return e.watchSSE(c, filter, opts)
}

// the options are headers because every query parameter of /kvs/watch is a keyspace
func watchOptionsFromHeaders(c *echo.Context) ([]morodb.WatchOption, error) {
	const (
		includeInitialHeader = "X-INCLUDE-INITIAL"
		snapshotHeader       = "X-SNAPSHOT"
	)

	var opts []morodb.WatchOption
	if text := c.Request().Header.Get(snapshotHeader); text != "" {
		snapshot, err := types.DecodeSnapshotRead(text)
		if err != nil {
			return nil, fmt.Errorf("parsing %s header: %w", snapshotHeader, err)
		}
		opts = append(opts, morodb.WithWatchSnapshot(*snapshot))
	}

	includeInitial, err := boolHeader(c, includeInitialHeader)
	if err != nil {
		return nil, fmt.Errorf("parsing %s header: %w", includeInitialHeader, err)
	}
	if includeInitial {
		opts = append(opts, morodb.WithWatchIncludeInitial())
	}
	return opts, nil
}

// respondWatchError tells a client whose snapshot is too old apart, as it has to watch from the current values instead
func respondWatchError(c *echo.Context, err error) error {
	if errors.Is(err, morodb.ErrSnapshotTooOld) {
		return c.JSON(http.StatusGone, errorBody(err))
	}
	return respondError(c, err)
}

func (e *Endpoints) watchWebsocket(c *echo.Context, filter types.WatchFilter, opts []morodb.WatchOption) error {
	// the watch starts before the upgrade, as afterwards its error cannot be sent as an HTTP response
	watchCtx, cancel := context.WithCancel(c.Request().Context())
	defer cancel()

	watchCh, err := e.db.WatchKVs(watchCtx, filter, opts...)
	if err != nil {
		return respondWatchError(c, err)
	}

	conn, err := websocket.Accept(c.Response(), c.Request(), nil)
	if err != nil {
		// websocket.Accept has already written the handshake error response
		c.Logger().DebugContext(c.Request().Context(), "err accepting websocket connection",
			"err", err)
		return nil
	}

	ctx := conn.CloseRead(watchCtx)

	closeWith := func(code websocket.StatusCode, reason string) {
		if err := conn.Close(code, reason); err != nil {
			if !isWebSocketExpectedDisconnect(err) {
				c.Logger().DebugContext(ctx, "err closing websocket connection",
					"err", err)
			}
		}
	}
	closeFunc := func() {
		closeWith(websocket.StatusNormalClosure, "normal close")
	}

	for {
		select {
		case <-e.shutdownCh:
			closeWith(websocket.StatusGoingAway, "server is shutting down")
			return nil
		case <-ctx.Done():
			closeFunc()
			return nil // return nil so the connection is not "hijacked"
		case change, open := <-watchCh:
			if !open {
				closeFunc()
				return nil
			}

			payloads, err := websocketPayloads(change)
			if err != nil {
				// a slow client is not a problem of the server
				if !errors.Is(err, morodb.ErrCannotKeepUp) {
					c.Logger().ErrorContext(ctx, "err receiving change",
						"err", err)
				}
				payloads = []any{errorBody(err)}
			}

			for _, payload := range payloads {
				b, err := sonic.Marshal(payload)
				if err != nil {
					c.Logger().ErrorContext(ctx, "err serializing payload",
						"err", err)
					closeFunc()
					return nil
				}

				if err = conn.Write(ctx, websocket.MessageText, b); err != nil {
					if !isWebSocketExpectedDisconnect(err) {
						c.Logger().DebugContext(ctx, "err writing to websocket connection",
							"err", err)
					}
					closeFunc()
					return nil
				}
			}
		}
	}
}

// websocketPayloads returns the messages of the change. The snapshot is the last one: a client that disconnects
// before it receives the values again
func websocketPayloads(change types.WatchResult) ([]any, error) {
	if change.Err != nil {
		return nil, change.Err
	}

	payloads := make([]any, 0, 2)
	if len(change.Values) != 0 {
		payloads = append(payloads, watchResultToWatchKvs(change))
	}

	if change.Snapshot != nil {
		snapshot, err := types.EncodeSnapshotRead(*change.Snapshot)
		if err != nil {
			return nil, fmt.Errorf("encoding snapshot: %w", err)
		}
		payloads = append(payloads, WatchSnapshot{Snapshot: snapshot})
	}
	return payloads, nil
}

func isWebSocketExpectedDisconnect(err error) bool {
	if err == nil {
		return false
	}

	// abnormal/going-away closes are also "expected" client disconnects
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway, websocket.StatusAbnormalClosure:
		return true
	}

	return errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, context.Canceled)
}

func watchResultToWatchKvs(change types.WatchResult) []WatchKV {
	return lo.Map(change.Values, func(item types.WatchedKV, _ int) WatchKV {
		return toWatchKV(item)
	})
}

func toWatchKV(kv types.WatchedKV) WatchKV {
	return WatchKV{
		Keyspace:  kv.Keyspace,
		Key:       kv.Key,
		Value:     sonic.NoCopyRawMessage(kv.Value),
		IsDeleted: kv.IsDeleted,
		Version:   kv.Version,
		ExpiresAt: kv.ExpiresAt,
	}
}

func (e *Endpoints) watchSSE(c *echo.Context, filter types.WatchFilter, opts []morodb.WatchOption) error {
	w := c.Response()

	flusher, ok := w.(http.Flusher)
	if !ok {
		return c.JSON(http.StatusNotAcceptable, ErrorResponse{
			Error: "client does not support streaming",
		})
	}

	ctx := c.Request().Context()

	watchCh, err := e.db.WatchKVs(ctx, filter, opts...)
	if err != nil {
		return respondWatchError(c, err)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// lets the client know that the watch is active, as there may be no changes for a long time
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for {
		select {
		case <-e.shutdownCh:
			return nil
		case <-ctx.Done():
			return nil
		case change, open := <-watchCh:
			if !open {
				return nil
			}

			if errors.Is(change.Err, morodb.ErrCannotKeepUp) {
				if _, err := fmt.Fprint(w, formatEvent("unavailable", "the client is too slow")); err != nil {
					c.Logger().DebugContext(ctx, "write unavailable event",
						"err", err)
					return nil
				}
				flusher.Flush()
				return nil
			}

			events, err := formatServerSentEvent(change)
			if err != nil {
				c.Logger().ErrorContext(ctx, "err formatting event",
					"err", err)

				if _, writeErr := fmt.Fprint(w, formatEvent("internal_error", err.Error())); writeErr != nil {
					c.Logger().DebugContext(ctx, "write error event",
						"err", writeErr)
					return nil
				}
				flusher.Flush()
				return nil
			}

			for _, event := range events {
				if _, err := fmt.Fprint(w, event); err != nil {
					c.Logger().DebugContext(ctx, "write event",
						"err", err)
					return nil
				}
			}

			flusher.Flush()
		}
	}
}

func formatServerSentEvent(change types.WatchResult) ([]string, error) {
	if change.Err != nil {
		return nil, change.Err
	}

	changes := make([]string, 0, len(change.Values)+1)
	for _, kv := range change.Values {
		data, err := sonic.MarshalString(toWatchKV(kv))
		if err != nil {
			return nil, err
		}
		changes = append(changes, formatEvent("change", data))
	}

	// after the values: a client that disconnects before it receives them again
	if change.Snapshot != nil {
		snapshot, err := types.EncodeSnapshotRead(*change.Snapshot)
		if err != nil {
			return nil, fmt.Errorf("encoding snapshot: %w", err)
		}
		changes = append(changes, formatEvent("snapshot", snapshot))
	}
	return changes, nil
}

// a line break ends a field of an event, so every line of the data is a field of its own. Clients join them with "\n"
var eventDataLines = strings.NewReplacer("\r\n", "\ndata: ", "\n", "\ndata: ", "\r", "\ndata: ")

func formatEvent(name string, data string) string {
	return fmt.Sprintf("event: %s\ndata: %s\n\n", name, eventDataLines.Replace(data))
}

func isWebSocketRequest(c *echo.Context) bool {
	header := c.Request().Header
	return headerContainsToken(header, "Upgrade", "websocket") &&
		headerContainsToken(header, "Connection", "upgrade")
}

// headerContainsToken reports whether a comma-separated header contains the token,
// e.g. Firefox sends "Connection: keep-alive, Upgrade"
func headerContainsToken(header http.Header, name string, token string) bool {
	for _, value := range header.Values(name) {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}
