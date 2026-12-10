// #255 message-hygiene cluster, C.64: abandon() reported queue SLOTS while
// every sibling loss report counts ROWS — the file's own law, stated at
// usageItem.rows: "Loss accounting counts rows, not slots, because a row is
// what the >99 % accuracy bar is about." During an incident an operator
// comparing "N events dropped" against the commit/rollback/salvage "M rows
// lost" lines cannot tell the magnitudes apart: one queued pair slot is
// TWO ledger rows. The pair arm discriminates the units (1 slot ≠ 2 rows);
// pre-fix the line reads "1 events dropped".
package usage

import (
	"log"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

// captureAbandonLog queues the items and runs ONE abandon, returning the log
// it wrote. NewRecorder(nil) is safe here: abandon never touches the DB.
func captureAbandonLog(t *testing.T, items ...*usageItem) string {
	t.Helper()
	r := NewRecorder(nil)
	for _, it := range items {
		r.events <- it
	}
	old := log.Writer()
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	r.abandon()
	return buf.String()
}

func TestAbandonCountsRowsNotSlots(t *testing.T) {
	pair := &usageItem{e: &store.UsageEvent{}, credit: &store.UsageEvent{}}
	got := captureAbandonLog(t, pair)
	if !strings.Contains(got, "2 rows dropped") {
		t.Errorf("one queued pair (2 rows) abandoned: log = %q, want the ROW count — slots under-report federation pairs (#255)", got)
	}
	if strings.Contains(got, "events dropped") {
		t.Errorf("abandon still reports slots as events (%q) — mixed units against the rows-based siblings (#255)", got)
	}
}

func TestAbandonMixedBatchSumsEveryLeg(t *testing.T) {
	items := []*usageItem{
		{e: &store.UsageEvent{}},
		{e: &store.UsageEvent{}, credit: &store.UsageEvent{}},
		{e: &store.UsageEvent{}},
	}
	got := captureAbandonLog(t, items...)
	if !strings.Contains(got, "4 rows dropped") {
		t.Errorf("plain+pair+plain abandoned: log = %q, want 4 rows (the pair's credit leg counted) (#255)", got)
	}
}

func TestAbandonEmptyQueueSaysZeroRows(t *testing.T) {
	got := captureAbandonLog(t)
	if !strings.Contains(got, "0 rows dropped") {
		t.Errorf("empty abandon: log = %q, want \"0 rows dropped\" (#255)", got)
	}
}
