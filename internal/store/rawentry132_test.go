// The stored raw /v1/models entry (#132): the bound, the marker, the
// overwrite-per-probe behaviour, and the rule that a manual PATCH never
// clears the evidence. These are the store half of "the modal shows what the
// engine actually replied" — the HTTP half is pinned in internal/api.
package store_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func newRawEntryDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/raw132.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// rawEntryModel seeds one backend + row and returns the row.
func rawEntryModel(t *testing.T, d *sql.DB, name string) *store.Model {
	t.Helper()
	b, err := store.CreateBackend(d, "b-"+name, "http://127.0.0.1:9", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "up-"+name, name)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The bound itself, pinned as a literal. Every "bounded" claim this feature
// makes — the 8 KiB in docs/api-contract.md and docs/workflows/
// modality-detection.md, "one row per model, cannot grow", the modal's
// truncation banner — rests on this number, and no other test would notice it
// moving (raise it to 1 MiB and the whole suite stays green while the DB
// promise quietly changes). Same discipline as the literal pins on the repo
// path: moving the cap must be a deliberate act that turns this red, and the
// docs move in the same commit.
func TestMaxRawEntryBytesIsPinned(t *testing.T) {
	const want = 8 << 10
	if store.MaxRawEntryBytes != want {
		t.Fatalf("store.MaxRawEntryBytes = %d, want %d (8 KiB) — the cap is a documented promise (#132): update docs/api-contract.md and docs/workflows/modality-detection.md in the same commit, and say why the DB may now hold %d bytes per model row",
			store.MaxRawEntryBytes, want, store.MaxRawEntryBytes)
	}
	// The marker must fit inside the cap, or BoundRawEntry's "never longer
	// than the cap" claim is false on its own terms.
	if len(store.RawEntryTruncatedMarker) >= want {
		t.Fatalf("the truncation marker (%d bytes) leaves no room for content inside the cap", len(store.RawEntryTruncatedMarker))
	}
}

// The bound: an entry that fits is stored verbatim; one that does not is a
// marked PREFIX of at most MaxRawEntryBytes total (the marker is paid for out
// of the cap, so the column can never exceed it), and the cut never splits a
// UTF-8 sequence.
func TestBoundRawEntry(t *testing.T) {
	t.Run("fits verbatim", func(t *testing.T) {
		raw := []byte(`{"id":"m","vision":true}`)
		got, trunc := store.BoundRawEntry(raw)
		if got != string(raw) || trunc {
			t.Errorf("BoundRawEntry = %q/%v, want the entry verbatim and no truncation", got, trunc)
		}
	})
	t.Run("exactly at the cap is not truncated", func(t *testing.T) {
		raw := []byte(strings.Repeat("a", store.MaxRawEntryBytes))
		got, trunc := store.BoundRawEntry(raw)
		if trunc || len(got) != store.MaxRawEntryBytes {
			t.Errorf("len = %d/%v, want the cap exactly and no truncation", len(got), trunc)
		}
	})
	t.Run("oversized truncates with a marker and stays under the cap", func(t *testing.T) {
		raw := []byte(`{"id":"m","card":"` + strings.Repeat("x", store.MaxRawEntryBytes*3) + `"}`)
		got, trunc := store.BoundRawEntry(raw)
		if !trunc {
			t.Fatal("a 3× oversized entry must report truncation")
		}
		if len(got) > store.MaxRawEntryBytes {
			t.Errorf("stored %d bytes, want at most the cap (%d)", len(got), store.MaxRawEntryBytes)
		}
		if !strings.HasSuffix(got, store.RawEntryTruncatedMarker) {
			t.Errorf("stored copy must end with the truncation marker, got …%q", got[len(got)-40:])
		}
		if !strings.HasPrefix(got, `{"id":"m","card":"xxx`) {
			t.Errorf("stored copy must be a PREFIX of the entry, got %q…", got[:20])
		}
	})
	t.Run("the cut lands on a rune boundary", func(t *testing.T) {
		// Put a 4-byte rune exactly across the cut line: a naive byte slice
		// would store half a rune and the modal would show U+FFFD.
		prefix := strings.Repeat("a", store.MaxRawEntryBytes-len(store.RawEntryTruncatedMarker)-1)
		raw := []byte(prefix + "😀" + strings.Repeat("b", store.MaxRawEntryBytes))
		got, trunc := store.BoundRawEntry(raw)
		if !trunc {
			t.Fatal("want truncation")
		}
		body := strings.TrimSuffix(got, store.RawEntryTruncatedMarker)
		if !utf8.ValidString(body) {
			t.Error("truncated copy is not valid UTF-8 — the cut split a rune")
		}
	})
	t.Run("nothing to store", func(t *testing.T) {
		for _, raw := range [][]byte{nil, {}, []byte("   \n")} {
			if got, trunc := store.BoundRawEntry(raw); got != "" || trunc {
				t.Errorf("BoundRawEntry(%q) = %q/%v, want nothing stored", raw, got, trunc)
			}
		}
	})
}

// SetModelDetection writes the detected pair AND the entry it was read from
// in one statement (#132), so a modal can never show a pair from one probe
// and the JSON from another. A nil/empty entry means "no entry this time" and
// must leave a stored one alone rather than clearing it.
func TestSetModelDetectionStoresRawEntry(t *testing.T) {
	d := newRawEntryDB(t)
	m := rawEntryModel(t, d, "detected")

	if m.HasRawEntry {
		t.Error("a fresh row has no stored entry")
	}
	if v, err := store.ModelRawEntry(d, m.ID); err != nil || v.Stored {
		t.Fatalf("fresh row = %+v/%v, want stored=false and no error", v, err)
	}

	upd, err := store.SetModelDetection(d, m.ID, []string{"image", "text"}, []string{"text"},
		[]byte(`{"id":"up-detected","architecture":{"modality":"vision"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(upd.InputModalities, ",") != "image,text" {
		t.Errorf("pair = %v, want the detected values", upd.InputModalities)
	}
	if !upd.HasRawEntry {
		t.Error("the row must report a stored entry after the write")
	}
	v, err := store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Stored || v.Truncated {
		t.Errorf("view = %+v, want stored and not truncated", v)
	}
	if v.Raw != `{"id":"up-detected","architecture":{"modality":"vision"}}` {
		t.Errorf("raw = %q, want the engine's bytes verbatim", v.Raw)
	}

	// A detection with no entry to store (nil raw) keeps the evidence.
	if _, err := store.SetModelModalitiesAuto(d, m.ID, []string{"text"}, []string{"text"}); err != nil {
		t.Fatal(err)
	}
	v2, err := store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v2.Stored || v2.Raw != v.Raw {
		t.Errorf("a pair-only write cleared the entry: %+v", v2)
	}

	// An oversized entry still lands — bounded, marked, and the write itself
	// succeeds (a chatty engine must never break a re-detect).
	huge := []byte(`{"id":"up-detected","card":"` + strings.Repeat("y", store.MaxRawEntryBytes*2) + `"}`)
	if _, err := store.SetModelDetection(d, m.ID, []string{"text"}, []string{"text"}, huge); err != nil {
		t.Fatalf("oversized entry broke the write: %v", err)
	}
	v3, err := store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v3.Stored || !v3.Truncated {
		t.Errorf("view = %+v, want stored + truncated", v3)
	}
	if len(v3.Raw) > store.MaxRawEntryBytes {
		t.Errorf("stored %d bytes, want at most the cap", len(v3.Raw))
	}
}

// The probe path: one write per row it saw, overwritten on the next probe,
// rows it did not see untouched, and a missing row is not an error (the
// catalog can lose a row between the probe and the write).
func TestSetModelRawEntriesOverwritesPerProbe(t *testing.T) {
	d := newRawEntryDB(t)
	a := rawEntryModel(t, d, "a")
	b := rawEntryModel(t, d, "b")

	n, err := store.SetModelRawEntries(d, map[int64][]byte{
		a.ID: []byte(`{"id":"up-a","v":1}`),
		b.ID: []byte(`{"id":"up-b","v":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("wrote %d rows, want 2", n)
	}
	// Second probe: a's engine entry changed, b is no longer listed.
	if _, err := store.SetModelRawEntries(d, map[int64][]byte{a.ID: []byte(`{"id":"up-a","v":2}`)}); err != nil {
		t.Fatal(err)
	}
	va, _ := store.ModelRawEntry(d, a.ID)
	vb, _ := store.ModelRawEntry(d, b.ID)
	if va.Raw != `{"id":"up-a","v":2}` {
		t.Errorf("a = %q, want the newest probe's entry", va.Raw)
	}
	if vb.Raw != `{"id":"up-b","v":1}` {
		t.Errorf("b = %q, want the entry from the last probe that saw it", vb.Raw)
	}
	// An unknown id and an empty entry are both no-ops, not errors.
	if n, err := store.SetModelRawEntries(d, map[int64][]byte{9999: []byte(`{}`), b.ID: []byte("  ")}); err != nil {
		t.Fatalf("unknown id / empty entry errored: %v", err)
	} else if n != 1 {
		t.Errorf("wrote %d, want only the unknown-id UPDATE (empty entry skipped)", n)
	}
	if v, _ := store.ModelRawEntry(d, b.ID); v.Raw != `{"id":"up-b","v":1}` {
		t.Errorf("a whitespace-only entry overwrote the stored one: %q", v.Raw)
	}
	if n, err := store.SetModelRawEntries(d, nil); err != nil || n != 0 {
		t.Errorf("empty batch = %d/%v, want 0/no error", n, err)
	}
}

// A manual PATCH is an admin choosing values, not a probe: it must not touch
// the stored entry (#132) — the evidence of what the engine said outlives
// every catalog edit.
func TestRawEntrySurvivesManualPatch(t *testing.T) {
	d := newRawEntryDB(t)
	m := rawEntryModel(t, d, "patched")
	entry := []byte(`{"id":"up-patched","labels":["vision"]}`)
	if _, err := store.SetModelDetection(d, m.ID, []string{"image", "text"}, []string{"text"}, entry); err != nil {
		t.Fatal(err)
	}

	in := []string{"text"}
	name := "renamed"
	price := int64(5)
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		Name:            &name,
		Prices:          [4]*int64{&price, nil, nil, nil},
		InputModalities: &in,
	}); err != nil {
		t.Fatal(err)
	}
	v, err := store.ModelRawEntry(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Stored || v.Raw != string(entry) {
		t.Errorf("PATCH cleared the stored entry: %+v", v)
	}
	cur, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !cur.HasRawEntry {
		t.Error("the row stopped reporting its stored entry")
	}
	if cur.ModalitiesSource != store.ModalitiesManual {
		t.Errorf("source = %q, want manual (the PATCH door still owns the pair)", cur.ModalitiesSource)
	}
}

// ModelRawEntry answers ErrNotFound for a row that does not exist — the door
// maps that to 404 rather than reporting "absent" for a phantom model.
func TestModelRawEntryUnknownModel(t *testing.T) {
	d := newRawEntryDB(t)
	if _, err := store.ModelRawEntry(d, 4242); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}
