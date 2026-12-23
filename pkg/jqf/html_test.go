package jqf

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// RenderTracesHTML — basic structure

func TestRenderTracesHTMLEmptyMapProducesValidPageWithNoSections(t *testing.T) {
	t.Parallel()

	out := RenderTracesHTML(nil)
	require.Contains(t, out, "<!DOCTYPE html>")
	require.Contains(t, out, `class="doc-forest"`)
	require.NotContains(t, out, `class="doc-section"`)
}

func TestRenderTracesHTMLNilTracesIsEquivalentToEmptyMap(t *testing.T) {
	t.Parallel()

	require.Equal(t, RenderTracesHTML(nil), RenderTracesHTML(map[DocKey]Trace{}))
}

func TestRenderTracesHTMLSingleDocument(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `age > 30`, `{"age":31}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc1.json"}: trace})

	require.Contains(t, out, `class="doc-section"`)
	require.Contains(t, out, `class="doc-name">docs/doc1.json<`)
	require.Contains(t, out, `class="badge pass">PASS<`)
	require.Contains(t, out, "Filter: age &gt; 30")
}

func TestRenderTracesHTMLMultipleDocumentsAllPresent(t *testing.T) {
	t.Parallel()

	_, passTrace := mustExplain(t, `status = "active"`, `{"status":"active"}`)
	_, failTrace := mustExplain(t, `status = "active"`, `{"status":"archived"}`)

	out := RenderTracesHTML(map[DocKey]Trace{
		{Keyspace: "docs", Key: "good.json"}: passTrace,
		{Keyspace: "docs", Key: "bad.json"}:  failTrace,
	})

	require.Contains(t, out, `doc-name">docs/bad.json<`)
	require.Contains(t, out, `doc-name">docs/good.json<`)
	require.Equal(t, 3, strings.Count(out, "Filter: status = &#34;active&#34;"))
}

// RenderTracesHTML — deterministic ordering

func TestRenderTracesHTMLDocumentsSortedByName(t *testing.T) {
	t.Parallel()

	_, t1 := mustExplain(t, `age > 30`, `{"age":31}`)
	_, t2 := mustExplain(t, `age > 30`, `{"age":31}`)
	_, t3 := mustExplain(t, `age > 30`, `{"age":31}`)

	out := RenderTracesHTML(map[DocKey]Trace{
		{Keyspace: "docs", Key: "zebra.json"}: t1,
		{Keyspace: "docs", Key: "apple.json"}: t2,
		{Keyspace: "docs", Key: "mango.json"}: t3,
	})

	posApple := strings.Index(out, "doc-name\">docs/apple.json")
	posMango := strings.Index(out, "doc-name\">docs/mango.json")
	posZebra := strings.Index(out, "doc-name\">docs/zebra.json")
	require.True(t, posApple >= 0 && posMango >= 0 && posZebra >= 0, "expected all three document names present")
	require.Less(t, posApple, posMango, "expected apple.json before mango.json")
	require.Less(t, posMango, posZebra, "expected mango.json before zebra.json")
}

func TestRenderTracesHTMLDocumentsSortedByKeyspaceThenKey(t *testing.T) {
	t.Parallel()

	_, t1 := mustExplain(t, `age > 30`, `{"age":31}`)
	_, t2 := mustExplain(t, `age > 30`, `{"age":31}`)

	out := RenderTracesHTML(map[DocKey]Trace{
		{Keyspace: "zebra-batch", Key: "a.json"}: t1,
		{Keyspace: "apple-batch", Key: "z.json"}: t2,
	})

	posApple := strings.Index(out, "doc-name\">apple-batch/z.json")
	posZebra := strings.Index(out, "doc-name\">zebra-batch/a.json")
	require.True(t, posApple >= 0 && posZebra >= 0)
	require.Less(t, posApple, posZebra, "expected apple-batch (lower Keyspace) before zebra-batch even though its Key sorts later")
}

func TestRenderTracesHTMLStableAcrossCalls(t *testing.T) {
	t.Parallel()

	_, t1 := mustExplain(t, `age > 30`, `{"age":31}`)
	_, t2 := mustExplain(t, `age > 30`, `{"age":10}`)

	traces := map[DocKey]Trace{
		{Keyspace: "docs", Key: "b.json"}: t1,
		{Keyspace: "docs", Key: "a.json"}: t2,
	}
	out1 := RenderTracesHTML(traces)
	out2 := RenderTracesHTML(traces)
	require.Equal(t, out1, out2, "expected identical output across repeated calls regardless of map iteration order")
}

// RenderTracesHTML — per-document pass/fail badge correctness

func TestRenderTracesHTMLEachDocumentBadgeMatchesItsOwnResult(t *testing.T) {
	t.Parallel()

	_, passTrace := mustExplain(t, `age > 30`, `{"age":31}`)
	_, failTrace := mustExplain(t, `age > 30`, `{"age":10}`)

	out := RenderTracesHTML(map[DocKey]Trace{
		{Keyspace: "docs", Key: "pass.json"}: passTrace,
		{Keyspace: "docs", Key: "fail.json"}: failTrace,
	})

	passIdx := strings.Index(out, `doc-name">docs/pass.json`)
	failIdx := strings.Index(out, `doc-name">docs/fail.json`)
	require.True(t, passIdx >= 0 && failIdx >= 0)

	passWindow := out[passIdx : passIdx+200]
	failWindow := out[failIdx : failIdx+200]
	require.Contains(t, passWindow, `class="badge pass"`)
	require.Contains(t, failWindow, `class="badge fail"`)
}

// reasonFor / failingLeaves — the "why it passes/fails" summary

func TestRenderTracesHTMLPassingDocumentShowsPassReason(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `age > 30`, `{"age":31}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})
	require.Contains(t, out, "Passed: every condition in the filter was satisfied.")
}

func TestRenderTracesHTMLFailingDocumentNamesTheFailingCondition(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `status = "active"`, `{"status":"archived"}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})
	require.Contains(t, out, "Failed because:")
	require.Contains(t, out, `Filter: status = &#34;active&#34;`)
}

func TestRenderTracesHTMLFailingDocumentShowsTheValueThatCausedTheFailure(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `status = "active"`, `{"status":"archived"}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})

	reasonStart := strings.Index(out, `class="doc-reason"`)
	require.GreaterOrEqual(t, reasonStart, 0)
	reasonEnd := strings.Index(out[reasonStart:], "</div>") + reasonStart
	reasonLine := out[reasonStart:reasonEnd]

	require.Contains(t, reasonLine, "Filter: status = &#34;active&#34;")
	require.Contains(t, reasonLine, "Expected: = active")
	require.Contains(t, reasonLine, "Actual: archived")
}

func TestRenderTracesHTMLFailingDocumentWithMultipleFailuresListsAll(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`age >= 18 AND status = "active"`,
		`{"age":10,"status":"archived"}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})
	require.Contains(t, out, "Failed because:")
	require.Contains(t, out, `Filter: age &gt;= 18`)
	require.Contains(t, out, `Filter: status = &#34;active&#34;`)
}

func TestRenderTracesHTMLFailingDocumentDoesNotListPassingSiblingCondition(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`age >= 18 AND status = "active"`,
		`{"age":10,"status":"active"}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})

	reasonStart := strings.Index(out, `class="doc-reason"`)
	require.GreaterOrEqual(t, reasonStart, 0)
	reasonEnd := strings.Index(out[reasonStart:], "</div>") + reasonStart
	reasonLine := out[reasonStart:reasonEnd]

	require.Contains(t, reasonLine, "age")
	require.NotContains(t, reasonLine, "status")
}

func TestFailingLeavesNestedOrGroup(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`status = "active" OR status = "pending"`,
		`{"status":"deleted"}`)
	leaves := failingLeaves(trace)
	require.Len(t, leaves, 2)
	require.Contains(t, leaves[0], "active")
	require.Contains(t, leaves[1], "pending")
}

func TestFailingLeavesIncludesExpectedActualValues(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `status = "active"`, `{"status":"archived"}`)
	leaves := failingLeaves(trace)
	require.Len(t, leaves, 1)
	require.Contains(t, leaves[0], `Filter: status = "active"`)
	require.Contains(t, leaves[0], "Expected: = active")
	require.Contains(t, leaves[0], "Actual: archived")
}

func TestFailingLeavesWithoutExpectedActualFallsBackToLabel(t *testing.T) {
	t.Parallel()

	// A failed negated fan-out condition records no Expected/Actual (see
	// TestTraceFanOutNegatedFailureHasNoMisleadingSingleActual in
	// explain_test.go), so the description is just the label.
	_, trace := mustExplain(t, `orders[].tags not includes "sale"`,
		`{"orders":[{"tags":["new"]},{"tags":["sale"]}]}`)
	leaves := failingLeaves(trace)
	require.Len(t, leaves, 1)
	require.Equal(t, `Filter: orders[].tags not includes "sale"`, leaves[0])
}

func TestFailingLeavesOrGroupWithOnePassingBranchReturnsNoFailures(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`status = "active" OR status = "pending"`,
		`{"status":"pending"}`)
	require.True(t, trace.Pass)
	require.Equal(t, "Passed: every condition in the filter was satisfied.", reasonFor(trace))
}

func TestFailingLeavesSkipsIntermediateGroupLabels(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t,
		`(status = "active" OR status = "pending") AND age > 18`,
		`{"status":"deleted","age":5}`)
	leaves := failingLeaves(trace)
	for _, l := range leaves {
		require.NotEqual(t, "AND", l)
		require.NotEqual(t, "OR", l)
		require.True(t, strings.HasPrefix(l, "Filter: "), "expected a leaf condition description, got %q", l)
	}
	require.Len(t, leaves, 3)
}

// HTML escaping of document names

func TestRenderTracesHTMLEscapesDocumentName(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `age > 30`, `{"age":31}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: `<script>evil</script>.json`}: trace})
	require.NotContains(t, out, "<script>evil</script>.json")
	require.Contains(t, out, "&lt;script&gt;evil&lt;/script&gt;.json")
}

func TestReasonForFailedTraceWithoutFailingLeaf(t *testing.T) {
	t.Parallel()

	require.Equal(t,
		"Failed: the filter did not match, but no specific failing condition was recorded.",
		reasonFor(Trace{Label: "AND", Pass: false, Children: []Trace{{Label: "Filter: a = 1", Pass: true}}}))
}

// ANSI sequences inside the document's own value are data, not diff highlighting
func TestRenderTracesHTMLDocumentValueCannotInjectDiffMarkup(t *testing.T) {
	t.Parallel()

	_, trace := mustExplain(t, `status = "active"`, `{"status":"\u001b[32marchived\u001b[0m"}`)
	out := RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})
	require.NotContains(t, out, `<span class="diff-green">`, "document value rendered as diff markup")

	_, trace = mustExplain(t, `status = "active"`, `{"status":"\u0000R\u0000archived"}`)
	out = RenderTracesHTML(map[DocKey]Trace{{Keyspace: "docs", Key: "doc.json"}: trace})
	require.NotContains(t, out, `<span class="diff-red">`, "document value rendered as diff markup")
}
