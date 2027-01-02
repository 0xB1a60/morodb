# JQF — JSON Query Filter Language Specification

**Version 0.1**

---

## 1. Overview

JQF is a filter language for matching JSON documents against a boolean expression. An expression is one or more
**conditions** joined by `AND` / `OR`, optionally grouped with parentheses. Parsing produces a tree of `Group` and
`Condition` nodes.

---

## 2. Grammar

```ebnf
filter      = expr EOF ;

expr        = primary { connective primary } ;
connective  = "AND" | "OR" ;
primary     = "(" expr ")" | condition ;

condition   = path operator ;
operator    = comparison-op value
            | "present"
            | "not" "present"
            | "includes" value
            | "not" "includes" value
            | "starts"         STRING
            | "not" "starts"   STRING
            | "ends"           STRING
            | "not" "ends"     STRING
            | "contains"       STRING
            | "not" "contains" STRING
            | "within"         duration
            | "not" "within"   duration
            | metric "(" limit [ "," limit ] ")" vector ;

comparison-op = "=" | "!=" | ">" | "<" | ">=" | "<=" ;

metric      = "cosine" | "euclidean" ;
limit       = ( "<" | "<=" | ">" | ">=" ) NUMBER ;
vector      = "[" NUMBER { "," NUMBER } "]" ;

duration    = NUMBER duration-unit ;
duration-unit = "hours" | "minutes" | "seconds" ;

path        = segment { path-suffix } ;
path-suffix = "." segment
            | "[" integer "]"
            | "[]" ;
segment     = IDENT | STRING ;           (* IDENT is not AND or OR, see §3.1 *)

value       = STRING | NUMBER | DATE | "true" | "false" ;

IDENT       = ( LETTER | "_" ) { LETTER | DIGIT | "_" } ;
STRING      = '"' { char } '"' ;
NUMBER      = [ "-" ] DIGIT { DIGIT } [ "." DIGIT { DIGIT } ] [ exponent ] ;
exponent    = ( "e" | "E" ) [ "+" | "-" ] DIGIT { DIGIT } ;
DATE        = YYYY "-" MM "-" DD [ "T" HH ":" MM ":" SS [ "." frac ] [ tz ] ] ;
tz          = "Z" | ( "+" | "-" ) HH ":" MM ;
integer     = DIGIT { DIGIT } ;          (* non-negative integers only *)
```

Whitespace is insignificant. An empty or all-whitespace expression is a parse error.

---

## 3. Tokens

### 3.1 Keywords

`AND` and `OR` are reserved: a field with one of these names needs quotes, `"AND" = 1`.

All the others have their meaning only where the grammar expects them, and are field names in a path: `not`, `present`,
`includes`, `starts`, `ends`, `contains`, `true`, `false`, `within`, `hours`, `minutes`, `seconds`, `cosine`,
`euclidean`. So these need no quotes: `contains contains "a"`, `not not present`, `true = true`, `meta.hours > 8`,
`cosine cosine(< 0.3) [0.12, -0.5]`.

Keywords are case-sensitive — `and`, `NOT`, `TRUE`, etc. lex as plain identifiers, not keywords.

### 3.2 Identifiers

Starts with a Unicode letter or `_`, continues with letters/digits/`_`. E.g. `age`, `first_name`, `_private`.

### 3.3 Strings

Double-quoted. The only recognized escape is `\"`; all other backslash sequences pass through literally. A quoted string
can be used as either a path segment or a value, which lets field names contain dots, spaces, or the reserved `AND` and `OR`
(e.g. `"zip.code"`, `"AND"`).

### 3.4 Numbers

Optional leading `-`, one or more digits, optional `.` and more digits, optional exponent such as `e-05`. Stored as IEEE 754 doubles. A standalone `-` not
followed by a digit is a lexical error. The same token form is used for `within` magnitudes, where fractions
(`1.5 hours`) are allowed.

### 3.5 Dates

An unquoted literal lexes as a `DATE` token whenever it begins with the unambiguous `YYYY-MM-DD` shape, but only where a
`value` is expected. Elsewhere, a leading digit run that doesn't match that shape lexes as a plain `NUMBER`. See §5.2
for valid forms.

### 3.6 Operators

`=`, `!=`, `>`, `<`, `>=`, `<=`. A bare `!` not followed by `=` is a lexical error.

### 3.7 Structural tokens

`(`, `)`, `.`, `,`, `[`, `]`, `[]` — `[]` lexes as a single fan-out token when `[` is immediately followed by `]`.

---

## 4. Paths

A path is one or more segments separated by dots, array-index suffixes, or fan-out suffixes. The first segment must be a
field name (quoted or unquoted); a leading `.` is a parse error.

| Kind         | Syntax   | Example      |
|--------------|----------|--------------|
| Field name   | `IDENT`  | `address`    |
| Quoted field | `STRING` | `"zip.code"` |
| Array index  | `[n]`    | `[0]`        |
| Fan-out      | `[]`     | `[]`         |

**Dot notation:** `address.city`, `user.profile.address.city`

**Array index:** `[n]` selects a zero-based index. `n` must be a non-negative integer literal (no floats, no negatives);
an index too large for the parser's internal integer type is a parse error. E.g. `orders[0].price`, `matrix[0][1]`.

**Fan-out** (`[]`): expands over all array elements. It must not be the final segment — it must be followed by `.field`.
`orders[] present` is a parse error; `orders[].price` is valid. See §10 for evaluation semantics.

---

## 5. Conditions

A condition is a path followed by an operator.

### 5.1 Comparison operators (`=`, `!=`, `>`, `<`, `>=`, `<=`)

Apply to `string`, `number`, `bool`, or `date` values. For `bool` and `string`, only `=`/`!=` are valid (no ordering,
a parse error). All four ordering operators work for `number` and `date`.

```
age > 30
name = "Alice"
status != "inactive"
active = true
created_at > 2025-01-01
created_at <= 2025-06-15T09:00:00Z
```

The right-hand value must be a quoted `STRING`, `NUMBER`, unquoted `DATE`, or `true`/`false`. Unquoted bare words are
never valid values.

### 5.2 Date type

A date value is `YYYY-MM-DD` (date-only) or `YYYY-MM-DDTHH:MM:SS` (datetime), with optional fractional seconds and/or
offset (`Z` or `±HH:MM`).

| Form                      | Example                         |
|---------------------------|---------------------------------|
| Date-only                 | `2025-01-01`                    |
| Datetime, no offset (UTC) | `2025-01-01T12:00:00`           |
| Fractional seconds        | `2025-01-01T12:00:00.123456789` |
| `Z` offset                | `2025-01-01T12:00:00Z`          |
| Numeric offset            | `2025-01-01T12:00:00+02:00`     |

**Validation:** real calendar/clock rules apply (month 01–12, valid day-of-month including leap years, valid
minute/second, no trailing garbage, no missing required components). An offset-free datetime is interpreted as UTC.

**Document-side matching:** a date literal can be the right-hand side of `=`, `!=`, `>`, `<`, `>=`, `<=`, `includes`, or
`not includes`. The document field must be a JSON string that itself parses as a date; if it's missing, non-string, or
unparseable, the condition is `false` for every operator, including `!=` and `not includes` (never vacuously true).

**Date-only truncation:** if either side of a comparison is date-only, both sides are truncated to midnight UTC of their
calendar date before comparing — so `created_at = 2025-01-01` matches any time on that UTC date, and
`created_at > 2025-01-01` means "on or after 2025-01-02T00:00:00Z." This applies symmetrically regardless of which side
is date-only, and uniformly across `=`, the ordering operators, and `includes`/`not includes`. When neither side is
date-only, comparison uses the full-precision instant.

```
created_at = 2025-01-01                  -- matches any time on 2025-01-01 UTC
created_at > 2025-01-01                  -- matches from 2025-01-02T00:00:00Z onward
created_at < 2025-01-01T12:00:00+02:00   -- equivalent to < 2025-01-01T10:00:00Z UTC
reminders includes 2025-01-01            -- true if any array element falls on that date
```

Invalid examples (all parse errors): `2025-13-01` (bad month), `2025-02-30` (bad day), `2025-01-01T25:00:00Z` (bad
hour), `2025-01-01T12:00` (missing seconds, no such layout), `not-a-date-at-all` (doesn't lex as a date).

### 5.3 Presence operators

`present` / `not present` take no value and test field existence:

```
profile.avatar present
deleted_at not present
orders[5] not present
```

### 5.4 Array membership (`includes` / `not includes`)

Right-hand value may be `STRING`, `NUMBER`, `bool`, or `DATE`. For a date operand, non-date array elements are simply
skipped (not an error). Two `includes` of different values on the same path don't contradict each other, as an array
can hold both.

```
roles includes "admin"
roles not includes "banned"
scores includes 42
flags includes true
reminders includes 2025-01-01
```

### 5.5 String pattern operators (`starts` / `ends` / `contains`, and `not` forms)

Right-hand value must be a quoted `STRING` (no numbers, booleans, or dates). Matching is exact and case-sensitive. An
empty pattern always matches (or always fails, for `not` forms).

```
name starts "Al"
name not ends "bot"
description contains "search"
name starts "A" AND name contains "li"
```

### 5.6 The `within` / `not within` operator

Tests whether a document date field falls within an elapsed-time window of a caller-supplied reference instant ("now") —
e.g. recency checks.

**Syntax:**

```
path within duration
path not within duration

duration = NUMBER ( "hours" | "minutes" | "seconds" )
```

The magnitude may be fractional and must not be negative; the unit is mandatory and must be exactly `hours`, `minutes`,
or `seconds`.

**Operand:** only ever a date-valued field; there's no separate value operand. The document field must resolve to a
string parsing as a date — if not (missing, non-string, unparseable), `within` is `false` and `not within` is `true`
(never an error).

**Semantics:** given `fieldTime` (parsed document value), `now` (caller-supplied), and `duration`:

```
within:      abs(now - fieldTime) <= duration
not within:  abs(now - fieldTime) > duration
```

`within` is symmetric around `now` — it matches timestamps in the immediate past or near future equally; it doesn't
distinguish direction. The date-only truncation rule (§5.2) does **not** apply here; `fieldTime` always uses
full-precision instants. The comparison is inclusive (`<=`), so a field exactly `duration` away matches `within`.

**Validation (parse-time):** magnitude must be a plain `NUMBER` (not a string, date, or identifier); must not be
negative (zero is valid, and matches only when `fieldTime` exactly equals `now`); unit keyword is mandatory and must be
one of the three listed; the resolved duration must fit in a 64-bit nanosecond count (roughly 292 years max) — exceeding
that is a parse error.

```
created_at within 24 hours
created_at not within 24 hours
last_seen within 5 minutes
events[].at within 2 hours
```

Nothing in the implementation reads the wall clock internally — `now` is always supplied by the caller through
`EvalContext`. A filter with no `within`/`not within` anywhere is fully deterministic; evaluating the same
`(filter, document, now)` repeatedly always gives the same result.

### 5.7 Vectors (`cosine` / `euclidean`)

```
embeddings cosine(< 0.3) [0.12, -0.5, 0.33]
embeddings euclidean(> 0.05, < 0.3) [0.12, -0.5, 0.33]
```

Compares a vector of the document with the query vector after the limits, and matches when the distance is within them.

| Metric      | What it measures                                                                            | Range    |
|-------------|---------------------------------------------------------------------------------------------|----------|
| `cosine`    | The direction, not the length: 0 is the same one, 1 is unrelated and 2 is the opposite one  | 0 to 2   |
| `euclidean` | The straight-line distance between the two points                                           | 0 and up |

- There are one or two limits with `<`, `<=`, `>` or `>=`. Two are a lower and an upper one, in any order, and both have to
  hold. `=` and `!=` are errors, as a distance is almost never exactly equal.
- The query vector has 1 to 4096 numbers, which are rounded to float32. With `cosine` it can't have only zeros.
- The path has only field names. An index or a fan-out is an error, as a vector is never inside an array.
- `not` can't be used, `cosine(>= 0.3)` finds the vectors that are not close.

Which arrays of a document are vectors isn't part of the document, the caller supplies them with `EvalContext.Vectors`.
These never match, whether the limit is an upper or a lower one: a missing field, an array that isn't a vector, a vector
with another number of dimensions than the query, and with `cosine` a vector of only zeros.

### 5.8 The `not` modifier

`not` (lowercase) may appear before `present`, `includes`, `starts`, `ends`, `contains`, and `within`, negating the
operator. `not` before any other operator (e.g. `age not > 30`) is a parse error — negation of comparisons is expressed
via `!=` and the ordering operators themselves; there is no `not =` or `not >`.

---

## 6. Logical connectives

`AND` and `OR` have **no implicit relative precedence** — mixing them without parentheses is a parse error:

```
a = 1 AND b = 2 OR c = 3        -- error
(a = 1 AND b = 2) OR c = 3      -- valid
```

A pure chain of the same connective flattens into a single group and is always valid:

```
a = 1 AND b = 2 AND c = 3       -- AND(a=1, b=2, c=3)
```

Parentheses are required whenever `AND`/`OR` are mixed, and are legal (including redundantly or nested) anywhere else.
`AND`/`OR` missing an operand, or an unclosed/extra parenthesis, is a parse error.

---

## 7. Parse tree structure

A parsed filter has a root `Group` with:

- **Logic**: `"AND"` or `"OR"`
- **Conditions**: zero or more `Condition`s directly in this group
- **Groups**: zero or more nested sub-groups

The parser flattens same-logic chains and unwraps redundant single-condition wrappers, so the tree is as shallow as
possible.

Each `Condition` stores its operator as a string; negated operators use a `not_` prefix (`present` → `"present"` /
`"not_present"`, similarly for `includes`, `starts`, `ends`, `contains`, `within`). `Condition.Value` holds the
right-hand operand as one of: `string`, `float64`, `bool`, `DateValue`, `WithinValue`, or `VectorValue`; it is
`nil` for `present`/`not present`.

| Expression                       | Root                          |
|----------------------------------|-------------------------------|
| `age > 30`                       | AND(1 cond, 0 groups)         |
| `a = 1 AND b = 2`                | AND(2 conds, 0 groups)        |
| `(a=1 AND b=2) OR (c=3 AND d=4)` | OR(0 conds, 2 AND sub-groups) |

---

## 8. Validation rules

After parsing, the expression is checked for duplicate, contradicting and redundant conditions, and for filters that
match every document.

### 8.1 Duplicate conditions

A condition is a duplicate if another condition anywhere in the tree (even across separate `OR` branches) has the same
path, operator, and value:

```
age > 30 AND age > 30                                              -- error
(age > 30 AND city="Paris") OR (age > 30 AND city="London")        -- error (age > 30)
```

For `within`/`not within`, two conditions are duplicates if they resolve to the same elapsed duration regardless of unit
(`60 minutes` ≡ `1 hours`); `within` and `not within` themselves are never duplicates of each other.

For dates, two conditions are duplicates only if they have the same comparison point **and** the same date-only-ness —
`created_at = 2025-01-01T00:00:00Z` and `created_at = 2025-01-01` denote the same instant but are not duplicates, since
one is date-only and one isn't.

### 8.2 Contradictions

Detected when conditions in the same **AND scope** (reachable through only `AND` groups, never crossing an `OR`) make
simultaneous satisfaction impossible, and then across the whole filter (see the end of this section):

```
x present OR y not present                                  -- valid (separate OR branches)
x present AND x not present                                 -- error
```

Detected contradiction types:

- **Present/not present** on the same path.
- **Boolean equality**: `active = true AND active = false`.
- **String equality**: two different `=` values on the same path.
- **Equality and its negation**: `=`/`!=` with the same value, for every value type (`age = 30 AND age != 30`).
- **Equality across types**: two `=` values that match different kinds of JSON value (`x = "a" AND x = 5`,
  `x = 5 AND x = true`). A date matches a JSON string, so a string and a date are compared by the other checks only.
- **Numeric range**: effective lower/upper bounds across all numeric conditions on a path are computed; an empty or
  impossible range is an error (`age > 30 AND age < 10`, `age > 10 AND age < 10`). A `!=` contradicts a range only
  when the range leaves that value alone (see `!=` and collapsed ranges below).
- **Date range**: identical logic to numeric range, operating on each literal's comparison point rather than a raw
  float. `!=` behaves the same as for numbers. Since date-only truncation also applies when only the document is
  date-only (§5.2), the conditions contradict only when neither a datetime nor a date-only document value satisfies
  them all: `d = 2025-01-01T12:00:00Z AND d = 2025-01-01T13:00:00Z` is valid, as `"2025-01-01"` matches both.
  `within`/`not within` are excluded from range analysis, since they're relative to evaluation-time `now`, not a fixed
  point: `d < 2020-01-01 AND d within 1 hours` is valid.
- **Includes/not includes**: same value with both operators on the same path is a contradiction, and so is a value
  the `not includes` also matches: a string that is a date (`includes "2025-01-01" AND not includes 2025-01-01`), or a
  datetime on the day of a date-only `not includes`. Other different values are not.
- **String patterns**: two `starts` values contradict unless one is a prefix of the other (same logic for `ends` with
  suffixes). A negated pattern contradicts a positive one that already guarantees it: `starts "st" AND not starts
  "s"`, `ends "st" AND not ends "t"`, and `not contains` of any part of a `starts`, `ends` or `contains` value
  (`starts "ab" AND not contains "b"`). `contains` conditions never contradict each other, nor do `starts` and `ends`.
- **Empty negated pattern**: on a path without `[]`, `not starts ""`, `not ends ""` and `not contains ""` can never be
  true on their own (every string starts with, ends with and contains `""`, and a value that isn't a string fails them
  too), so they are an error wherever they appear, even in an `OR` branch.
- **Fixed value**: an `=` with a string, number or boolean fixes the value, so every other condition on the path must
  match it: `name = "s" AND name not starts "s"` and `x = "abc" AND x = 2025-01-01` contradict, while
  `name = "Alice" AND name starts "Al"` doesn't (§8.3 rejects it as redundant). `within` only needs that value to be
  a date (some evaluation time is near it), and `not within` always holds for some evaluation time. A date literal
  doesn't fix a value, as many strings stand for the same date.
- **Kind of value**: every condition needs the field to hold a certain kind of value, and two conditions needing
  different kinds contradict: `not present` needs it missing; `present` and `!=` (with a non-date value) need it
  present; a number operand of `=` or an ordering operator needs a number; `= true/false` a boolean;
  `includes`/`not includes` an array; the string patterns a string; date operands and `within` a string that parses
  as a date. `not within` holds for any kind. So `x = 1 AND x not present`, `x > 5 AND x starts "a"` and `x includes 1
  AND x > 0` contradict, while `x > 2025-01-01 AND x starts "2025"` is valid.
- **Fan-out paths**: positive conditions on a path containing `[]` may each be satisfied by a different element (§10),
  so equality, range and pattern combinations are not contradictions there (`orders[].price > 100 AND
  orders[].price < 10` is valid). A negated condition says no element matches its positive form, so it contradicts a
  positive condition whose matching element would always match that form too: present/not present (and any positive
  condition with `not present`), includes/not includes of the same element, `starts "ab"`/`not starts "a"` (and the
  other implied patterns above), `= "s"`/`not contains "s"`, `within`/`not within` of the same duration.
- **`within`/`not within` durations**: a `within` inside a `not within` contradicts (`x within 1 hours AND x not
  within 2 hours`), whatever the units; a wider `within` with a narrower `not within` is valid.
- **Vectors**: a vector has one length, so two query vectors of different lengths contradict. Limits of the same metric
  and the same query vector (equal as float32) have to leave a distance: `v cosine(< 0.1) [1, 2] AND v cosine(> 0.5)
  [1, 2]` contradicts. Nothing is concluded from different metrics or query vectors. A vector is an array, so the
  condition contradicts one that needs another kind of value. A limit that no distance, or every distance, is within is
  an error on its own, like `cosine(< 0)` or `euclidean(>= 0)`.
- **`!=` and collapsed ranges**: a `!=` on the only value a range leaves contradicts it (`x >= 1 AND x <= 1 AND
  x != 1`, and the same for dates). Numbers are float64, so `x > 1 AND x < 1.0000000000000002` contradicts as well.

The checks above work per AND scope. The whole filter is then checked as one formula, which catches what they can't
see:

- **Across `OR` groups**: a filter no document can match whichever branch each `OR` group takes is an error (`x = 1
  AND (x = 2 OR x = 3)`), and so is an `OR` branch that can never be true together with the rest of the filter (`x = 1
  AND (x = 2 OR y = 1)`: `x = 2` never matches).
- **Across related paths**: a key needs an object and an index or `[]` an array (§3), so conditions on a path and on
  the paths under it must agree: `a not present AND a.b = 1`, `a = 1 AND a.b present`, `a includes 1 AND a.b = 1`,
  `a.b = 1 AND a[0] present`, `a."0" = 1 AND a[0] = 1` and `o[0].p = 1 AND o[].p not present` contradict.

The evaluation time is free per path: `within` and `not within` on one path are checked against each other, but never
against conditions on another path. Patterns on a string that parses as a date are checked against each other as for
any string, but not against the date itself (so `x = 2025-01-01 AND x contains "s"` is accepted). Conditions and
groups of a top-level `AND` that test different top-level fields are checked apart, as they can't affect each other.
The whole-filter check, and the redundancy check below, stop after a fixed amount of work for the whole filter
(200,000 search steps) and then accept it; only filters with dozens of `OR` groups on the same fields reach it.

### 8.3 Redundant conditions

A condition or group that never changes which documents match is an error, like a duplicate:

- **Under `AND`**: it always holds when the rest of the filter does: `x present AND x = 1` (`x present`), `x starts
  "a" AND x starts "ab"` (`x starts "a"`), `age = 30 AND age > 20` (`age > 20`), `a.b = 1 AND a present`, `x = 1 AND
  (x present OR y = 1)` (the whole `OR` group), `v cosine(< 0.3) [1, 2] AND v cosine(< 0.5) [1, 2]` (the wider limit).
- **Under `OR`**: it only matches documents the rest of the filter already matches: `x present OR x = 1` (`x = 1`).

### 8.4 Filters that match every document

A filter that every document matches filters nothing, and is an error: `x present OR x not present`, `x not present OR
x != 5 OR x = 5`, `x present OR x.a not present` (a missing `x` has no `a`). Under a top-level `AND`, a group on its
own fields that always holds is reported the same way (`a = 1 AND (x present OR x not present)`).

```
x present OR x not present                                  -- error
x = 1 OR x != 1                                             -- valid (a missing x fails both)
```

---

## 9. Error handling

All errors are hard errors with no partial-parse/recovery mode, in three categories:

- **Lexical**: unexpected character, unterminated string, bare `!`, standalone `-`.
- **Parse**: unexpected/missing tokens, invalid date literal, invalid `within` duration, `not` before an unsupported
  operator, unclosed parens, trailing tokens, empty input.
- **Validation**: duplicate, contradicting and redundant conditions, and filters matching every document (§8).

Every lexical and parse error includes the offending part of the expression with a caret at the fault position. Of a
long line, such as one with a query vector, only the part around it is shown.
Validation errors usually span several conditions, so instead of a position they quote the conditions involved (or, for
a whole filter that can't match or always matches, say so).

---

## 10. Fan-out semantics

- **Positive** operators (`=`, `>`, `present`, `includes`, `starts`, `within`, …): true if **any** element from the
  fan-out satisfies the condition.
- **Negated** operators: the logical negation of the positive form — true iff **no** element satisfies it. This differs
  from "every element fails" whenever results are mixed.
- A fan-out over an empty, missing, or non-array collection makes every positive condition false and every negated
  condition true.
- Multiple fan-outs in one path compose: the "any" check ranges over the full cross-product of expansions.

This rule applies uniformly to every operator, including dates and `within`/`not within` — there is no special case.

---

## 11. Quick reference

| Operator                    | Syntax                 | Value type(s)              |
|-----------------------------|------------------------|----------------------------|
| `=` / `!=`                  | `path = value`         | string, number, bool, date |
| `>` `<` `>=` `<=`           | `path > value`         | number, date               |
| `present` / `not present`   | `path present`         | *(none)*                   |
| `includes` / `not includes` | `path includes value`  | string, number, bool, date |
| `starts` / `not starts`     | `path starts string`   | string                     |
| `ends` / `not ends`         | `path ends string`     | string                     |
| `contains` / `not contains` | `path contains string` | string                     |
| `within` / `not within`     | `path within duration` | date (document side only)  |
| `cosine` / `euclidean`      | `path cosine(< 0.3) [0.12, -0.5]` | vector          |

```
age > 30
name = "Alice"
active = true
profile.avatar present
address."zip.code" = "75001"
orders[].price > 50
roles includes "admin"
name starts "Al" AND name not ends "bot"
description contains "search"
user.email starts "admin" AND user.email ends "@example.com"
(status = "active" OR status = "pending") AND age > 18
created_at = 2025-01-01
created_at > 2025-01-01T12:00:00Z AND created_at < 2025-06-01
created_at within 24 hours
status = "archived" OR created_at within 24 hours
events[].at within 2 hours
reminders includes 2025-01-01
status = "active" AND embeddings cosine(< 0.3) [0.12, -0.5, 0.33]
```
