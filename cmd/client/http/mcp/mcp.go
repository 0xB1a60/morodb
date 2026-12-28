package mcp

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

// Path is where the streamable HTTP transport is served
const Path = "/mcp"

func Register(router *echo.Echo, version string, db morodb.Database) error {
	server, err := newServer(version, db)
	if err != nil {
		return fmt.Errorf("creating mcp server: %w", err)
	}

	// fits several values of the maximum size (16MB), the sdk default is only 4MB
	const maxBodySize = 64 << 20 // 64MB
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		Logger:                       slog.Default(),
		MaxRequestBodyBytes:          maxBodySize,
		PropagateRequestCancellation: true,
	})

	router.Any(Path, echo.WrapHandler(http.NewCrossOriginProtection().Handler(handler)))
	return nil
}

func newServer(version string, db morodb.Database) (*mcp.Server, error) {
	const instructions = `morodb is a versioned key-value database backed by object storage.
Keys live in keyspaces and every value is a JSON object. Each write is assigned a database-wide, increasing version.

- Use list_keyspaces to discover keyspaces and list_kvs to browse or filter one.
- To update a value safely, read it with get_kvs and pass the returned version as expected_version to set_kvs. To write only if the current value matches a filter, use expected_precondition.
- To change only a part of a value, such as one field or a counter, use patch_kvs. It needs no read first.
- To write only if other keys are in a given state, or only if a key exists, use transact_kvs.
- To list multiple pages consistently, pass snapshot "read" to every list_kvs call, or "freeze" for long scans, which also holds compaction back.
- When stopping a "freeze" listing before its last page, release the returned frozen_snapshot with remove_snapshot_freeze, it blocks compaction while it is held.`
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "morodb",
		Version: version,
	}, &mcp.ServerOptions{
		Instructions: instructions,
		Logger:       slog.Default(),
	})

	t, err := newTools(db)
	if err != nil {
		return nil, err
	}

	if err := t.register(server); err != nil {
		return nil, err
	}
	return server, nil
}
