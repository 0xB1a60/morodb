package http

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/require"
)

// pipeListener accepts in-memory connections, which use the fake clock of synctest
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	close(l.closed)
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{}
}

// slowBody takes a second for every byte
type slowBody struct {
	reader io.Reader
}

func (b *slowBody) Read(p []byte) (int, error) {
	time.Sleep(time.Second)
	return b.reader.Read(p[:1])
}

func TestStartConfig_SlowUpload(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := echo.New()
		e.POST("/", func(c *echo.Context) error {
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return c.String(http.StatusBadRequest, err.Error())
			}
			return c.String(http.StatusOK, string(body))
		})

		listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
		sc := startConfig(0)
		sc.Listener = listener

		ctx, cancel := context.WithCancel(t.Context())
		served := make(chan error, 1)
		go func() { served <- sc.Start(ctx, e) }()

		transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			listener.conns <- server
			return client, nil
		}}

		body := strings.Repeat("a", 120)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://server/", &slowBody{reader: strings.NewReader(body)})
		require.NoError(t, err)
		res, err := transport.RoundTrip(req)
		require.NoError(t, err)

		received, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Equal(t, body, string(received))
		require.Equal(t, http.StatusOK, res.StatusCode)

		transport.CloseIdleConnections()
		cancel()
		require.NoError(t, <-served)
	})
}
