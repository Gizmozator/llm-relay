// The #169 paragraph used to enumerate the ledger passes (2/3/4), `FedConsumedSlice`,
// `FedPeerRedCheck`, the OWN/Local display columns, `groupDims["model"]` and
// `busyBuckets` as ONE set that "all resolve the model through" an INNER join onto
// `models`/`backends`. That stopped being true in steps (#173 moved ledger passes 2/3
// onto LEFT joins plus the write-time stamp, #175 did the same for the hub's OWN
// column) and the sentence never followed, so the paragraph contradicted the
// display-column bullet two lines below it — and the reconciliation-identity
// discussion underneath reads one way or the other depending on which is true.
//
// #176 splits the enumeration into the families the SQL actually has. A prose fix
// drifts back the moment someone tidies the paragraph, so the split is pinned twice:
// the paragraph must keep naming the families and keep each read in its family, and
// the reads it names must still be the join form the paragraph says they are. A
// re-merge fails the first test; moving a read between families without telling the
// doc fails the second.
//
// Every assertion is bounded to the clause it is about, and that is not tidiness. An
// unbounded slice fails on both directions at once: the "Neither family" clause used
// to run to the end of the paragraph, so the two names repeated in the next sentence
// satisfied it however badly that clause was rewritten — the paraphrase-the-name-hides
// failure this header exists to prevent. And the retired-sentence ban used to scan the
// whole file, so it fired on the one true sentence about the pre-#173 state that the
// #173 paragraph is the natural place to write. A pin that misdiagnoses is a pin
// someone deletes rather than obeys.
//
// Whitespace is flattened (flatten comes from fedspend_doc_internal_test.go, same
// package) so a rewrap cannot break the pin and a paraphrase cannot hide.
package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// identityParaHeading is the paragraph of docs/workflows/fairness.md that holds the
// #169 enumeration.
const identityParaHeading = "**Model identity re-attribution (#169).**"

// leftoverBulletHeading starts the reconciliation-identity bullet that holds leftover
// (2) — the sentence #176 also had to un-merge.
const leftoverBulletHeading = "- **Four legitimate leftovers, not one.**"

// neitherFamilyClauseEnd is the first words of the sentence AFTER the "Neither family"
// clause. Without it the clause slice runs to the end of the paragraph, and the Q3
// sentence two sentences later names groupDims["model"] and busyBuckets again — so
// two of the three names this clause is checked for would be satisfied by whatever
// followed it, and the clause itself could say anything.
const neitherFamilyClauseEnd = "`COALESCE` falls back"

// The two join shapes the paragraph's families are named after. innerModelsJoin is a
// raw substring of leftModelsJoin, so a slice is INNER only when it has the first and
// lacks the second. The backends pair is the same shape one table over.
const (
	innerModelsJoin   = "JOIN models m ON m.id = COALESCE(mi.model_id, u.model_id)"
	leftModelsJoin    = "LEFT " + innerModelsJoin
	innerBackendsJoin = "JOIN backends b ON b.id = m.backend_id"
	leftBackendsJoin  = "LEFT " + innerBackendsJoin
)

// stampOwnerExpr is the #173 owner precedence the stamp-aware family is named after.
const stampOwnerExpr = "COALESCE(b.owner_user_id, u.served_owner_user_id)"

// The three family markers the paragraph must keep, in document order.
const (
	stampFamilyMarker   = "**Stamp-aware**"
	liveFamilyMarker    = "**Live-join-only**"
	neitherFamilyMarker = "**Neither family**"
)

// readFairnessDocRaw returns docs/workflows/fairness.md as stored.
func readFairnessDocRaw(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "workflows", "fairness.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// slicePara returns the paragraph starting at start (to the next blank line),
// flattened. It fails when the marker is gone: a renamed heading is the doc dropping
// the decision, not the test being over-strict.
func slicePara(t *testing.T, src, start, what string) string {
	t.Helper()
	i := strings.Index(src, start)
	if i < 0 {
		t.Fatalf("docs/workflows/fairness.md has no %s (%q) — the split #176 recorded "+
			"has no home any more", what, start)
	}
	rest := src[i:]
	if j := strings.Index(rest, "\n\n"); j >= 0 {
		rest = rest[:j]
	}
	return flatten(rest)
}

// sliceMarker returns the text from marker up to the next of the following markers
// (or the end of the paragraph), flattened — one family's own claim.
func sliceMarker(t *testing.T, para, marker string, until []string) string {
	t.Helper()
	i := strings.Index(para, marker)
	if i < 0 {
		t.Fatalf("the #169 paragraph lost the %s family label — the enumeration was "+
			"re-merged into one undivided set (#176)", marker)
	}
	rest := para[i+len(marker):]
	end := len(rest)
	for _, u := range until {
		if j := strings.Index(rest, u); j >= 0 && j < end {
			end = j
		}
	}
	return rest[:end]
}

// TestFairnessDocSplitsIdentityReadsByJoinForm pins the shape of the fix: the
// paragraph names the families, and each read sits in the family its SQL is in.
func TestFairnessDocSplitsIdentityReadsByJoinForm(t *testing.T) {
	raw := readFairnessDocRaw(t)
	para := slicePara(t, raw, identityParaHeading, "the #169 re-attribution paragraph")

	// The merged enumeration, in the shapes it was actually written in. Matched on a
	// lowercased copy so rewording has to change the meaning, not the casing. The
	// tell is one list followed by ONE backticked join form built with " + " — the
	// split version names the identity lookup and then says what differs.
	lower := strings.ToLower(para)
	for _, bad := range []string{
		"u.model_uid` + `join models",
		"all resolve the model through `left join",
	} {
		if strings.Contains(lower, bad) {
			t.Errorf("the #169 paragraph merges the identity reads into one INNER-joining "+
				"set again (%q) — passes 2/3 and the hub's Own are stamp-aware since #173/#175; "+
				"only pass 4, FedConsumedSlice, Local and the spoke's Own are live-join-only (#176)", bad)
		}
	}

	// The retired leftover-(2) sentence, banned INSIDE the bullet it was written in.
	// Not file-wide: the #173 paragraph is the one place a sentence about the
	// pre-#173 state is TRUE ("before #173 a hard-deleted row was invisible to every
	// join-based ledger pass, which is what made it a defect"), and a ban that fires
	// there reports a re-merge that did not happen.
	leftovers := slicePara(t, raw, leftoverBulletHeading, "the reconciliation leftover bullet")
	for _, bad := range []string{"invisible to every join-based ledger pass"} {
		if strings.Contains(strings.ToLower(leftovers), bad) {
			t.Errorf("leftover (2) says %q again: it must name the live-join-only reads, "+
				"because a stamped row is visible to pass 3 and the hub's Own (#176)", bad)
		}
	}

	stamp := sliceMarker(t, para, stampFamilyMarker, []string{liveFamilyMarker, neitherFamilyMarker})
	live := sliceMarker(t, para, liveFamilyMarker, []string{neitherFamilyMarker})
	neither := sliceMarker(t, para, neitherFamilyMarker, []string{neitherFamilyClauseEnd})

	// Stamp-aware: LEFT joins + the #173 stamp. Naming a live-join-only read here
	// would put it in both families, which is the contradiction #176 removed.
	for _, want := range []string{"LEFT joins", "u.served_owner_user_id", "passes 2 and 3", "hub's **Own**"} {
		if !strings.Contains(stamp, want) {
			t.Errorf("the #169 paragraph's stamp-aware family lost %q — it is the family of "+
				"reads that survive a deleted models row through the stamp (#176)", want)
		}
	}
	for _, bad := range []string{"FedConsumedSlice", "pass 4", "**Local**"} {
		if strings.Contains(stamp, bad) {
			t.Errorf("the #169 paragraph puts %s in the stamp-aware family: that read INNER-joins "+
				"models/backends and drops a row whose model row died (#176)", bad)
		}
	}

	// Live-join-only: INNER onto models/backends, so an unresolvable row is dropped.
	for _, want := range []string{"INNER", "pass 4", "`FedConsumedSlice`", "**Local**", "**spoke**'s Own"} {
		if !strings.Contains(live, want) {
			t.Errorf("the #169 paragraph's live-join-only family lost %q — those are the reads "+
				"that drop a row whose model row died and whose identity did not re-link (#176)", want)
		}
	}
	if strings.Contains(live, "hub's **Own**") {
		t.Error("the #169 paragraph puts the hub's Own back in the live-join-only family: #175 " +
			"moved it to the stamp-aware side (LEFT joins + COALESCE with the stamp)")
	}

	// Neither family: LEFT-joins that never drop a row, so the split does not apply.
	// Bounded by neitherFamilyClauseEnd — see the comment there for what the bound
	// was bought with.
	for _, want := range []string{`groupDims["model"]`, "busyBuckets", "FedPeerRedCheck"} {
		if !strings.Contains(neither, want) {
			t.Errorf("the #169 paragraph lost %q from the reads that never drop a row — they "+
				"LEFT-join models and lose only the label (#176)", want)
		}
	}
}

// TestFairnessDocIdentityFamiliesMatchTheSQL keeps the paragraph honest about the
// code: every read it puts in a family must still join that way. A read moved to the
// other side (the hub's OWN back to INNER, or Local converted to the stamp) fails
// here with the doc untouched, which is the direction a doc-only pin cannot see.
func TestFairnessDocIdentityFamiliesMatchTheSQL(t *testing.T) {
	own := readStoreGo(t, "fedown.go")
	serverOwned := readStoreGo(t, "fedserverowned.go")
	stats := readStoreGo(t, "fedstats.go")
	usage := readStoreGo(t, "usage.go")
	peer := readStoreGo(t, "peering.go")

	// The OWN column is split by role, so the two branches are checked apart.
	hubBranch := sliceGo(t, own, "if selfUseOnly {", "} else {", "fedown.go's hub branch")
	spokeBranch := sliceGo(t, own, "} else {", "\n\t}\n\tif userID != 0 {", "fedown.go's spoke branch")
	for _, want := range []string{leftModelsJoin, leftBackendsJoin, stampOwnerExpr} {
		if !strings.Contains(hubBranch, want) {
			t.Errorf("fedown.go's hub branch no longer reads %s — the hub's OWN is the "+
				"stamp-aware family since #175; the #169 paragraph says so", want)
		}
	}
	if !strings.Contains(spokeBranch, innerModelsJoin) || strings.Contains(spokeBranch, leftModelsJoin) {
		t.Error("fedown.go's spoke branch is no longer an INNER join onto models — the spoke's " +
			"OWN is live-join-only for #136's reason (an unprovable row is not claimed), and the " +
			"#169 paragraph says so (#176)")
	}

	// The Local column: both roles, one query, INNER on purpose.
	if !strings.Contains(serverOwned, innerModelsJoin) || strings.Contains(serverOwned, leftModelsJoin) {
		t.Error("fedserverowned.go no longer INNER-joins models — the Local column is in the " +
			"live-join-only family (no stamp exists for server-owned capacity), and the #169 " +
			"paragraph says so (#176)")
	}
	// Why the INNER side is checked on `models` only, and not on `backends`:
	// flipping fedserverowned.go's `JOIN backends` to a LEFT JOIN changes nothing,
	// so no test — this one or a behavioral one — can or should catch it. Every
	// live-join-only read also filters on a `b` column (here serverOwnedWhereB,
	// `b.base_url LIKE 'hub://%'`), and a LEFT-join miss makes that predicate NULL,
	// which a WHERE reads as false: the row is dropped either way. The same holds
	// for pass 4's `b.base_url` and the spoke OWN's synthetic exclusion. The LEFT
	// half IS pinned, because there the missing `b` is exactly what lets the stamp
	// speak. Recorded so nobody "fixes" the INNER side into a false sense of cover.
	//
	// The stamp half of "stamp-aware" is not in the query text either: both passes
	// read the owner through the servedOwnerU const, so the pin checks the const and
	// checks that each query still reaches through it. Rewriting the const to a bare
	// b.owner_user_id leaves both queries byte-identical while making them stop being
	// stamp-aware, which is the mutation the paragraph's family name would hide.
	ownerConst := sliceGo(t, stats, "const servedOwnerU = ", "\n", "fedstats.go's servedOwnerU")
	if !strings.Contains(ownerConst, stampOwnerExpr) {
		t.Errorf("fedstats.go's servedOwnerU is no longer %s — passes 2 and 3 are the "+
			"stamp-aware family in the #169 paragraph because they read the owner through "+
			"it (#176)", stampOwnerExpr)
	}

	// Ledger passes 2 and 3 are stamp-aware; pass 4 and FedConsumedSlice are not.
	for _, m := range []struct {
		start      string
		want       string // the models join the family says
		backends   string // the backends join the same family says
		stampAware bool   // the owner must still be read through servedOwnerU
	}{
		{"own, err := db.QueryContext(", leftModelsJoin, leftBackendsJoin, true},
		{"loc, err := db.QueryContext(", leftModelsJoin, leftBackendsJoin, true},
		{"fcn, err := db.QueryContext(", innerModelsJoin, innerBackendsJoin, false},
	} {
		body := sliceGo(t, stats, m.start, "GROUP BY", "the fedstats.go query at "+m.start)
		if !strings.Contains(body, m.want) {
			t.Errorf("the fedstats.go query at %q no longer has %s — the #169 paragraph's "+
				"family split names it (#176)", m.start, m.want)
		}
		if !strings.Contains(body, m.backends) {
			t.Errorf("the fedstats.go query at %q no longer has %s — the #169 paragraph's "+
				"family split is stated over models AND backends (#176)", m.start, m.backends)
		}
		if m.want == innerModelsJoin && strings.Contains(body, leftModelsJoin) {
			t.Errorf("the fedstats.go query at %q became a LEFT join — the #169 paragraph "+
				"lists it as live-join-only (#176)", m.start)
		}
		if m.stampAware && !strings.Contains(body, "servedOwnerU") {
			t.Errorf("the fedstats.go query at %q no longer reads the owner through "+
				"servedOwnerU — dropping the const for a raw join column makes it stop "+
				"being stamp-aware while the #169 paragraph says it is (#176)", m.start)
		}
	}
	consumed := sliceGo(t, stats, "func FedConsumedSlice(", "GROUP BY", "FedConsumedSlice")
	if !strings.Contains(consumed, innerModelsJoin) || strings.Contains(consumed, "u.served_owner_user_id") {
		t.Error("FedConsumedSlice no longer resolves through the live join alone — the #169 " +
			"paragraph and #173's display-column bullet both list it as live-join-only (#176)")
	}

	// groupDims["model"] and busyBuckets share joinModels, and it has always been a
	// LEFT join: an unresolvable row still buckets, so neither read is in either family.
	if !strings.Contains(usage, leftModelsJoin) {
		t.Error("usage.go's joinModels is no longer a LEFT join onto models — the doc says an " +
			"unresolvable row still buckets under the raw requested name or '(unknown)' (#176)")
	}

	// FedPeerRedCheck is the third family's odd leg, and the paragraph describes it
	// per leg, so the pin is per leg too:
	//
	//   - the consumed fold is `FROM usage_log` with no joins at all, which is why
	//     the paragraph no longer claims this read resolves through the identity
	//     table the way the others do;
	//   - the served fold still resolves the model through model_identity.
	//
	// What is deliberately NOT pinned is the served fold's join form. #196
	// rewrote it from three LEFT joins into a UNION ALL of two arms whose model
	// test is set membership rather than a join, and the outcome the paragraph
	// describes — a dead row survives only on the fed_link_id arm — holds in both
	// shapes. Pinning "LEFT JOIN models" here would fail a change that keeps the
	// documented behaviour, which is the opposite of what a shape pin is for.
	//
	// #196 also moved the fold out of FedPeerRedCheck into its own builder, so the
	// slice below starts at that builder rather than at the call site: the pin
	// follows the SQL, not the function that happens to hold it.
	redConsumed := sliceGo(t, peer, "SELECT `+fedCountAggs+` FROM usage_log\n\t\tWHERE fed_direction='consumed'",
		").Scan(", "FedPeerRedCheck's consumed fold")
	if !strings.Contains(redConsumed, "fed_link_id=?") {
		t.Fatal("the FedPeerRedCheck consumed-fold slice is not the query this pin thinks " +
			"it is — the marker moved, so the no-join check below would be vacuous (#176)")
	}
	if strings.Contains(redConsumed, "JOIN") {
		t.Error("FedPeerRedCheck's consumed fold gained a join — the #169 paragraph says it " +
			"joins nothing and so cannot drop a row for a dead model row (#176)")
	}
	redServed := sliceGo(t, peer, "func fedPeerServedFold(", "\n}\n",
		"FedPeerRedCheck's served fold")
	if !strings.Contains(redServed, "model_identity") {
		t.Error("FedPeerRedCheck's served fold no longer resolves the model through " +
			"model_identity — the #169 paragraph's third-family sentence is written around " +
			"that lookup (#176)")
	}
}

// readStoreGo reads one file of this package.
func readStoreGo(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sliceGo returns src from start up to the next end marker, so a pin can name one
// branch or one query instead of a whole file. Whole-line `//` comments are dropped
// from the result (stripGoLineComments, the same rule goFuncBody applies) so prose
// can neither satisfy a shape pin nor trip one: a comment that quotes the LEFT-join
// form used to keep a flipped join passing, and a comment that says "a LEFT JOIN here
// would reopen #136" used to fail a read whose SQL was untouched.
func sliceGo(t *testing.T, src, start, end, what string) string {
	t.Helper()
	i := strings.Index(src, start)
	if i < 0 {
		t.Fatalf("%s is gone — the source moved out from under this pin (#176)", what)
	}
	rest := src[i:]
	if j := strings.Index(rest, end); j > 0 {
		rest = rest[:j]
	}
	return stripGoLineComments(rest)
}
