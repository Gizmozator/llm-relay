// Unit-word honesty (#290): the env bootstrap's short-password refusal must
// state the unit the check ACTUALLY counts. bootstrapAdmin gates with len()
// on the raw string — a BYTE count mirroring the dashboard's minPassBytes
// rule settled in #255 ("Both password bounds are BYTE counts ... which is
// why the rejection texts below say 'bytes'"; the same comment notes the env
// bootstrap mirrors the same floor) — so the message must never say
// "characters": for any non-ASCII password the two units diverge, and the
// operator would tune an env var against the wrong ruler.
//
// Pin idiom: substring assertions on door error texts, as throughout the
// house (e.g. internal/config/signidle257_test.go, internal/store/feddoor217_test.go).
package main

import (
	"strings"
	"testing"

	"llm-relay/internal/config"
	"llm-relay/internal/db"
)

func TestBootstrapAdminShortPasswordStatesBytes(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/unitword290.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}

	// 7 ASCII bytes < 8: refused, and the refusal names the counted unit.
	err = bootstrapAdmin(d, &config.Config{AdminUsername: "root", AdminPassword: "1234567"})
	if err == nil {
		t.Fatal("sub-8-byte ADMIN_PASSWORD on first boot must refuse")
	}
	msg := err.Error()
	if !strings.Contains(msg, "bytes") {
		t.Fatalf("bootstrap floor refusal must state the counted unit (bytes), got: %q", msg)
	}
	if strings.Contains(strings.ToLower(msg), "character") {
		t.Fatalf("bootstrap floor refusal must not claim 'characters' while counting bytes, got: %q", msg)
	}

	// The byte-vs-character divergence, pinned behaviourally (#140's spirit):
	// "pässww1" is 7 runes but 8 UTF-8 bytes — the byte floor ACCEPTS it,
	// where a character count would refuse. This is the semantics the word
	// "bytes" promises the operator.
	d2, err := db.Open(t.TempDir() + "/unitword290b.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if err := db.Migrate(d2); err != nil {
		t.Fatal(err)
	}
	if err := bootstrapAdmin(d2, &config.Config{AdminUsername: "root", AdminPassword: "pässww1"}); err != nil {
		t.Fatalf("7-rune/8-byte password must pass the BYTE floor (the dashboard counts bytes too): %v", err)
	}
}
