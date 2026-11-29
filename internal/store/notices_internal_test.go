// CreateNotice's cap rule pins ONE clock sample per transaction (attack
// scan on #51): the COUNT, the retire SELECT and the inserted created_at
// must agree, or a set that all shares one expires_at can slip between two
// second-granular samples and the create dies on a bare sql.ErrNoRows
// instead of retiring — breaking the documented "the create always
// succeeds" contract. Internal test: it steps the package clock.
package store

import (
	"fmt"
	"testing"

	"llm-relay/internal/db"
)

func TestCreateNoticeSingleClockSample(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/clock.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Fill the cap with ten active local notices that ALL share one
	// expires_at — the exact shape a batch create produces.
	const expiry = "2026-01-01T00:00:30Z"
	for i := 0; i < NoticeCap; i++ {
		if _, _, err := CreateNotice(d, fmt.Sprintf("n%02d", i), "b", NoticeInfo, expiry); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}

	// A clock that walks forward between calls: the FIRST sample still sees
	// all ten active; any later sample is past the shared expiry. A create
	// that re-samples mid-tx counts ten active, then finds no retire
	// candidate and fails; a single-sample create retires cleanly.
	const first, later = "2026-01-01T00:00:29Z", "2026-01-01T00:00:31Z"
	calls := 0
	old := now
	defer func() { now = old }()
	now = func() string {
		if calls == 0 {
			calls++
			return first
		}
		return later
	}

	created, retired, err := CreateNotice(d, "the eleventh", "b", NoticeInfo, "")
	if err != nil {
		t.Fatalf("create at the cap with a clock that ticks mid-tx: %v", err)
	}
	if retired == nil {
		t.Fatal("cap reached but nothing retired")
	}
	if created.CreatedAt != first {
		t.Fatalf("insert stamped with a second sample: %q, want %q", created.CreatedAt, first)
	}
	if calls != 1 {
		t.Fatalf("CreateNotice sampled the clock %d times, want exactly 1 per tx", calls)
	}
}
