package mcp

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

type failingDb struct {
	morodb.Database

	started chan struct{}
}

// ListKeyspaces fails once the call is canceled, or right away when nothing waits for it to start
func (d *failingDb) ListKeyspaces(ctx context.Context, _ ...morodb.ListKeyspacesOption) ([]morodb.Keyspace, error) {
	if d.started == nil {
		return nil, fmt.Errorf("storage is down")
	}
	close(d.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func connect(t *testing.T, db morodb.Database) (*mcp.ClientSession, *mcp.ServerSession) {
	t.Helper()

	server, err := newServer("test", db)
	require.NoError(t, err)

	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	return client, serverSession
}

// not parallel: it replaces the default logger
func TestInternalErrorsAreLogged(t *testing.T) {
	previous := slog.Default()
	defer slog.SetDefault(previous)

	const message = "Internal error in mcp tool"
	params := &mcp.CallToolParams{Name: "list_keyspaces"}

	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	client, server := connect(t, &failingDb{})
	res, err := client.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.NoError(t, client.Close())
	require.NoError(t, server.Wait())
	require.Contains(t, logs.String(), message)

	// the client is gone
	logs.Reset()
	db := &failingDb{started: make(chan struct{})}
	client, server = connect(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-db.started
		cancel()
	}()
	_, err = client.CallTool(ctx, params)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, client.Close())
	require.NoError(t, server.Wait())
	require.NotContains(t, logs.String(), message)
}
