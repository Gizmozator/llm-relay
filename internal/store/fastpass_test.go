// Fast-pass PATCH validation (ticket #33): every cross-field invariant is
// checked against the EFFECTIVE post-PATCH state, in both directions —
// turning fast-pass on without a gate, and zeroing the gates under a live
// fast-pass, must both be refused with ErrInvalid. The table runs on an
// ACTIVE base (mode owner): with the mode off the satellite columns are
// inert and get CLEARED instead of validated (the master-switch rule,
// covered by TestFastpassSatellitesClearedOnOff).
package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func fastpassDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir() + "/fastpass.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func fp(s string) *string      { return &s }
func fn(i int64) *int64        { return &i }
func fids(v ...int64) *[]int64 { return &v }

func TestFastpassPatchValidation(t *testing.T) {
	d := fastpassDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "fp-model", "")
	if err != nil {
		t.Fatal(err)
	}
	// Fresh row: no gate (concurrency_limit 0), fast-pass off.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{ConcurrencyLimit: fn(4)}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		patch store.ModelPatch
		bad   bool // want ErrInvalid
	}{
		{"owner with gate", store.ModelPatch{FastpassMode: fp("owner")}, false},
		{"bad mode", store.ModelPatch{FastpassMode: fp("yes")}, true},
		{"bad schedule", store.ModelPatch{FastpassSchedule: fp("8:00-17:00")}, true},
		{"wrap schedule", store.ModelPatch{FastpassSchedule: fp("22:00-06:00")}, false},
		{"all-day schedule", store.ModelPatch{FastpassSchedule: fp("00:00-00:00")}, false},
		{"limit over conc", store.ModelPatch{FastpassLimit: fn(5)}, true},
		{"limit at conc", store.ModelPatch{FastpassLimit: fn(4)}, false},
		{"limit negative", store.ModelPatch{FastpassLimit: fn(-1)}, true},
		{"slots over gate", store.ModelPatch{FastpassSlots: fn(5)}, true},
		{"slots at gate", store.ModelPatch{FastpassSlots: fn(4)}, false},
		{"user ids without allowlist", store.ModelPatch{FastpassUserIDs: fids(1)}, true},
		{"allowlist mode + ids", store.ModelPatch{FastpassMode: fp("allowlist"), FastpassUserIDs: fids(1)}, false},
	} {
		name := tc.name
		t.Run(name, func(t *testing.T) {
			// Reset to an active base each case: mode owner, no extras,
			// gate 4. Moving away from allowlist clears any stored ids
			// (the master-switch rule), so cases stay independent.
			if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
				FastpassMode: fp("owner"), FastpassSchedule: fp(""),
				FastpassLimit: fn(0), FastpassSlots: fn(0), ConcurrencyLimit: fn(4),
			}); err != nil {
				t.Fatal(err)
			}
			_, err := store.UpdateModelPatch(d, m.ID, tc.patch)
			if tc.bad && !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("%s: err=%v want ErrInvalid", name, err)
			}
			if !tc.bad && err != nil {
				t.Fatalf("%s: unexpected err=%v", name, err)
			}
		})
	}
}

// The master-switch rule (reviewer round 1, findings 1+2): fastpass_mode is
// the switch, the other four columns are its satellites. Moving the mode
// off (or away from allowlist) CLEARS the inert satellites — a stale list
// or limit would be a lie the UI could later re-apply — and inert columns
// must never refuse an unrelated edit.
func TestFastpassSatellitesClearedOnOff(t *testing.T) {
	d := fastpassDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "fp-clear", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		ConcurrencyLimit: fn(4), FastpassMode: fp("allowlist"), FastpassUserIDs: fids(2, 7),
		FastpassSchedule: fp("08:00-17:00"), FastpassLimit: fn(3), FastpassSlots: fn(2),
	}); err != nil {
		t.Fatal(err)
	}
	// mode → off clears every satellite.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FastpassMode: fp("off")}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FastpassMode != "off" || len(got.FastpassUserIDs) != 0 ||
		got.FastpassSchedule != "" || got.FastpassLimit != 0 || got.FastpassSlots != 0 {
		t.Fatalf("mode off left satellites behind: %+v", got)
	}
	// Re-arming must NOT resurrect the stale satellites.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FastpassMode: fp("owner")}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ModelByID(d, m.ID)
	if got.FastpassLimit != 0 || got.FastpassSlots != 0 || got.FastpassSchedule != "" ||
		len(got.FastpassUserIDs) != 0 {
		t.Fatalf("stale satellites resurrected: %+v", got)
	}
	// Finding 2 repro: an armed limit must not block lowering the gate
	// once the mode is off. Old code: {conc 4, limit 4} then mode off then
	// conc 1 → 400 about inert columns.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		FastpassMode: fp("allowlist"), FastpassUserIDs: fids(2), FastpassLimit: fn(4), FastpassSlots: fn(4),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FastpassMode: fp("off")}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{ConcurrencyLimit: fn(1)}); err != nil {
		t.Fatalf("inert limit blocked an unrelated gate edit: %v", err)
	}
	// Atomic "turn everything off" with junk satellites: dropped, not
	// rejected (off wins; the write lands clean).
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		FastpassMode: fp("owner"), FastpassLimit: fn(1),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		FastpassMode: fp("off"), FastpassLimit: fn(-1), FastpassSlots: fn(9),
	}); err != nil {
		t.Fatalf("off must drop junk satellites, not reject: %v", err)
	}
	got, _ = store.ModelByID(d, m.ID)
	if got.FastpassLimit != 0 || got.FastpassSlots != 0 {
		t.Fatalf("junk satellites survived the off write: %+v", got)
	}
	// allowlist → owner (staying ON) also clears the id list (finding 1:
	// the stored list would be a lie the UI could later re-apply).
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		FastpassMode: fp("allowlist"), FastpassUserIDs: fids(5),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FastpassMode: fp("owner")}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ModelByID(d, m.ID)
	if len(got.FastpassUserIDs) != 0 {
		t.Fatalf("allowlist→owner left the id list behind: %v", got.FastpassUserIDs)
	}
}

// The reverse direction: zeroing BOTH gates while fast-pass is on must be
// refused (a fast-pass with no queue in either state does nothing), and
// allowed together with turning the fast-pass off in the same PATCH.
func TestFastpassGateRemovalGuard(t *testing.T) {
	d := fastpassDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "fp-guard", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		ConcurrencyLimit: fn(2), FastpassMode: fp("owner"),
	}); err != nil {
		t.Fatal(err)
	}
	// Zeroing the only gate while mode=owner: refused.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{ConcurrencyLimit: fn(0)}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("zero gate under owner mode: err=%v want ErrInvalid", err)
	}
	// Same zero, but fast-pass off in the same PATCH: allowed (atomic).
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		ConcurrencyLimit: fn(0), FastpassMode: fp("off"),
	}); err != nil {
		t.Fatalf("zero gate with mode off: err=%v", err)
	}
	// fastpass_limit alone is a gate: owner + dynamic-only gate is legal.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		FastpassMode: fp("owner"), FastpassLimit: fn(2),
	}); err != nil {
		t.Fatalf("dynamic-only gate: err=%v", err)
	}
	// Slots must respect the dynamic-only gate too.
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{FastpassSlots: fn(3)}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("slots over dynamic gate: err=%v want ErrInvalid", err)
	}
}

// Round-trip: the five fields persist and read back through ModelByID.
func TestFastpassRoundTrip(t *testing.T) {
	d := fastpassDB(t)
	b, err := store.CreateBackend(d, "eng", "http://127.0.0.1:1", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(d, b.ID, "fp-rt", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModelPatch(d, m.ID, store.ModelPatch{
		ConcurrencyLimit: fn(6), FastpassMode: fp("allowlist"), FastpassUserIDs: fids(3, 9),
		FastpassSchedule: fp("08:00-17:00"), FastpassLimit: fn(2), FastpassSlots: fn(1),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ModelByID(d, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FastpassMode != "allowlist" || got.FastpassSchedule != "08:00-17:00" ||
		got.FastpassLimit != 2 || got.FastpassSlots != 1 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if len(got.FastpassUserIDs) != 2 || got.FastpassUserIDs[0] != 3 || got.FastpassUserIDs[1] != 9 {
		t.Fatalf("user ids round-trip: %v", got.FastpassUserIDs)
	}
}
