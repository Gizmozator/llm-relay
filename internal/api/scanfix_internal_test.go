// Whole-repo scan fix round (api internals): the audit actor fallback must
// distinguish a vanished account from a transient read error, and the
// version_warn gate must fail toward ENABLED on a read error.
package api

import (
	"strconv"
	"testing"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
)

func TestVersionWarnEnabledFailsTowardOn(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/warn.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	if !versionWarnEnabled(d) {
		t.Fatal("absent setting = enabled")
	}
	if err := store.SetSetting(d, "version_warn", "0"); err != nil {
		t.Fatal(err)
	}
	if versionWarnEnabled(d) {
		t.Fatal("explicit mute must mute")
	}
	if err := store.SetSetting(d, "version_warn", "1"); err != nil {
		t.Fatal(err)
	}
	if !versionWarnEnabled(d) {
		t.Fatal("explicit enable must enable")
	}
	// Transient read error (closed DB): NOT an explicit mute. Rendering it
	// OFF would let the next settings form-save persist "0" — a DB hiccup
	// silently becoming a permanent mute.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if !versionWarnEnabled(d) {
		t.Fatal("transient read error must keep the warning enabled")
	}
}

func TestActorNameFallbacks(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/actor.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: d}
	u, err := store.CreateUser(d, "bob", "", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.actorName(&auth.Claims{UserID: u.ID}); got != "bob" {
		t.Errorf("live account: got %q, want bob", got)
	}
	// Vanished account (ErrNotFound): the documented quiet fallback.
	if got := s.actorName(&auth.Claims{UserID: 424242}); got != "user#424242" {
		t.Errorf("vanished account: got %q, want user#424242", got)
	}
	if got := s.actorName(nil); got != store.AuditSystem {
		t.Errorf("nil claims: got %q, want %q", got, store.AuditSystem)
	}
	// Transient read error (closed DB): the fallback still lands (the audit
	// line must not be lost over a name) — and it is logged loudly, unlike
	// the ErrNotFound path.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if got := s.actorName(&auth.Claims{UserID: u.ID}); got != "user#"+strconv.FormatInt(u.ID, 10) {
		t.Errorf("transient error: got %q, want the user#<id> fallback", got)
	}
}
