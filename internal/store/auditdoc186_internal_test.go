// The audit trail's "never pruned" wording is a DECISION, not an observation
// (#186). A performance audit read `audit_log`'s unbounded growth as an
// oversight and filed it, because both this package's retention.go comment and
// docs/workflows/audit-log.md described the missing prune path as something the
// code merely happened to lack. The owner's answer: no prune will ever be added
// — the log is the tamper-evidence trail, and deleting the compliance trail to
// reclaim disk would defeat the property it exists for. A sentence no test
// reads drifts back, so the decision is pinned here: the phrases only the
// decision produces must stay, the observation-shaped wording must not, and the
// LIKE-predicate count the doc quotes must match the query it describes.
// Whitespace is collapsed (flatten comes from fedspend_doc_internal_test.go,
// same package) so a rewrap cannot break the pin and a paraphrase cannot hide.
package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readAuditLogDoc returns docs/workflows/audit-log.md, whitespace-flattened.
func readAuditLogDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "workflows", "audit-log.md"))
	if err != nil {
		t.Fatal(err)
	}
	return flatten(string(b))
}

// TestAuditLogDocRecordsTheNoPruneDecision pins the growth decision where the
// next performance audit will land. The wanted phrases are the ones only the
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
		// The search cost, accepted rather than overlooked.
		"The `q` search is a **bounded admin-page scan, by design**",
		"the cost is accepted, not overlooked",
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
	// meaning, not the casing.
	lower := strings.ToLower(doc)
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
			t.Errorf("docs/workflows/audit-log.md says %q again: `audit_log` is append-only "+
				"BY DESIGN (tamper-evidence) — no prune will be added (#186)", bad)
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

// TestAuditLogDocPredicateCountMatchesQuery keeps the doc's factual claim honest:
// it tells a performance reader exactly how many leading-wildcard predicates the
// `q` filter builds. Counting them in audit.go rather than restating the number
// means widening the filter (a fifth column) fails here instead of leaving the
// doc teaching a plan that no longer exists.
func TestAuditLogDocPredicateCountMatchesQuery(t *testing.T) {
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
