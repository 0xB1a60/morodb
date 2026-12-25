# jsonscan: a streaming JSON scanner to replace gjson and sjson

Status: design. The scanner for filters is in `internal/jsonscan`, but nothing uses it yet. The rest is a prototype
outside the repository. The current use and its problems are in [GJSON.md](GJSON.md).

## Summary

- One small package, `internal/jsonscan`, replaces every use of gjson and sjson, and is faster than both gjson and sonic at
  each of our jobs that was measured.
- It never builds a tree. Each job is **one forward pass** with a fixed amount of state, 64 bytes at a time.
- `IsValid(io.Reader)` checks a document of any size with one 32 KB buffer, at nearly the speed of a `[]byte`.
- Filters and explain need two small assembly loops for each platform. Validation also needs `GOEXPERIMENT=simd`.
- **The speed on arm64 is not measured yet**, and we ship it for Linux, macOS and Windows. See [Platforms](#platforms).

All numbers are from a prototype outside the repository, in nanoseconds, on amd64. The fastest is bold.

| Job | Document | gjson / sjson | sonic | jsonscan |
|---|---|---|---|---|
| Validate | 0.2 KB nested | 207 | 284 ¹ | **158** |
| | 0.3 KB | 450 | 747 ¹ | **319** |
| | 5 KB | 6,343 | 9,641 ¹ | **4,094** |
| | 548 KB | 648,418 | 954,799 ¹ | **420,673** |
| | indented | 235,872 | 295,559 ¹ | **162,962** |
| | 155 KB, long strings with escapes | 110,428 | 11,815 ¹ | **7,685** |
| | long strings, Japanese and Russian | 164,193 | 92,056 ¹ | **15,093** |
| Validate from an `io.Reader` | 0.3 KB | n/a | n/a | **362** |
| | 548 KB | n/a | n/a | **436,808** |
| 1 field at the start | 0.3 KB | 50 | 32 | **20** |
| 1 field at the end | 0.3 KB | 271 | 81 | **64** |
| | 5 KB | 3,138 | 459 | **367** |
| | 548 KB | 303,558 | 52,417 | **43,367** |
| | long strings with escapes | 57,280 | 10,132 | **7,926** |
| Missing field | 0.3 KB | 269 | 119 | **99** |
| | 548 KB | 296,268 | 53,480 | **44,266** |
| Nested field, `user.profile.address.city` | 0.2 KB | 201 | 129 | **116** |
| 4 fields | 0.3 KB | 1,143 | 402 | **140** |
| | 548 KB | 1,212,002 | 215,574 | **43,979** |
| `items[].id`, match in the last item | 0.3 KB | 965 | not run | **194** |
| | 548 KB | 1,478,973 | 5,334,963 ² | **310,944** |
| Replace 1 write timestamp | 0.1 KB | 422 | n/a | **13** |
| Replace 1,000 write timestamps | 50 KB | 30,744,250 | n/a | **8,107** |

¹ `sonic.Valid` with `utf8.Valid`. It is not a full check: it accepts `"\q"`, `"\u00zz"` and raw line breaks in strings.
² From an earlier run of the same document.

No jsonscan case allocates. Some leads are small, 5 to 20% over sonic for a single field, so they can differ on another
CPU.

## Goals

1. `IsValid(io.Reader)` with constant memory.
2. Cover everything gjson and sjson do for us: validation, finding and replacing write timestamps, filters, explain.
3. No allocations per document when validating or filtering, except for the cases listed under [Memory](#memory).
4. Faster than gjson and sonic at every job we have, on amd64 and arm64.
5. Time linear in the document size for any input, and no input that can crash the process.
6. No path strings, so no escaping.

Not goals: decoding into Go structs, a query language, modifiers, or editing JSON in general.

## What a reader does and does not save

Every place that uses gjson today already holds the whole value as `[]byte`:

| Source | Why it is already in memory |
|---|---|
| gRPC | protobuf decodes the field into a `[]byte` |
| HTTP | sonic decodes the body, and the value is then written to SQLite as a whole |
| Stored values | MinLZ and S2 are used in their block formats, which are decompressed as a whole |

So `IsValid(io.Reader)` alone will **not** lower the memory use of morodb. It is useful for callers who have a file or a
network stream. The savings for us come from the single pass, from not copying, and from bounded state.

For this reason the scanner has one core with two entry points: `[]byte` without a copy, and `io.Reader` with a window.
Filters accept only `[]byte`, because a matching document has to be returned as a whole anyway.

## API

```go
package jsonscan

// IsValid reports whether r holds exactly one JSON object.
// The error is only for a failed read, invalid JSON is (false, nil).
func IsValid(r io.Reader) (bool, error)

// IsValidBytes is IsValid for a document that is already in memory. It does not copy or keep b.
func IsValidBytes(b []byte) bool

// Span is a byte range [Start, End) of a document.
type Span struct{ Start, End uint32 }

// Check validates b and returns the spans of the write timestamp markers, in one pass.
// The spans are appended to dst. The error says what is wrong, and at which offset.
func Check(dst []Span, b []byte) ([]Span, error)

// ReplaceSpans replaces every span of b with value, in place, and returns the shortened b.
// value must not be longer than any of the spans.
func ReplaceSpans(b []byte, spans []Span, value []byte) []byte

// Value is one value of a document. It points into the document.
type Value struct {
    Kind Kind // Missing, Null, False, True, Number, String, Array, Object
    Raw  []byte
}

// Program is a set of paths, each with a check, compiled to be evaluated together.
type Program struct{ /* ... */ }
```

`IsValid` returns `(bool, error)` and not just `bool`, because a failed read says nothing about the document.

`Program` is built by `pkg/jqf`. Its public API loses gjson: `CompiledFilter.Apply(doc []byte, ctx EvalContext) bool`.

### What replaces what

| Today | Replacement |
|---|---|
| `gjson.ValidBytes` and `utf8.Valid` in `internal/json/validate.go` | `Check`, or `IsValidBytes` where markers do not matter |
| `Parse` and `ForEach` in `internal/json/analyze.go` | `Check` |
| `sjson.SetBytes` in `writetimestamps.go` and `mergelog.go` | `ReplaceSpans` |
| `Parse` and `Get` in list, watch, preconditions | `CompiledFilter.Apply` on the bytes |
| `explain.go` | The same scanner, without stopping early, recording a `Value` for each condition |
| Hand-built `gjson.Result` in `solve.go` and `validate.go` | `jsonscan.Value` |

## How it works

### 1. Validation

The document is read in blocks of 64 bytes. Each block becomes a few 64-bit masks, one bit per byte: quotes, backslashes,
opening and closing brackets, colons, commas and whitespace. From there almost everything is arithmetic on whole masks:

1. **Strings**: escaped quotes are removed, then a carry-less multiplication gives all the bytes inside strings.
2. **Grammar**: a shift, or an addition when there is whitespace, moves each token to the position of the next one. "After
   a colon comes a value" is then one AND for the whole block, not one branch for each token.
3. **Objects and arrays**: a comma followed by a colon belongs to an object, any other to an array. This is compared with
   the open container only at brackets, so the loop runs once per bracket and not once per token.
4. **Nesting**: one bit per level. With a limit of 1,024 levels that is 128 bytes on the stack. Deeper documents are
   rejected, so the stack overflow of gjson cannot happen.
5. **Numbers and literals** are the only values that are read byte by byte.
6. **Long strings** have a shorter loop, which stays in the string while all escapes are `\"` or `\n`.
7. **UTF-8** is checked with the lookup algorithm of Keiser and Lemire, only if there is a non-ASCII byte.

With a reader, the same code runs on a window of 32 KB. The masks that cross a block, and the state of a number that is
cut in the middle, are kept between windows. A 10 MB string or number needs no more memory than a short one.

### 2. Write timestamps

A marker is an object with exactly two scalar fields, so it never contains another bracket. When `Check` reaches a `}`
whose previous bracket is a `{`, it compares the object with the marker, and gives up at the first wrong field. This is
part of validation, and is included in its times. The top-level object is never a marker, as today.

This makes the analysis linear. Today it is quadratic in depth: 3.2 s and 1.7 GB for an 80 KB value.

`Check` returns byte ranges instead of paths, and these are stored in the log metadata. The value is stored unchanged, so
the ranges stay correct after compression and decompression.

The replacement is always shorter than the marker: at most 27 bytes against at least 49. `ReplaceSpans` can thus move the
document together in place, once, with no allocation. Today N timestamps make N copies: 1.3 s for 8,000 of them.

In-place replacement needs a buffer that nobody else reads. This has to be verified for each caller first.

### 3. Filters

All paths of a filter are merged into one tree when it is compiled:

```
user.age >= 18 AND user.name starts "A" AND orders[].price > 100

(root)
├── user
│   ├── age      → condition 0
│   └── name     → condition 1
└── orders
    └── []
        └── price → condition 2
```

The document is then read once, together with this tree:

1. A key that is in the tree: go into its value. Any other key: **skip** the value without looking at its contents.
2. At a condition: compare the raw bytes, and store the answer as one bit.
3. After each answer: update the AND/OR groups above it. A group that is decided also removes all of its other
   conditions, so their values are skipped from then on. Stop as soon as the result is known.
4. When all the wanted keys of an object were seen, skip the rest of the object.
5. **Put off expensive values.** An array that has to be searched, or a string over 512 bytes, is only skipped and
   remembered while cheaper conditions are open. If these do not decide the result, the remembered values are evaluated,
   the shortest first.

Without step 5 a single pass can be slower than today: `age = 31 AND items[].price > 500` took 85 µs against 35 µs, as
the large array comes before `age` in the document. With it, it takes 4.7 µs.

This removes the prefix and fan-out grouping in `compile.go`, about 390 lines, because sharing is now the default.

The rules of the current evaluator that are kept:

| Case | Rule |
|---|---|
| Path not found | The answer of the condition for a missing value, computed once when compiling. True for `not present` and `not within`, false for the rest |
| `[]` with a positive operator | One bit, set by the first element that matches |
| `[]` with a negated operator | The opposite of that bit, known only at the end of the array |
| `[n]` and a field named `"0"` | Different nodes: `[n]` only matches arrays, a field only objects |
| `x present AND x.y = 1` | A node can have both conditions and children |

Comparing without allocating:

- **Strings**: without a backslash, the raw bytes are compared with the operand. With one, the string is decoded into a
  reused buffer first.
- **Numbers**: up to 15 digits are converted directly, with the same result as `strconv.ParseFloat`. The rest uses
  `ParseFloat`.
- **Dates**: parsed by hand. Today every date in a document goes through a regular expression, and `parseDateLiteral`
  builds its error message with `fmt.Errorf` even if the date is valid. That costs 8 allocations per date.

**Damaged documents** do not match, as today. The scanner checks every offset and reports the damage, so it can also be
logged. Today it leaves no trace.

**Explain** uses the same tree and the same checks, so it cannot differ from `Apply`. It does not stop early or put values
off, and remembers the value each condition was checked on. The texts that are the same for every document, like
`Filter: age > 30`, are built once per filter instead of once per document.

**Filters of any size** work. The conditions are bits in a list of 64-bit words, one word for up to 64 conditions. From 12
keys in the same object on, a map finds the key.

#### Results for whole filters

The complete evaluation was prototyped, with all operators, groups, `[]` and explain. In nanoseconds, without
allocations:

| Document | Filter | Today | jsonscan | |
|---|---|---|---|---|
| 0.2 KB | `age > 30` | 95 | 71 | 1.3x |
| | `status = "active"` | 113 | 100 | 1.1x |
| | `description contains "text"` | 220 | 232 | **0.95x** |
| | 7 conditions with `AND` | 549 | 290 | 1.9x |
| 0.2 KB nested | 1 nested field | 261 | 241 | 1.1x |
| | 6 conditions on 3 objects | 1,202 | 513 | 2.3x |
| 0.3 KB | `orders[].price > 100` | 605 | 256 | 2.4x |
| 0.6 KB | `created_at > 2025-01-01T00:00:00Z` | 1,286 | 198 | 6.5x |
| | `created_at within 24 hours AND updated_at >= 2025-01-01` | 2,918 | 320 | 9.1x |
| 70 KB | `age >= 18`, at the end | 36,000 | 4,884 | 7.4x |
| | 3 fields at the end | 108,320 | 5,022 | 22x |
| | `items[].price > 500 OR age = 30` | 258,217 | 4,887 | 53x |
| | `items[].tags includes "zz"` | 281,290 | 146,130 | 1.9x |
| 75 KB of escaped text | `a contains "zz"` | 136,316 | 63,451 | 2.1x |

Large filters:

| Document | Filter | Today | jsonscan | |
|---|---|---|---|---|
| 0.2 KB | 64 / 65 values of one field with `OR` | 5,257 / 5,559 | 972 / 964 | 5.4x / 5.8x |
| | 500 values of one field with `OR` | 43,087 | 7,312 | 5.9x |
| | 200 different fields with `OR` | 40,420 | 1,566 | 26x |
| 70 KB | 200 conditions in 100 groups | 3,662,965 | 8,394 | 436x |

Explain, with its allocations:

| Document | Filter | Today | jsonscan | |
|---|---|---|---|---|
| 0.2 KB | 1 condition | 967, 19 allocs | 402, 8 allocs | 2.4x |
| | 5 conditions | 4,384, 72 allocs | 1,278, 25 allocs | 3.4x |
| 70 KB | 3 conditions | 552,828, 6,055 allocs | 109,071, 20 allocs | 5.1x |

46 of the 47 filters that were measured are faster than today, one is about 5% slower. Small indented documents with one
condition gain the least. Compiling a filter with one condition takes 396 against 333 ns, and with five conditions 1.5
against 3.5 µs.

A first prototype without the checks for damage and without support for large filters was 10 to 30% faster on small
documents. It caught a panic instead, which the lint rules forbid.

### 4. Skipping, the loop that decides the speed of filters

Most of a document is usually not interesting to a filter. Stored documents are already validated, so skipping an object
or array only needs its closing bracket. For each block of 64 bytes:

1. Get the bytes inside strings, as in validation.
2. Look only for the kind of bracket that is skipped: `{}` or `[]`. In a valid document the other kind cannot matter.
3. A closing bracket right after an opening one cancels it out. Only if enough others are left to end the value, look for
   the exact position. This avoids most of the mispredicted branches.
4. A block that is entirely inside a string is passed over after the first comparison.

A long string is skipped by looking for quotes only, and checking the backslashes in front of each one.

Skipping uses a counter and not a stack, so the depth of a stored document does not matter.

What was tried for one field at the end of the 548 KB document:

| Version | Time |
|---|---|
| gjson | 304 µs |
| Plain Go, 8 bytes at a time | 912 µs |
| Plain Go, 64-byte masks | 438 µs |
| AVX2 through `archsimd` | 117 µs |
| The same, with step 3 | 79 µs |
| The same, with fewer spilled registers | 70 µs |
| sonic | 52 µs |
| Go assembly | **43 µs** |

The assembly is needed because the compiler checks for `POPCNT` in each block and keeps too few values in registers.

### Platforms

| Platform | Plan |
|---|---|
| amd64 with AVX2, BMI, POPCNT and PCLMULQDQ (Intel since 2013, AMD since 2015) | The measured version |
| Older amd64 | Plain Go, chosen when the process starts |
| arm64 (Apple, Graviton) | NEON. Written, and tested in an emulator. **The speed is not measured** |
| Validation built without `GOEXPERIMENT=simd` | Plain Go, chosen by a build tag |

The part that filters and explain need is in `internal/jsonscan`. It has two assembly loops for each platform, one for
skipping a container and one for the end of a string. Everything else is the same Go code on all platforms. **It does not
need the experiment flag**, so people who import morodb get the fast version too. Skipping small objects runs at 15.6 GB/s
with AVX2 and 0.56 GB/s in plain Go. Validation still needs the flag, and its own NEON version.

**Plain Go does not reach the goal.** For validation it only matches gjson, and for one field at the end of a large
document it is up to about 45% slower. So gjson can only be removed everywhere once validation has a NEON version too.

Two consequences of the experiment flag, for validation only:

- It has to be set in the Dockerfile, in the release builds for every platform, and in CI. Otherwise we silently ship and
  test the slow version. A test should fail if the fast version is not active.
- **People who import morodb as a library build it themselves**, and get plain Go unless they set the flag as well. If
  this matters, the validator can also be written in assembly, which needs no flag but is much harder to maintain.

The experimental API can change with every Go release, so a Go update can need changes here. Plain Go keeps working.

## Memory

| Job | Memory |
|---|---|
| `IsValid(reader)` | One 32 KB buffer and about 400 bytes of state, reused through a `sync.Pool` |
| `IsValidBytes` | A few hundred bytes on the stack |
| `Check` | The same, plus 8 bytes per marker |
| `ReplaceSpans` | None, in place |
| Filter | A few hundred bytes, reused between documents |
| Filter on a string with escapes | One reused buffer, as large as the string |

### Duplicate keys

`Check` accepts them, as today. This keeps the difference with clients that use the last one, described in
[GJSON.md](GJSON.md).

**Filters change slightly.** In jsonscan the first key always wins. gjson keeps looking if the rest of the path is missing
in the first one, so `a.c = 2` matches `{"a":{"b":1},"a":{"c":2}}` today, and would not match any more.

Rejecting them conflicts with being the fastest. The validator gains most of its speed from never looking at a key, and
this check has to hash and compare every one of them. With the first, slower prototype it added about 300 µs to the 548 KB
document, which would make validation slower than gjson. It also needs memory for the keys of all open objects.

It could be an option of the keyspace or of the set request, so that only those who need it pay for it.

## Behaviour changes

| Case | Today | jsonscan |
|---|---|---|
| Nesting over 1,024 levels | Accepted, crashes at about 6 million | Rejected on set |
| Integers above 2^53 | Rounded | The same at first, exact within int64 after the last step |
| Path through a duplicate key | The first one that has the rest of the path | The first one |
| Lone surrogates such as `"\ud800"` | Accepted | Accepted |

Documents that are already stored stay readable in all of these cases.

Exact integers also need a change in JQF itself. Its parser turns the operand into a float64, and the contradiction
checks are specified on float64.

## Testing

Speed at this level comes from code that is easy to get subtly wrong. While prototyping, the random tests found a control
character after a backslash that was accepted. So they are part of the design, not an extra:

| Compared with | Prototype |
|---|---|
| `utf8.Valid` and `gjson.ValidBytes`, on damaged documents | 3,000,000 agree |
| The same, on long strings full of escapes | 400,000 agree |
| The same, from a reader with random window and read sizes | 250,000 agree |
| `utf8.Valid`, on damaged UTF-8 | 1,500,000 agree |
| A simple search for the closing bracket | 300,000 agree |
| Finding and replacing markers with a plain gjson walk | 100,000 agree |

| Today's JQF evaluator, with random filters on random documents | 1,008,675 agree, 19,075 of them on filters with up to a few hundred conditions |
| Today's explain, the whole trace | 252,166 are identical |
| The existing JQF tests, running on the new evaluator and explain | All pass |
| The arm64 machine code against a reference, in QEMU without an operating system | 3,500,000 random inputs agree |
| Damaged documents in filters and explain | 188,240 without a crash or an endless loop |
| Dates against `parseDateLiteral`, numbers against `ParseFloat` | 600,000 and 3,000,000 agree |

The random documents for filters have no duplicate keys, as the answer can differ there.

Still to be added:

- **All tests on a real arm64 machine**: QEMU only ran the assembly, not the Go code around it.
- **All versions against each other**: AVX2, NEON and plain Go have to give the same answers.
- **Limits**: 16 MB of `[`, thousands of markers, long runs of backslashes. Each has to finish in linear time.
- **Speed**: the table at the top as a benchmark in CI, against gjson and sonic, on amd64 and arm64.
- gjson stays as a test-only dependency for these comparisons.

## Order of work

Each step can be released alone.

1. **Validation and timestamps**: `IsValid`, `IsValidBytes`, `Check`, `ReplaceSpans`, for AVX2 and plain Go, with the
   experiment flag in all builds. Fixes the crash and the quadratic analysis, and removes sjson.
2. **Filters**: the path tree, the new `Apply` and explain, as prototyped, then the solver. The scanner is done.
3. **arm64**: measure filters on real hardware, and write the NEON version of the validation. Until then validation uses
   plain Go there, and is slower than sonic.
4. **Remove gjson** outside of tests.
5. **Exact integers** in JQF.

`internal/jsonscan` has about 570 lines of Go and 390 of assembly, for both platforms and without tests. The prototype of
filters and explain has 600 dense lines of Go, the one of validation about 600. This is the real price: we would maintain
it instead of a well-known library.

## Decisions needed

| # | Question | Proposal |
|---|---|---|
| 1 | Maximum depth | 1,024. HTTP already stops at about 4,100 |
| 2 | Reject duplicate keys on set? | Not by default, as it makes validation slower than gjson. As an option, if needed |
| 3 | Store ranges instead of paths in the log metadata? | Yes. Logs with timestamps that are not merged yet need a merge before the upgrade, or a one-time conversion |
| 4 | Is plain Go good enough for people who import morodb without the flag? | Yes, with a note in the README |

## How it was measured

Go 1.27.5 with `GOEXPERIMENT=simd`, i7-8700K, gjson v1.22.1, sjson v1.2.12, sonic v1.16.0, best of 3 short runs. The
548 KB document is an array of 10,000 small objects between a few top-level fields.

The filter numbers in the first table are only for finding the fields. The ones for whole filters are in
[Filters](#3-filters). simdjson-go and fastjson were not compared. Newer CPUs and real
documents will give other ratios.
