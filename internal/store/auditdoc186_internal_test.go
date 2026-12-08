// The audit trail's "never pruned" wording is a DECISION, not an observation
// (#186). A performance audit read `audit_log`'s unbounded growth as an
// oversight and filed it, because both this package's retention.go comment and
// docs/workflows/audit-log.md described the missing prune path as something the
// code merely happened to lack. The owner's answer: no prune will ever be added
// — the log is the tamper-evidence trail, and deleting the compliance trail to
// reclaim disk would defeat the property it exists for. A sentence no test
// reads drifts back, so the decision is pinned here: the phrases only the
// decision produces must stay, the observation-shaped wording must not, and the
// `q` filter the doc describes must still be the query in audit.go — both its
// predicate count and its leading-wildcard shape, since the shape is what makes
// the scan unindexable. The user guide's retention page is pinned too: it is
// the page an operator opens after asking "does this get pruned?", and it used
// to promise `usage_log` was the only table that grows.
// Whitespace is collapsed (flatten comes from fedspend_doc_internal_test.go,
// same package) so a rewrap cannot break the pin and a paraphrase cannot hide.
package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// auditDecisionHeading is the section of docs/workflows/audit-log.md that holds
// the #186 decision.
const auditDecisionHeading = "## Growth and query cost"

// readAuditLogDoc returns docs/workflows/audit-log.md, whitespace-flattened.
func readAuditLogDoc(t *testing.T) string {
	t.Helper()
	return flatten(readAuditLogDocRaw(t))
}

// readAuditLogDocRaw returns the same file unflattened, for slicing headings.
func readAuditLogDocRaw(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "workflows", "audit-log.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// auditDecisionSection returns the flattened decision section — from its
// heading to the next "## " heading (or EOF). The forbidden-phrase scan is
// scoped to it on purpose: what is banned is the debt framing of THIS decision,
// not the words themselves. Elsewhere in the page an honest sentence such as
// "an operator may worry the trail grows unbounded — it does not" is worth
// allowing, and a whole-file ban would delete it for no reason.
func auditDecisionSection(t *testing.T) string {
	t.Helper()
	raw := readAuditLogDocRaw(t)
	i := strings.Index(raw, auditDecisionHeading)
	if i < 0 {
		t.Fatalf("docs/workflows/audit-log.md has no %q section — the no-prune "+
			"decision recorded in #186 has no home any more", auditDecisionHeading)
	}
	rest := raw[i+len(auditDecisionHeading):]
	if j := strings.Index(rest, "\n## "); j >= 0 {
		rest = rest[:j]
	}
	return flatten(rest)
}

// TestAuditLogDocRecordsTheNoPruneDecision pins the decision where the next
// performance audit will land. The wanted phrases are the ones only the
// decision produces; the forbidden ones are the shapes an editor reverts to
// when the table starts looking like debt again.
func TestAuditLogDocRecordsTheNoPruneDecision(t *testing.T) {
	doc := readAuditLogDoc(t)

	for _, want := range []string{
		// The growth is the decision, stated as a decision.
		"**`audit_log` grows without bound, and that is the decision, not an oversight.**",
		// Why: tamper-evidence, and what that rules out at every layer.
		"The trail exists to be tamper-evidence",
		"no update path, no delete path and no retention knob at any layer",
		"**No prune will be added**",
		// The search cost, accepted rather than overlooked. The leading-wildcard
		// clause is the reason no index applies, so it is pinned next to the
		// conclusion it justifies (see TestAuditLogDocQueryShapeMatchesCode).
		"The `q` search is a **bounded admin-page scan, by design**",
		"the cost is accepted, not overlooked",
		"a leading wildcard cannot narrow a B-tree seek",
		"none of them uses an index",
		// What actually bounds it (all three verified against the code).
		"**one admin-only reader**",
		"**paged**",
		"**the `COUNT(*)` that sizes every page is memoized**",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/workflows/audit-log.md lost %q — the no-prune decision "+
				"internal/store/retention.go and store/audit.go implement (#186)", want)
		}
	}

	// The reverted framing: the table as unbounded-growth debt, or a prune on
	// the roadmap. Matched case-insensitively so rewording has to change the
	// meaning, not the casing, and scoped to the decision section so honest
	// prose elsewhere on the page stays writable.
	lower := strings.ToLower(auditDecisionSection(t))
	for _, bad := range []string{
		"needs pruning",
		"should be pruned",
		"must be pruned",
		"add a prune",
		"prune path is planned",
		"no prune path anywhere",
		"grows unbounded",
	} {
		if strings.Contains(lower, bad) {
			t.Errorf("docs/workflows/audit-log.md's decision section says %q again: `audit_log` "+
				"is append-only BY DESIGN (tamper-evidence) — no prune will be added (#186)", bad)
		}
	}
}

// TestRetentionUserGuideDoesNotClaimOneUnboundedTable pins the retired claim
// where a non-developer reads it. The user guide's retention page opened with
// "`usage_log` is the only table that grows without bound", which is the exact
// sentence #186 exists to retire: an operator or auditor asking "does the audit
// trail get pruned?" lands here first, and the page did not mention audit_log at
// all. It must now name the sibling table and point at the decision.
func TestRetentionUserGuideDoesNotClaimOneUnboundedTable(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "userguide", "retention.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := flatten(string(b))

	for _, want := range []string{
		"`audit_log` is append-only by design",
		"../workflows/audit-log.md",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/userguide/retention.md lost %q — it must say retention bounds "+
				"`usage_log` alone and link the audit-log decision (#186)", want)
		}
	}

	// The retired claim, in the shapes it has actually been written in. The ban
	// is on the exclusivity ("only"), not on the words "grows" or "pruned": this
	// page is free to say audit_log grows forever and is not pruned, because
	// both are true.
	lower := strings.ToLower(doc)
	for _, bad := range []string{
		"only table that grows",
		"only table grows",
		"only unbounded table",
		"the only unbounded",
		"only table that ever grows",
		"usage_log is the only table that grows",
	} {
		if strings.Contains(lower, bad) {
			t.Errorf("docs/userguide/retention.md says %q again: retention bounds `usage_log` "+
				"alone, `audit_log` is append-only by design (#186)", bad)
		}
	}
}

// TestRetentionCommentStatesTheByDesignReason pins the sibling half of #186:
// retention.go must say the missing prune path is deliberate, not just absent.
// The old wording ("no prune path anywhere") read as a known gap, which is what
// the audit ticket quoted back.
func TestRetentionCommentStatesTheByDesignReason(t *testing.T) {
	src, err := os.ReadFile("retention.go")
	if err != nil {
		t.Fatal(err)
	}
	// The // markers are stripped before flattening so a pin can straddle a
	// comment line break: a rewrap must not break the pin, only a rewording.
	comment := flatten(strings.ReplaceAll(string(src), "//", " "))

	for _, want := range []string{
		"Deliberate unbounded sibling",
		"no prune path BY DESIGN",
		"the log is the tamper-evidence trail",
		"bounds usage_log alone",
	} {
		if !strings.Contains(comment, want) {
			t.Errorf("retention.go lost %q — audit_log's missing prune path is a decision, "+
				"not a gap; docs/workflows/audit-log.md says the same (#186)", want)
		}
	}

	for _, bad := range []string{"Known unbounded sibling", "no prune path anywhere"} {
		if strings.Contains(comment, bad) {
			t.Errorf("retention.go says %q again: that is the observation-shaped wording #186 "+
				"replaced — state that the absence is BY DESIGN", bad)
		}
	}
}

// TestAuditLogDocQueryShapeMatchesCode keeps the doc's factual claims honest.
// It tells a performance reader exactly how many leading-wildcard predicates the
// `q` filter builds and why none of them can use an index, so both halves are
// derived from audit.go rather than restated: the count (widening the filter to
// a fifth column fails here), and the shape (the leading `%` is what makes a
// B-tree seek impossible, so turning `q` into a prefix search — the obvious
// "make it index-servable" perf pass — fails here too instead of leaving the doc
// teaching SCAN audit_log for a query that now seeks an index).
func TestAuditLogDocQueryShapeMatchesCode(t *testing.T) {
	src, err := os.ReadFile("audit.go")
	if err != nil {
		t.Fatal(err)
	}
	code := string(src)

	start := strings.Index(code, `if f.Q != "" {`)
	if start < 0 {
		t.Fatal(`audit.go no longer has the ` + `if f.Q != "" {` + ` branch the doc describes`)
	}
	body := code[start:]
	if end := strings.Index(body, "\n\t}"); end >= 0 {
		body = body[:end]
	}
	got := strings.Count(body, "LIKE ?")
	if got == 0 {
		t.Fatal("audit.go's q filter builds no `LIKE ?` predicates — the doc's scan claim is stale")
	}

	// Shape: every bound value must be built as "%" + escaped q + "%". A
	// leading wildcard is the whole reason the plan is SCAN audit_log, so a
	// pattern that drops it makes the doc's central claim false even while the
	// predicate count is unchanged.
	const shape = `"%" + likeEscaper(f.Q) + "%"`
	if !strings.Contains(body, shape) {
		t.Errorf("audit.go's q filter no longer builds its pattern as %s — the doc's claim that "+
			"a leading wildcard cannot narrow a B-tree seek, so none of them uses an index, "+
			"depends on that leading %%: update the doc in the same commit (#186)", shape)
	}

	word := map[int]string{1: "one", 2: "two", 3: "three", 4: "four", 5: "five",
		6: "six", 7: "seven", 8: "eight", 9: "nine", 10: "ten"}
	name, ok := word[got]
	if !ok {
		t.Fatalf("q filter builds %d LIKE predicates; extend this test's number words", got)
	}

	doc := readAuditLogDoc(t)
	want := "It is " + name + " `LIKE '%…%'` predicates"
	if !strings.Contains(doc, want) {
		t.Errorf("docs/workflows/audit-log.md says the q filter is %q, but audit.go builds %d "+
			"LIKE predicates — update the doc in the same commit (#186)", want, got)
	}
}
