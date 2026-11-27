package main

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
	"llm-relay/internal/store"
	"llm-relay/internal/tlscert"
)

// The startup assertion (ticket #43 review): the server must refuse to boot
// unless auth.BcryptCost is the production default — this is the runtime
// guard against a future config option or handler lowering it.
func TestAssertProductionBcryptCost(t *testing.T) {
	if err := assertProductionBcryptCost(); err != nil {
		t.Fatalf("production default must pass the startup assertion: %v", err)
	}
	old := auth.BcryptCost
	defer func() { auth.BcryptCost = old }()
	auth.BcryptCost = bcrypt.MinCost
	if err := assertProductionBcryptCost(); err == nil {
		t.Fatal("a lowered bcrypt cost must fail the startup assertion")
	}
}

// The ldflags stamp (-X main.version=…) must win over every fallback: that
// is the value the federation hello/hello_ack carries to both sides.
func TestBuildVersionPrefersStamp(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "v1.2.3-4-gabcdef"
	if got := buildVersion(); got != "v1.2.3-4-gabcdef" {
		t.Errorf("buildVersion() = %q, want the ldflags stamp", got)
	}
}

// An unstamped build must not report an empty or bogus version: `go test`
// compiles this package as a test binary whose build info says "(devel)",
// so the fallback chain lands on "dev".
func TestBuildVersionFallsBackToDev(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = ""
	if got := buildVersion(); got != "dev" {
		t.Errorf("buildVersion() = %q, want dev", got)
	}
}

// The stamped version must be the value handed to fed.NewManager — the
// only path by which it reaches the Federation page.
func TestFedOptionsCarryBuildVersion(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "v4.5.6"
	o := fedOptions()
	if o == nil || o.Version != "v4.5.6" {
		t.Errorf("fedOptions() = %+v, want Version v4.5.6", o)
	}
}

// #40: the TLS listener's GetCertificate must serve the row through a
// short-TTL cache instead of hitting the DB on every handshake. Proof
// shape: a cached failure must NOT flip to success the instant a row
// appears (it flips at TTL expiry), and a cached cert must NOT vanish the
// instant the row is deleted (it fails at TTL expiry). That is exactly the
// generate/rotate/delete-without-restart contract, bounded by the TTL.
func TestCertCacheServesWithinTTL(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/cert.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	old := certCacheTTL
	certCacheTTL = 60 * time.Millisecond
	defer func() { certCacheTTL = old }()

	c := &certCache{db: d}
	// No row yet: handshake fails with the operator-facing message.
	if _, err := c.get(nil); err == nil || !strings.Contains(err.Error(), "no TLS certificate") {
		t.Fatalf("missing row: %v, want the \"no TLS certificate configured\" error", err)
	}
	// A cert appears WHILE the failure is cached: still the cached error
	// (proves failures are cached, not re-read per handshake).
	gen, err := tlscert.Generate([]string{"relay.example.fi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RemoteTLSPut(d, &store.RemoteTLS{
		CertPEM: gen.CertPEM, KeyPEM: gen.KeyPEM, Fingerprint: gen.Fingerprint,
		SANs: strings.Join(gen.SANs, ","), NotAfter: gen.NotAfter,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.get(nil); err == nil {
		t.Error("fresh row served before TTL expiry — the failure was not cached")
	}
	// Past the TTL: the cert is picked up (generate applies without restart).
	time.Sleep(80 * time.Millisecond)
	cert, err := c.get(nil)
	if err != nil || cert == nil {
		t.Fatalf("after TTL: %v, want the stored cert", err)
	}
	// The row is deleted while the cert is cached: handshakes keep serving
	// the cached cert until the TTL expires (rotate/delete apply within it).
	if err := store.RemoteTLSDelete(d); err != nil {
		t.Fatal(err)
	}
	if _, err := c.get(nil); err != nil {
		t.Errorf("cert vanished before TTL — the success was not cached: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if _, err := c.get(nil); err == nil {
		t.Error("deleted cert still served after TTL expiry")
	}
}
