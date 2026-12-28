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
		// of any type
		reflect.TypeFor[AnyValue](): {},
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
				"When continuation_token is returned there may be more results: pass it back, with the same snapshot mode, to get the next page. "+
				"Use the snapshot mode to have all pages observe the same state.",
			t.listKVs),
		addTool(s, t, destructiveTool, "set_kvs",
			"Create, overwrite or delete one or more keys, across one or more keyspaces. "+
				"All changes are applied atomically, under the single returned version. Values are replaced as a whole, not merged. "+
				"Use patch_kvs to change only a part of a value.",
			t.setKVs),
		addTool(s, t, destructiveTool, "patch_kvs",
			"Change parts of the values of one or more keys, without reading or sending them as a whole: "+
				"set or remove a field or an array element, or add to a number. A key that does not exist starts from {}. "+
				"The expiry cannot be changed: an existing key keeps the one it has, and a new key never expires. "+
				"All patches are applied atomically, under the single returned version. "+
				"The new documents are returned as a whole, which can be large. "+
				"When an operation does not fit the current value nothing is written, and the error has every key that failed. "+
				"Calling it again after an internal error can apply a patch twice.",
			t.patchKVs),
		addTool(s, t, destructiveTool, "transact_kvs",
			"Create, overwrite, patch or delete one or more keys, only if every check holds. "+
				"The checks can be about any key, also ones that are not written. "+
				"All writes and patches are applied atomically, under the single returned version. When a check does not hold nothing is written, "+
				"and the error has every check that failed. "+
				"Use set_kvs or patch_kvs when there are no conditions, or only on the keys being written.",
			t.transactKVs),
		addTool(s, t, readTool, "explain_filter_kvs",
			"Evaluate a filter against specific keys and return a trace of which conditions passed or failed. "+
				"Use it to find out why list_kvs does or does not return a key.",
			t.explainFilterKVs),

		// snapshots
		addTool(s, t, writeTool, "remove_snapshot_freeze",
			"Release a snapshot that list_kvs froze. Only needed when not reading up to the last page, which releases it. "+
				"Only the instance that receives the call releases it, the other instances it was frozen on hold it until it expires.",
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

			// user errors are the caller's fault, like a 4xx they do not mark the span as failed.
			// A call also fails when the client is gone
			if _, ok := errors.AsType[*morodb.Error](err); !ok && ctx.Err() == nil {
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
