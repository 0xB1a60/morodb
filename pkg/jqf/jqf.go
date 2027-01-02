// Package jqf implements a compact, human-friendly filter language for JSON documents.
//
// A filter expression is parsed into a [Filter] containing a tree of [Group] and
// [Condition] values that the caller can inspect and evaluate freely.
//
// # Syntax overview
//
//	age > 30
//	name = "Alice" AND roles includes "admin"
//	status != "inactive" AND age >= 18
//	profile.avatar present
//	profile.avatar not present
//	orders[0].price > 100
//	orders[].price > 50
//	roles includes "admin"
//	roles not includes "banned"
//	name starts "Al"
//	name not starts "Al"
//	name ends "ice"
//	name not ends "ice"
//	description contains "search"
//	description not contains "search"
//	(status = "active" OR status = "pending") AND age > 18
//
// # Operators
//
//	Comparison:      =  !=  >  <  >=  <=
//	Presence:        present  not present
//	Membership:      includes  not includes
//	String pattern:  starts  not starts  ends  not ends  contains  not contains
//	Connectives:     AND  OR  (parentheses)
//
// AND and OR have no implicit precedence relative to each other. Mixing them
// at the same level without parentheses is a parse error; parentheses must be
// used to make the grouping explicit. Pure AND-only or OR-only chains do not
// require parentheses. Keywords are case-sensitive; "and", "And", "AND" are
// three distinct tokens (only "AND" is the keyword). The "not" modifier is
// lowercase and applies only to: present, includes, starts, ends, contains.
// Only AND and OR are reserved, a field with the name of any other keyword needs
// no quotes.
//
// # Validation
//
// [Parse] additionally rejects expressions that are logically self-defeating:
//
//   - Duplicate conditions: the same (path, operator, value) triple appears more
//     than once anywhere in the tree, even across separate OR branches.
//
//   - Contradictions: two conditions within the same AND scope cannot be
//     simultaneously true (e.g. x present AND x not present, age > 50 AND age < 10).
//     OR branches are evaluated independently and are never checked against each other.
//
// The full language grammar and validation rules are documented in jqf-spec.md.
package jqf

import (
	"fmt"
	"unicode/utf8"
)

// Parse parses a JQF filter expression into a [Filter], returning an error
// if it is syntactically or semantically invalid (duplicate condition,
// logical contradiction). On success the returned Filter is never nil.
func Parse(expr string) (*Filter, error) {
	tokens, err := newLexer(expr).tokenize()
	if err != nil {
		return nil, err
	}

	g, err := newParser(tokens, expr).parse()
	if err != nil {
		return nil, err
	}

	f := &Filter{
		Raw:  expr,
		Root: *g,
	}

	if err = validate(*f); err != nil {
		return nil, err
	}
	return f, nil
}

// ParsePath parses a path that names a single place in a document, such as
// orders[0].price. The syntax is that of the paths in a filter expression,
// except that a fan-out ("[]") is rejected, as it can match several places.
func ParsePath(path string) ([]PathSegment, error) {
	// the lexer reads runes, which would replace the invalid bytes of a field name
	if !utf8.ValidString(path) {
		return nil, fmt.Errorf("a path must be valid UTF-8")
	}

	tokens, err := newLexer(path).tokenize()
	if err != nil {
		return nil, err
	}

	p := newParser(tokens, path)
	for _, t := range tokens {
		if t.typ == tokenFanOut {
			return nil, p.errAt(t.pos, "a fan-out (\"[]\") is not allowed here, as the path must lead to a single place")
		}
	}

	segments, err := p.parsePath()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.typ != tokenEOF {
		return nil, p.errAt(t.pos, "the path should have ended here, but it continues with %s", describeToken(t))
	}
	return segments, nil
}
