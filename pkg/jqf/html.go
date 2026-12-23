package jqf

import (
	"fmt"
	"html"
	"sort"
	"strings"
)

// DocKey identifies one document in a [RenderTracesHTML] call. Keyspace
// groups related documents (e.g. a batch, a source file, a tenant) and Key
// identifies one document within that Keyspace; together they form a
// stable, sortable identity for the document section in the rendered page.
type DocKey struct {
	Keyspace string
	Key      string
}

// String renders the key as "Keyspace/Key" for display, e.g. "batch1/doc1.json".
func (k DocKey) String() string {
	return k.Keyspace + "/" + k.Key
}

// less reports whether k sorts before other: primarily by Keyspace, then
// by Key, giving a total order so rendering is deterministic regardless of
// map iteration order.
func (k DocKey) less(other DocKey) bool {
	if k.Keyspace != other.Keyspace {
		return k.Keyspace < other.Keyspace
	}
	return k.Key < other.Key
}

// RenderTracesHTML renders traces — one explain [Trace] per [DocKey] —
// as a single standalone HTML page: a forest of collapsible trees, one per
// document, each preceded by a one-line summary of why it passed or
// failed, followed by the full reasoning tree.
//
// Documents are rendered in sorted order (by Keyspace, then Key) for
// stable output. A nil or empty traces produces a page with no document
// sections.
func RenderTracesHTML(traces map[DocKey]Trace) string {
	keys := make([]DocKey, 0, len(traces))
	for k := range traces {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].less(keys[j]) })

	var body strings.Builder
	body.WriteString(`<div class="doc-forest">`)
	for _, k := range keys {
		writeDocumentSection(&body, k, traces[k])
	}
	body.WriteString(`</div>`)

	const htmlPageTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<title>JQF Explain Trace</title>
<style>
  :root {
    --pass: #1a7f37;
    --fail: #cf222e;
    --border: #d0d7de;
    --bg-leaf: #f6f8fa;
  }
  body {
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
    background: #ffffff;
    color: #1f2328;
    margin: 0;
    padding: 2rem;
  }
  h1 {
    font-size: 1.1rem;
    color: #57606a;
    margin: 0 0 1rem 0;
    font-weight: 600;
  }
  .trace-root {
    max-width: 900px;
  }
  .node {
    border-left: 2px solid var(--border);
    margin-left: 0.6rem;
    padding-left: 0.9rem;
  }
  .trace-root > .node {
    border-left: none;
    margin-left: 0;
    padding-left: 0;
  }
  .node-header {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    cursor: pointer;
    padding: 0.25rem 0.4rem;
    border-radius: 6px;
    user-select: none;
  }
  .node-header:hover {
    background: var(--bg-leaf);
  }
  .has-children > .node-header .toggle {
    transition: transform 0.1s ease;
  }
  .has-children.collapsed > .node-header .toggle {
    transform: rotate(-90deg);
  }
  .has-children.collapsed > .children,
  .has-children.collapsed > .props {
    display: none;
  }
  .toggle {
    color: #57606a;
    font-size: 0.8rem;
    width: 1em;
    display: inline-block;
    text-align: center;
  }
  .toggle.leaf {
    color: #8c959f;
    font-size: 0.6rem;
  }
  .label {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.9rem;
  }
  .badge {
    font-size: 0.7rem;
    font-weight: 700;
    letter-spacing: 0.03em;
    padding: 0.1rem 0.5rem;
    border-radius: 999px;
    color: #fff;
    margin-left: auto;
  }
  .badge.pass { background: var(--pass); }
  .badge.fail { background: var(--fail); }
  .props {
    list-style: none;
    margin: 0.1rem 0 0.3rem 1.6rem;
    padding: 0;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.8rem;
    color: #57606a;
  }
  .props li {
    padding: 0.1rem 0;
  }
  .diff-green {
    background: #d1f4cd;
    color: #1a7f37;
    font-weight: 700;
    border-radius: 3px;
    padding: 0 2px;
  }
  .diff-red {
    background: #ffd6d6;
    color: #cf222e;
    font-weight: 700;
    border-radius: 3px;
    padding: 0 2px;
  }
  .children {
    margin-top: 0.1rem;
  }
  .doc-forest {
    max-width: 900px;
  }
  .doc-section {
    margin-bottom: 1.75rem;
    padding-bottom: 1.25rem;
    border-bottom: 1px solid var(--border);
  }
  .doc-section:last-child {
    border-bottom: none;
  }
  .doc-header {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    margin-bottom: 0.3rem;
  }
  .doc-name {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 1rem;
    font-weight: 700;
  }
  .doc-reason {
    font-size: 0.85rem;
    color: #57606a;
    margin: 0 0 0.75rem 0;
  }
</style>
</head>
<body>
<h1>JQF Explain Trace</h1>
%s
</body>
</html>
`
	return fmt.Sprintf(htmlPageTemplate, body.String())
}

// writeDocumentSection appends one document's section — name header,
// PASS/FAIL badge, reason line, and full trace tree — to sb.
func writeDocumentSection(sb *strings.Builder, key DocKey, t Trace) {
	statusClass := "fail"
	statusText := "FAIL"
	if t.Pass {
		statusClass = "pass"
		statusText = "PASS"
	}

	sb.WriteString(`<div class="doc-section">`)
	sb.WriteString(`<div class="doc-header">`)
	sb.WriteString(`<span class="doc-name">` + html.EscapeString(key.String()) + `</span>`)
	sb.WriteString(`<span class="badge ` + statusClass + `">` + statusText + `</span>`)
	sb.WriteString(`</div>`)

	sb.WriteString(`<div class="doc-reason">` + html.EscapeString(reasonFor(t)) + `</div>`)

	sb.WriteString(`<div class="trace-root">`)
	t.writeHTML(sb)

	sb.WriteString(`</div>`)
	sb.WriteString(`</div>`)
}

// reasonFor renders a short explanation of why t's document passed or
// failed: on failure, every failing leaf condition together with the
// expected/actual value that caused it (when one was recorded); on
// success, a simple confirmation.
func reasonFor(t Trace) string {
	if t.Pass {
		return "Passed: every condition in the filter was satisfied."
	}
	failing := failingLeaves(t)
	if len(failing) == 0 {
		// Defensive: a failing trace with no failing leaf at all shouldn't
		// occur (every failing group traces back to at least one failing
		// leaf condition), but don't claim a reason we can't show.
		return "Failed: the filter did not match, but no specific failing condition was recorded."
	}
	if len(failing) == 1 {
		return "Failed because: " + failing[0]
	}
	return "Failed because: " + strings.Join(failing, "; ")
}

// failingLeaves collects a description of every failing leaf node (a node
// with no children) reachable under t, in evaluation order — a failing
// group only says "AND failed", while its failing leaf children say which
// condition caused that. Each description is the leaf's Label, plus the
// recorded Expected/Actual values when present (stripped of ANSI diff
// coloring, since this text is plain and also gets HTML-escaped by the
// caller), so the result names both which filter failed and the value
// that made it fail.
func failingLeaves(t Trace) []string {
	var out []string
	var walk func(n Trace)
	walk = func(n Trace) {
		if n.Pass {
			return
		}
		if len(n.Children) == 0 {
			out = append(out, leafFailureDescription(n))
			return
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(t)
	return out
}

// leafFailureDescription renders a failing leaf's label together with any
// Expected/Actual property lines it carries, e.g.:
//
//	Filter: status = "active" (Expected: active, Actual: archived)
//
// Leaves with no Expected/Actual recorded (e.g. failed "not includes")
// fall back to just the label.
func leafFailureDescription(n Trace) string {
	var parts []string
	for _, p := range n.Props {
		if strings.HasPrefix(p, "Expected:") || strings.HasPrefix(p, "Actual:") {
			parts = append(parts, stripANSI(p))
		}
	}
	if len(parts) == 0 {
		return n.Label
	}
	return n.Label + " (" + strings.Join(parts, ", ") + ")"
}

func (t *Trace) writeHTML(sb *strings.Builder) {
	statusClass := "fail"
	statusText := "FAIL"
	if t.Pass {
		statusClass = "pass"
		statusText = "PASS"
	}

	hasChildren := len(t.Children) > 0
	nodeClass := "node"
	if hasChildren {
		nodeClass += " has-children"
	}

	sb.WriteString(`<div class="` + nodeClass + `">`)

	sb.WriteString(`<div class="node-header" onclick="this.parentElement.classList.toggle('collapsed')">`)
	if hasChildren {
		sb.WriteString(`<span class="toggle">&#9662;</span>`)
	} else {
		sb.WriteString(`<span class="toggle leaf">&#8226;</span>`)
	}
	sb.WriteString(`<span class="label">` + html.EscapeString(t.Label) + `</span>`)
	sb.WriteString(`<span class="badge ` + statusClass + `">` + statusText + `</span>`)
	sb.WriteString(`</div>`)

	// Extra property lines (Expected:/Actual:), skipping the bare PASS/FAIL
	// line since that's already shown as the badge above.
	var extraProps []string
	for _, p := range t.Props {
		if p == "PASS" || p == "FAIL" {
			continue
		}
		extraProps = append(extraProps, p)
	}
	if len(extraProps) > 0 {
		sb.WriteString(`<ul class="props">`)
		for _, p := range extraProps {
			sb.WriteString(`<li>` + ansiToHTML(p) + `</li>`)
		}
		sb.WriteString(`</ul>`)
	}

	if hasChildren {
		sb.WriteString(`<div class="children">`)
		for _, child := range t.Children {
			child.writeHTML(sb)
		}
		sb.WriteString(`</div>`)
	}

	sb.WriteString(`</div>`)
}

// ansiToHTML escapes s for HTML and converts the ansiGreen/ansiRed/ansiReset
// sequences (used by shortenAround) into <span class="diff-green">/
// <span class="diff-red"> markup, since raw ANSI bytes render as garbage
// in a browser. Every other byte, a NUL included, is escaped as text.
func ansiToHTML(s string) string {
	var sb strings.Builder
	for len(s) > 0 {
		i := strings.IndexByte(s, '\x1b')
		if i < 0 {
			sb.WriteString(html.EscapeString(s))
			break
		}
		sb.WriteString(html.EscapeString(s[:i]))
		s = s[i:]

		switch {
		case strings.HasPrefix(s, ansiGreen):
			sb.WriteString(`<span class="diff-green">`)
			s = s[len(ansiGreen):]
		case strings.HasPrefix(s, ansiRed):
			sb.WriteString(`<span class="diff-red">`)
			s = s[len(ansiRed):]
		case strings.HasPrefix(s, ansiReset):
			sb.WriteString(`</span>`)
			s = s[len(ansiReset):]
		default:
			sb.WriteString(html.EscapeString(s[:1]))
			s = s[1:]
		}
	}
	return sb.String()
}
