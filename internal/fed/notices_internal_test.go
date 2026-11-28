// normalizeHubNotice unit pins (ticket #51): the spoke-side defense against
// hub-supplied notice text — enum fallback, rune truncation, timestamp
// canonicalization and the drop rule for an untrustworthy expires_at.
package fed

import (
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestNormalizeHubNotice(t *testing.T) {
	// Severity fallback + pass-through of the good parts.
	it, ok := normalizeHubNotice(Notice{ID: 1, Title: "T", Body: "B",
		Severity: "apocalyptic", CreatedAt: "2026-01-01T00:00:00Z"})
	if !ok || it.Severity != store.NoticeInfo || it.Title != "T" || it.Body != "B" {
		t.Fatalf("bad severity not normalized: %+v ok=%v", it, ok)
	}

	// Oversized text is rune-truncated to the local bounds (a hostile hub
	// must not grow the cache past what a local admin could even store).
	longTitle := strings.Repeat("ä", store.NoticeTitleMaxRunes+50)
	longBody := strings.Repeat("ö", store.NoticeBodyMaxRunes+50)
	it, ok = normalizeHubNotice(Notice{ID: 2, Title: longTitle, Body: longBody,
		Severity: "warn", CreatedAt: "2026-01-01T00:00:00Z"})
	if !ok {
		t.Fatal("truncation case dropped the entry")
	}
	if len([]rune(it.Title)) != store.NoticeTitleMaxRunes || len([]rune(it.Body)) != store.NoticeBodyMaxRunes {
		t.Fatalf("not truncated: title=%d body=%d", len([]rune(it.Title)), len([]rune(it.Body)))
	}

	// Non-UTC offsets canonicalize to UTC RFC3339 (the store's string
	// compare needs the canonical shape).
	it, ok = normalizeHubNotice(Notice{ID: 3, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T05:00:00+02:00", ExpiresAt: "2026-06-01T00:00:00+02:00"})
	if !ok || it.CreatedAt != "2026-01-01T03:00:00Z" || it.ExpiresAt != "2026-05-31T22:00:00Z" {
		t.Fatalf("offsets not canonicalized: %+v", it)
	}

	// Unreadable created_at degrades to now (content survives); an
	// unreadable expires_at drops the entry (its lifetime claim is a lie).
	it, ok = normalizeHubNotice(Notice{ID: 4, Title: "t", Severity: "info", CreatedAt: "yesterday"})
	if !ok {
		t.Fatal("created_at fallback dropped the entry")
	}
	if _, err := time.Parse(time.RFC3339, it.CreatedAt); err != nil {
		t.Fatalf("created_at not canonical: %q", it.CreatedAt)
	}
	if _, ok := normalizeHubNotice(Notice{ID: 5, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "never"}); ok {
		t.Fatal("unparseable expires_at must drop the entry")
	}
	// Non-positive ids drop too: hub:<conn>:0 is a dismissal-key collision
	// (every zero-id entry shares it) and the 0028 CHECK rejects the row.
	if _, ok := normalizeHubNotice(Notice{ID: 0, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z"}); ok {
		t.Fatal("id=0 must drop the entry")
	}
	if _, ok := normalizeHubNotice(Notice{ID: -3, Title: "t", Severity: "info",
		CreatedAt: "2026-01-01T00:00:00Z"}); ok {
		t.Fatal("negative id must drop the entry")
	}
}
