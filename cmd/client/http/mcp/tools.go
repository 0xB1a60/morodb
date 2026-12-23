package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/0xB1a60/morodb/internal/primitive"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

// attributes from the OpenTelemetry semantic conventions for MCP
var (
	attrMethodToolsCall   = attribute.String("mcp.method.name", "tools/call")
	attrOperationToolCall = attribute.String("gen_ai.operation.name", "execute_tool")
	attrErrorTypeTool     = attribute.String("error.type", "tool_error")
)

type tools struct {
	db morodb.Database

	tracer   trace.Tracer
	duration metric.Float64Histogram
}

func newTools(db morodb.Database) (*tools, error) {
	duration, err := otel.Meter("mcp").Float64Histogram("mcp.server.operation.duration",
		metric.WithDescription("Duration of MCP tool calls"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60, 120, 300))
	if err != nil {
		return nil, fmt.Errorf("registering operation duration histogram: %w", err)
	}

	return &tools{
		db:       db,
		tracer:   otel.Tracer("mcp"),
		duration: duration,
	}, nil
}

type EmptyInput struct{}

type EmptyOutput struct{}

type toolKind int

const (
	// readTool does not modify anything
	readTool toolKind = iota
	// writeTool modifies state, but never loses data
	writeTool
	// destructiveTool can overwrite or delete data
	destructiveTool
)

var schemaOptions = &jsonschema.ForOptions{
	TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		// raw, so that numbers do not lose precision by going through float64
		reflect.TypeFor[sonic.NoCopyRawMessage](): {Type: "object"},
		// recursive
		reflect.TypeFor[Trace](): {Type: "object"},
	},
}

func (t *tools) register(s *mcp.Server) error {
	return errors.Join(
		// keyspaces
		addTool(s, t, readTool, "list_keyspaces",
			"List the names of all keyspaces.",
			t.listKeyspaces),

		// kvs
		addTool(s, t, readTool, "exist_kvs",
			"Check which of the given keys exist, without returning their values. Keys that do not exist are omitted from the result.",
			t.existKVs),
		addTool(s, t, readTool, "get_kvs",
			"Get the values and versions of one or more keys, across one or more keyspaces. Keys that do not exist are omitted from the result.",
			t.getKVs),
		addTool(s, t, readTool, "list_kvs",
			"List the keys of a keyspace with their values and versions, ordered by key. "+
				"When next_start_key is returned there may be more results: pass it as start_key to get the next page. "+
				"Pass a snapshot to have all pages observe the same state.",
			t.listKVs),
		addTool(s, t, destructiveTool, "set_kvs",
			"Create, overwrite or delete one or more keys, across one or more keyspaces. "+
				"All changes are applied atomically, under the single returned version. Values are replaced as a whole, not merged.",
			t.setKVs),
		addTool(s, t, readTool, "explain_filter_kvs",
			"Evaluate a filter against specific keys and return a trace of which conditions passed or failed. "+
				"Use it to find out why list_kvs does or does not return a key.",
			t.explainFilterKVs),

		// snapshots
		addTool(s, t, readTool, "new_snapshot_read",
			"Create a snapshot of the current state to pass to list_kvs. Nothing is held on the server, "+
				"so the snapshot becomes invalid once a compaction runs after it was created.",
			t.newSnapshotRead),
		addTool(s, t, readTool, "get_snapshot_read",
			"Get the snapshot of an id from new_snapshot_read or new_snapshot_freeze, if it can still be used. Fails once a compaction ran past it, which a freeze prevents.",
			t.getSnapshotRead),
		addTool(s, t, writeTool, "new_snapshot_freeze",
			"Create a snapshot of the current state to pass to list_kvs, and prevent compaction from moving past it. "+
				"Must be released with remove_snapshot_freeze, otherwise it is held until it expires.",
			t.newSnapshotFreeze),
		addTool(s, t, writeTool, "get_snapshot_freeze",
			"Get the snapshot of an id from new_snapshot_freeze or new_snapshot_read, if it can still be used, freezing it if needed.",
			t.getSnapshotFreeze),
		addTool(s, t, writeTool, "remove_snapshot_freeze",
			"Release a snapshot created by new_snapshot_freeze. Only the instance that receives the call releases it, "+
				"the other instances it was used on hold it until it expires.",
			t.removeSnapshotFreeze),

		// settings
		addTool(s, t, readTool, "get_settings",
			"Get the database settings. Requested changes which are not applied yet are returned in next_compression and next_block_index.",
			t.getSettings),
		addTool(s, t, writeTool, "set_settings",
			"Change one or more database settings, omitted settings are left untouched. Affects the whole database. "+
				"The change is pending until the next compaction, set the current value again to cancel it. "+
				"Fails if a setting already has, or is pending, the requested value, "+
				"and while compaction is running: retry once it has finished.",
			t.setSettings),
	)
}

func addTool[In, Out any](s *mcp.Server, t *tools, kind toolKind, name string, description string, handler func(ctx context.Context, in In) (Out, error)) error {
	inputSchema, err := jsonschema.For[In](schemaOptions)
	if err != nil {
		return fmt.Errorf("building input schema of %s: %w", name, err)
	}

	outputSchema, err := jsonschema.For[Out](schemaOptions)
	if err != nil {
		return fmt.Errorf("building output schema of %s: %w", name, err)
	}

	attrs := []attribute.KeyValue{
		attrMethodToolsCall,
		attrOperationToolCall,
		attribute.String("gen_ai.tool.name", name),
	}

	mcp.AddTool(s, &mcp.Tool{
		Name:         name,
		Description:  description,
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    kind == readTool,
			DestructiveHint: new(kind == destructiveTool),
			OpenWorldHint:   new(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		start := time.Now()

		ctx, span := t.tracer.Start(ctx, "tools/call "+name, trace.WithAttributes(attrs...))
		defer span.End()

		out, err := handler(ctx, in)

		metricAttrs := attrs
		if err != nil {
			metricAttrs = append(slices.Clip(attrs), attrErrorTypeTool)
			span.SetAttributes(attrErrorTypeTool)

			// user errors are the caller's fault, like a 4xx they do not mark the span as failed
			if _, ok := errors.AsType[*morodb.Error](err); !ok {
				slog.ErrorContext(ctx, "Internal error in mcp tool",
					"tool", name,
					"err", primitive.ReportSpan(span, err))
			}
		}

		t.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(metricAttrs...))
		return nil, out, err
	})
	return nil
}

func invalidInput(format string, a ...any) error {
	return &morodb.Error{
		Kind: morodb.KindUser,
		Err:  fmt.Errorf(format, a...),
	}
}
