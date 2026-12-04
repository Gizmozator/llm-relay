// Scan-3 store batch (#136), raw entry: truncation detection is keyed on a
// stable tag, so a marker reword (or a future cap bump) cannot make stored
// truncated rows read as whole.
package store_test

import (
	"bytes"
	"testing"

	"llm-relay/internal/store"
)

func TestModelRawEntryOldMarkerStillDetected(t *testing.T) {
	d := migratedDB(t)
	be, err := store.CreateBackend(d, "b", "http://b:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, be.ID, "u", "m")
	if err != nil {
		t.Fatal(err)
	}
	// A row truncated under the OLD marker wording ("its first N bytes").
	old := `{"id":"m"` + "\n…[truncated: the engine entry exceeded 8192 bytes; the stored copy is its first 8192 bytes]"
	if _, err := d.Exec(`UPDATE models SET raw_entry=? WHERE id=?`, old, m.ID); err != nil {
		t.Fatal(err)
	}
	v, err := store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Stored || !v.Truncated {
		t.Fatalf("old-marker row = %+v, want stored+truncated (detection must read the stable tag)", v)
	}
	// The current marker round-trips too.
	stored, trunc := store.BoundRawEntry(bytes.Repeat([]byte("x"), store.MaxRawEntryBytes+100))
	if !trunc {
		t.Fatal("oversized entry did not truncate")
	}
	if len(stored) > store.MaxRawEntryBytes {
		t.Fatalf("stored copy is %d bytes, over the cap", len(stored))
	}
	if _, err := d.Exec(`UPDATE models SET raw_entry=? WHERE id=?`, stored, m.ID); err != nil {
		t.Fatal(err)
	}
	v, err = store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Truncated {
		t.Fatal("current-marker row must read truncated")
	}
}
