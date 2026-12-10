// group_by=session bucketed usage_log rows on substr(session_id, 1, 12).
// The window predated #226, when short ids were stored VERBATIM and a shared
// prefix accidentally folded readable ids of one conversation family — never
// a designed feature. #226 made every client-supplied id persist as an
// "h:"+SHA-256 digest, so the same 12-char window now retains only 10 hex
// chars = 40 bits of the digest: two DISTINCT sessions whose digests share
// those 40 bits silently merged into one dashboard bucket, aggregating their
// consumption rows together (#273). The fix buckets on the FULL stored id —
// exact identity, which is what "group by session" means.
//
// This pin holds the fix with a GENUINE 40-bit SHA-256 collision pair in the
// digest form (the ticket's collision class), plus crafted legacy-form pairs
// (chat:, derived) that share the window and diverge later, plus a NULL row
// proving the '(none)' marker survives the widening. It is fail-first: on the
// pre-fix expression every crafted pair merges into ONE bucket and the pair
// assertions below fire by name.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"testing"

	"llm-relay/internal/testfixture"
)

// A real 40-bit SHA-256 prefix collision, found OFFLINE once by a bounded
// deterministic search: inputs are fmt.Sprintf("llm-relay-273-seed-%d", i)
// for ascending i from 0; each input's SHA-256 hex encoding is keyed by its
// first 10 hex chars (40 bits) and the first repeated prefix wins. Zero
// randomness, zero sleeps; hard bound 50,000,000 iterations against a
// birthday expectation of ~1.25·√(2⁴⁰) ≈ 1.31M draws. The pair surfaced at
// iteration 725,491. The test RECOMPUTES both digests from the inputs, so the
// fixture self-verifies: editing a constant fails loudly instead of quietly
// testing some other pair.
const (
	collideInputA  = "llm-relay-273-seed-611228"
	collideDigestA = "b9a299633b5e9f27e17ee482422af3b5e0b6112f2dc2153877c35bbd5b59003c"
	collideInputB  = "llm-relay-273-seed-725491"
	collideDigestB = "b9a299633b7ab20ea330b6e4a59dd0653d523da422088dffdc1c72ba73316b07"
)

// sha256Hex is the digest recipe the fixture documents, applied in-test.
func sha256Hex(in string) string {
	sum := sha256.Sum256([]byte(in))
	return hex.EncodeToString(sum[:])
}

func TestSessionBucketFullIdentity(t *testing.T) {
	// --- fixture self-check: the recorded digests ARE the SHA-256 of the
	// inputs and share exactly the 40-bit prefix the ticket names.
	dA, dB := sha256Hex(collideInputA), sha256Hex(collideInputB)
	if dA != collideDigestA || dB != collideDigestB {
		t.Fatalf("fixture drifted: recorded digests no longer match sha256 of the inputs (%s / %s)", dA, dB)
	}
	if dA[:10] != dB[:10] {
		t.Fatalf("fixture drifted: the pair no longer shares its first 10 hex chars (%s vs %s)", dA[:10], dB[:10])
	}
	if dA[10] == dB[10] {
		t.Fatalf("fixture drifted: the pair no longer diverges at hex position 10")
	}
	// The persisted forms (#226): "h:" + the 64-hex digest, 66 chars each.
	// The old window kept the first 12 chars = "h:" + 10 hex = the 40 bits;
	// the ids diverge at char 13.
	sessA, sessB := "h:"+dA, "h:"+dB
	if sessA[:12] != sessB[:12] || sessA[12] == sessB[12] {
		t.Fatalf("fixture broken: stored digest ids must share 12 chars and diverge at 13 (%q vs %q)", sessA, sessB)
	}

	// Legacy persisted forms, crafted analytically (no search needed — the
	// pre-#226 scheme stored arbitrary ids ≤128 B verbatim, and the generated
	// chat:/derived forms are fixed-shape strings the bucketing reads as
	// plain text): each pair shares the window and diverges later. The
	// chatSession shape keeps "chat:" + 7 hex under the old window; the
	// DeriveSession shape (bare 16-hex) keeps 12. derC/derD diverge at char
	// 14 so a WIDTH-13 off-by-one mutant still merges them and dies.
	const (
		chatA = "chat:deadbee100000000" // shares "chat:deadbee", diverges @13 ('1' vs 'f')
		chatB = "chat:deadbeef00000000"
		derA  = "9f8e7d6c5b4a1111" // shares "9f8e7d6c5b4a", diverges @13
		derB  = "9f8e7d6c5b4a2222"
		derC  = "7c3d2e1f0a9b8aaa" // shares "7c3d2e1f0a9b8", diverges @14
		derD  = "7c3d2e1f0a9b8bbb"
	)
	pairs := []struct{ name, a, b string }{
		{"digest form, genuine 40-bit #226 collision", sessA, sessB},
		{"chat: legacy form", chatA, chatB},
		{"derived legacy form, diverge @13", derA, derB},
		{"derived legacy form, diverge @14 (width-13 mutant bait)", derC, derD},
	}

	d := testfixture.Migrated(t, "sessionbucket273.db")
	u, err := CreateUser(d, "sb273", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateKey(d, u.ID, "sb273-key", "hash", "sk-"); err != nil {
		t.Fatal(err)
	}

	// Two rows per session id with distinct prompt counts: a bucket that
	// survived must still AGGREGATE its own rows (the fix must not split an
	// identity into per-row buckets), and a merged pair shows up as one
	// bucket with doubled counts. The NULL-session row (SessionID "" stores
	// as NULL via nullable()) pins the '(none)' marker across the widening.
	seed := func(sessionID string, prompt int64) {
		if err := InsertUsage(d, &UsageEvent{
			TS: "2026-12-10T12:00:00Z", UserID: u.ID, Endpoint: "chat",
			ClientIP: "203.0.113.9", SessionID: sessionID, ModelRequ: "sb273-model",
			Prompt: prompt, Completion: 5, CostTotal: 7, Status: 200, LatencyMS: 100,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range pairs {
		seed(p.a, 10)
		seed(p.a, 32)
		seed(p.b, 10)
		seed(p.b, 32)
	}
	seed("", 7)

	_, groups, truncated, err := SummarizeUsage(context.Background(), d,
		&UsageFilter{AllUsers: true}, "session")
	if err != nil {
		t.Fatalf("group_by=session: %v", err)
	}
	if truncated {
		t.Errorf("group_by=session: truncated with %d rows", 4*len(pairs)*2+1)
	}

	got := map[string]UsageGroup{}
	keys := []string{}
	for _, g := range groups {
		got[g.Key] = g
		keys = append(keys, g.Key)
	}
	sort.Strings(keys)

	// THE FAIL-FIRST ASSERTION (#273): every crafted pair — two distinct
	// stored ids sharing ≥12 chars — must land in DIFFERENT buckets. Pre-fix
	// each pair collapses into the shared 12-char prefix and both full ids
	// are absent here; the error names the pair and dumps the merged keys.
	for _, p := range pairs {
		_, okA := got[p.a]
		_, okB := got[p.b]
		if !okA || !okB {
			t.Errorf("#273 %s: session ids %q and %q share their first 12 chars but did NOT land in distinct buckets "+
				"(group_by=session must bucket on the full stored id); buckets = %v", p.name, p.a, p.b, keys)
		}
	}

	// Exact bucket set and per-bucket aggregation: the 8 crafted ids each
	// carry their own 2 rows (2 requests, 42 prompt tokens), the NULL row
	// buckets under '(none)' (1 request, 7 prompt tokens).
	want := map[string]struct{ requests, prompt int64 }{}
	for _, p := range pairs {
		want[p.a] = struct{ requests, prompt int64 }{2, 42}
		want[p.b] = struct{ requests, prompt int64 }{2, 42}
	}
	want["(none)"] = struct{ requests, prompt int64 }{1, 7}
	if len(got) != len(want) {
		t.Errorf("bucket count = %d (%v), want %d", len(got), keys, len(want))
	}
	for key, w := range want {
		g, ok := got[key]
		if !ok {
			continue // already reported by the pair assertion / count
		}
		if g.Requests != w.requests || g.Prompt != w.prompt {
			t.Errorf("bucket %q: requests/prompt = %d/%d, want %d/%d", key, g.Requests, g.Prompt, w.requests, w.prompt)
		}
	}
}
