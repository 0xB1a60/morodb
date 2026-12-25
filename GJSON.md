# gjson in morodb

How morodb uses `github.com/tidwall/gjson` v1.22.1 and its sibling `github.com/tidwall/sjson` v1.2.12, and the
drawbacks of that use. sjson is included because its paths are built from what gjson reads.

Labels on the drawbacks:

- **Measured**: reproduced with a throwaway test on an i7-8700K, against the code at `1e26d7d`.
- **From the code**: follows from reading the code, not run.

## Where it is used

| Where | What it does | gjson/sjson calls |
|---|---|---|
| [internal/json/validate.go](internal/json/validate.go) | Accepts or rejects a value on every set | `gjson.ValidBytes` |
| [internal/json/analyze.go](internal/json/analyze.go) | Finds the write timestamp markers when a value is written, returns their paths | `Parse`, `ForEach` |
| [internal/changelog/writetimestamps.go](internal/changelog/writetimestamps.go) | Replaces the markers when a change is read from the log | `sjson.SetBytes` |
| [internal/maintenance/mergelog/mergelog.go](internal/maintenance/mergelog/mergelog.go) | Replaces the markers when logs are merged | `sjson.SetBytes` |
| [pkg/jqf/compile.go](pkg/jqf/compile.go), [apply.go](pkg/jqf/apply.go) | Compiles a filter into closures and evaluates it | `Result.Get`, `ForEach`, `Type`, `Str`, `Num` |
| [pkg/jqf/explain.go](pkg/jqf/explain.go) | Evaluates a filter and records why it failed | same as above, plus `Raw` |
| [pkg/jqf/solve.go](pkg/jqf/solve.go), [validate.go](pkg/jqf/validate.go) | Detects contradicting filters by evaluating conditions on made-up values | hand-built `gjson.Result` |
| [pkg/morodb/list.go](pkg/morodb/list.go) | Value filter of a list | `Parse` |
| [pkg/morodb/precondition.go](pkg/morodb/precondition.go) | `ExpectedPrecondition` of a set | `Parse` |
| [pkg/morodb/explain_filter.go](pkg/morodb/explain_filter.go) | Explain endpoint | `Parse` |
| [internal/changewatcher/changewatcher.go](internal/changewatcher/changewatcher.go) | Value filter of a watch | `Parse` |

How it is used in all of them:

- `gjson.Parse` builds no tree. It wraps the text, and each `Get` or `ForEach` scans that text again.
- The bytes are passed as a string without a copy (`primitive.BytesToString`).
- JQF does not use gjson's own query syntax. Paths are escaped into plain field lookups, and `[]` is expanded by our
  code, because gjson's `#` drops the elements where the rest of the path is missing.

## Drawbacks

| # | Drawback | Impact | Basis |
|---|---|---|---|
| 1 | Deeply nested value overflows the stack | Process crash | Measured, reach through gRPC from the code |
| 2 | Timestamp analysis is quadratic in depth | CPU and memory exhaustion | Measured |
| 3 | Duplicate keys: the first one wins | Wrong filter result, unresolved timestamps | Measured |
| 4 | Numbers are float64 | Wrong filter result for large integers | Measured |
| 5 | Every condition scans the document again | Slow filters on large documents | Measured |
| 6 | Each timestamp rewrites the whole value | Slow reads and merges | Measured |
| 7 | Path strings need escaping, in two places | Fragile | From the code |
| 8 | sjson path syntax is stored on disk | Hard to replace | From the code |
| 9 | `gjson.Result` is in the public JQF API | Hard to replace | From the code |
| 10 | No errors on malformed input | Corruption looks like "no match" | From the code |
| 11 | Results point into pooled buffers | Risk of silent corruption | From the code |
| 12 | Smaller semantic surprises | Low | Measured |

### Correctness and safety

#### 1. A deeply nested value crashes the process

`gjson.ValidBytes` is recursive and has no depth limit. A value of the form `{"a":[[[...]]]}` overflows the Go stack:

| Depth | Size | Result |
|---|---|---|
| 5,000,000 | 10 MB | valid |
| 6,000,000 | 12 MB | `fatal error: stack overflow` |

The size limit of a value is 16 MB, so the crashing value is allowed through to validation. A stack overflow cannot be
recovered in Go, so no interceptor can catch it.

- **gRPC and the Go library**: exposed. The value arrives as raw bytes and goes straight to `IsValid`. Not run end to end.
- **HTTP**: protected by accident. sonic rejects the body first, at a depth of about 4,100.
- **MCP**: not checked.

#### 2. Timestamp analysis is quadratic in the nesting depth

`findWriteTimestampPaths` calls `ForEach` at every level, and each call scans everything nested below it again. Every
level also keeps its own full path string. This runs on set, for any value that contains the text `morodb_internal`.

| Depth | Size of the value | Time | Peak memory of the process |
|---|---|---|---|
| 10,000 | 20 KB | 0.22 s | not measured |
| 20,000 | 40 KB | 0.78 s | 0.45 GB |
| 40,000 | 80 KB | 3.2 s | 1.7 GB |

So a small value can exhaust the memory, well before drawback 1 applies. HTTP is limited by the same sonic depth check,
but a large payload placed below a few thousand levels is still scanned once per level.

#### 3. Duplicate keys: the first one wins

`IsValid` accepts `{"a":1,"a":2}`, and there is a test that expects it. gjson and sjson then use the first `a`, while
`encoding/json` and most clients use the last.

- **Filters**: `a = 1` matches and `a = 2` does not, but a client that reads the document sees `2`.
- **Preconditions**: the same, so a conditional set can be decided on a value the client never sees.
- **Timestamps**: the analysis finds every duplicate, but sjson always sets the first:
  - `{"a":<marker>,"a":<marker>}` becomes `{"a":"T","a":<marker>}`: the internal marker is returned to the client.
  - `{"a":1,"a":<marker>}` becomes `{"a":"T","a":<marker>}`: the plain value `1` is overwritten as well.

#### 4. Numbers are float64

`Result.Num` is a float64, and so are the JQF operands, so integers above 2^53 are rounded. For `{"id":9007199254740993}`:

- `id = 9007199254740992` matches, although the values differ.
- `id > 9007199254740992` does not match, although it should.

This affects snowflake-style ids, nanosecond timestamps and large counters. The JQF spec mentions float64 only for
detecting contradictions. The stored value itself keeps its exact text. gjson has `Raw`, `Int()` and `Uint()`, but we
do not use them for comparisons.

`1e400` is valid JSON and is read as `+Inf`, so `n > 1` matches it.

#### 10. No errors on malformed input

`Parse`, `Get` and `ForEach` return no errors. If a stored value is ever damaged, filters treat its fields as missing:
a list skips the document or, with `not present`, returns it. Nothing is logged. We rely fully on the validation at
write time.

#### 11. Results point into pooled buffers

`BytesToString` shares memory with the value, and `Result.Str` and `Result.Raw` are usually slices of it. List and watch
give the buffer back with `compression.Reuse` after a filter does not match.

This is safe today, because `Apply` returns only a bool. It breaks silently if a `Result` or a string from it is kept
past `Reuse`. `ApplyExplain` already keeps such strings in its trace, and is safe only because the explain path never
reuses the value. The compiler does not enforce any of this.

#### 12. Smaller semantic surprises

- A lone surrogate such as `"\ud800"` is valid and is read as `U+FFFD`, so different strings can compare equal.
- The marker is searched for as plain text before parsing. If its key is written with an escape
  (`"\u006dorodb_internal"`), it is the same JSON, but it is not recognised and is stored as plain data.

### Performance

#### 5. Every condition scans the document again

There is no index or parsed form to share, so the cost depends on the position of the field and on the number of
conditions. On a 548 KB document with an array of 10,000 items:

| Filter | Time |
|---|---|
| Field at the start | 0.08 µs |
| Field at the end | 305 µs |
| Missing field | 316 µs |
| 4 fields at the end, with `AND` | 1,222 µs |
| `items[9999].id` | 676 µs |
| `items[].id`, match in the last item | 1,941 µs |

- A missing field always costs a full scan, which is the common case for `not present` and for mixed documents.
- The shared-prefix grouping in `compile.go` helps only for conditions of the same group with the same first two
  segments, or with the same `[]`. Top-level fields are never grouped.
- That grouping is about 390 lines that exist mostly to work around the repeated scans.
- A list repeats this for every document of the keyspace, and a watch for every change of every filtered subscription.
- The existing benchmarks use small documents with fields near the start, so they do not show any of this.

#### 6. Each timestamp rewrites the whole value

`sjson.SetBytes` finds one path and returns a new copy of the document, so N timestamps cost N scans and N copies:

| Timestamps in a value | Size | Time, including the analysis |
|---|---|---|
| 1,000 | 50 KB | 19 ms |
| 2,000 | 100 KB | 97 ms |
| 4,000 | 200 KB | 401 ms |
| 8,000 | 400 KB | 1,347 ms |

The replacement is not cached. It is repeated on every read of the change from the log, until the log is merged.

### Maintainability

#### 7. Path strings need escaping, in two places

A field name has to be turned into gjson's path language and back, and a missed character silently reads another field.

- There are two escapers with different character sets: `escapeGjsonKey` for JQF and `pathEscaper` for timestamps.
- `compileLinearPath` needs special cases, because gjson treats `1` as both an index and a field name, and a leading
  `..` as JSON lines.
- A new special character in a gjson update can break this without a compile error.

The escaping is correct today: 300,000 random documents for each escaper, with special characters in the names, gave no
wrong result.

#### 8. sjson path syntax is stored on disk

`WriteTimestampPaths` is saved in the metadata of the log entries as escaped sjson paths. Any replacement of sjson, or a
change in its syntax, has to keep reading the paths in logs that are not merged yet.

#### 9. `gjson.Result` is in the public JQF API

`CompiledFilter.Apply` and `ApplyExplain` take a `gjson.Result`, so users of `pkg/jqf` need gjson, and replacing it is a
breaking change. The validator also builds `gjson.Result` values by hand, so it depends on how `Type`, `Str`, `Num` and
`Raw` relate to each other inside the library.

#### Also

- `gjson.Result` coerces types: `Bool()` is true for the string `"true"`, and `Array()` wraps a non-array. Every
  comparison has to check `Type` or `IsArray()` first, in both `compile.go` and `explain.go`.
- Two JSON parsers are in use. HTTP decodes with sonic and storage validates with gjson, and they disagree on the
  allowed depth. The same value can be accepted by gRPC and rejected by HTTP.

## What it does well

- No allocations while filtering, in all the measured cases.
- Stops early: a field at the start of a large document takes under 0.1 µs.
- The exact text of the document is kept, including numbers, key order and whitespace.
- Field names that are escaped, empty or made of digits are resolved correctly, for filters and for timestamps.
