package main

import (
	"context"
	"crypto/tls"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"llm-relay/internal/auth"
	"llm-relay/internal/config"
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
	o := fedOptions(&config.Config{PeerMaxInflight: 16})
	if o == nil || o.Version != "v4.5.6" {
		t.Errorf("fedOptions() = %+v, want Version v4.5.6", o)
	}
	if o.PeerInflight != 16 {
		t.Errorf("fedOptions().PeerInflight = %d, want 16 (RELAY_PEER_MAX_INFLIGHT)", o.PeerInflight)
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
	if err := store.RemoteTLSPutContext(context.Background(), d, &store.RemoteTLS{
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
	if err := store.RemoteTLSDeleteContext(context.Background(), d); err != nil {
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

// #40 (ocr round): concurrent TTL expiries must collapse into ONE store
// load (single-flight, load outside the mutex), and a panicking load must
// neither wedge the slot nor hand waiters a (nil, nil) handshake.
func TestCertCacheSingleFlight(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/sf.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	gen, err := tlscert.Generate([]string{"relay.example.fi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RemoteTLSPutContext(context.Background(), d, &store.RemoteTLS{
		CertPEM: gen.CertPEM, KeyPEM: gen.KeyPEM, Fingerprint: gen.Fingerprint,
		SANs: strings.Join(gen.SANs, ","), NotAfter: gen.NotAfter,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	old := certCacheTTL
	certCacheTTL = time.Hour // cold burst only: no expiry mid-test
	defer func() { certCacheTTL = old }()

	var loads atomic.Int64
	gate := make(chan struct{})
	certLoadProbe = func() { loads.Add(1); <-gate }
	defer func() { certLoadProbe = nil }()

	c := &certCache{db: d}
	const n = 16
	certs := make([]*tls.Certificate, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			certs[i], errs[i] = c.get(nil)
		}(i)
	}
	time.Sleep(50 * time.Millisecond) // pile the rest onto the leader
	close(gate)
	wg.Wait()
	if got := loads.Load(); got != 1 {
		t.Errorf("store loads for %d concurrent cold gets = %d, want exactly 1 (single-flight)", n, got)
	}
	for i := range certs {
		if errs[i] != nil || certs[i] == nil {
			t.Fatalf("get %d = %v/%v, want the stored cert", i, certs[i], errs[i])
		}
	}
}

func TestCertCachePanicDoesNotWedge(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/panic.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	gen, err := tlscert.Generate([]string{"relay.example.fi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RemoteTLSPutContext(context.Background(), d, &store.RemoteTLS{
		CertPEM: gen.CertPEM, KeyPEM: gen.KeyPEM, Fingerprint: gen.Fingerprint,
		SANs: strings.Join(gen.SANs, ","), NotAfter: gen.NotAfter,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int64
	certLoadProbe = func() {
		if calls.Add(1) == 1 {
			panic("boom: cert store on fire")
		}
	}
	defer func() { certLoadProbe = nil }()

	c := &certCache{db: d}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panicking load must propagate (handshake fails), not be swallowed")
			}
		}()
		_, _ = c.get(nil)
	}()
	// The slot was cleared by the defer: the next get becomes a fresh
	// leader and succeeds (no permanent wedge, no cached poison).
	cert, err := c.get(nil)
	if err != nil || cert == nil {
		t.Errorf("get after panic = %v/%v, want the stored cert", cert, err)
	}
}

// The half-set admin pair rule is a FIRST-BOOT rule (ocr #48-low6): it
// protects the empty-DB case (no admin, no dashboard path to create one);
// once users exist the pair is dead config and refusing boot would brick a
// working server over a cleaned-up env file — warn instead.
func TestBootstrapAdminHalfSetScopedToFirstBoot(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/boot.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	half := &config.Config{AdminUsername: "root", AdminPassword: ""}
	if err := bootstrapAdmin(d, half); err == nil {
		t.Fatal("half-set pair on an empty DB must refuse boot (no admin would exist)")
	}
	if _, err := store.CreateUser(d, "existing", "", "hash", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := bootstrapAdmin(d, half); err != nil {
		t.Fatalf("half-set pair after bootstrap must only warn, not refuse: %v", err)
	}
	// The happy paths are untouched: complete pair on an empty DB creates
	// the admin; on a populated DB it is a no-op.
	d2, err := db.Open(t.TempDir() + "/boot2.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if err := db.Migrate(d2); err != nil {
		t.Fatal(err)
	}
	full := &config.Config{AdminUsername: "root", AdminPassword: "hunter2hunter2"}
	if err := bootstrapAdmin(d2, full); err != nil {
		t.Fatal(err)
	}
	n, err := store.UserCount(d2)
	if err != nil || n != 1 {
		t.Fatalf("complete pair must create exactly one admin: %d (%v)", n, err)
	}
	if err := bootstrapAdmin(d2, full); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.UserCount(d2); n != 1 {
		t.Fatalf("bootstrap must be a no-op once users exist: %d", n)
	}
}

// The env bootstrap must honor the same 8-char password floor every
// dashboard path enforces (scan2 #26 residual): a one-character admin
// password on a headless-boot box has no dashboard door to fix it later.
func TestBootstrapAdminShortPassword(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/short.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	if err := bootstrapAdmin(d, &config.Config{AdminUsername: "root", AdminPassword: "short"}); err == nil {
		t.Fatal("sub-8-char ADMIN_PASSWORD on first boot must refuse (dashboard enforces the same floor)")
	}
	if n, _ := store.UserCount(d); n != 0 {
		t.Fatalf("refused bootstrap must create nothing: %d users", n)
	}
	// The floor is exactly the dashboard's: 8 chars passes.
	if err := bootstrapAdmin(d, &config.Config{AdminUsername: "root", AdminPassword: "12345678"}); err != nil {
		t.Fatalf("8-char password must pass the floor: %v", err)
	}
}

// A wedged cert load must not park TLS handshakes behind it forever
// (scan2 #3): the waiter branch has a deadline above the SQLite busy
// timeout, so handshakes queue with an honest error instead of piling up
// on a leader that will never publish.
func TestCertCacheWaiterDeadline(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/wd.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	oldTTL, oldWait := certCacheTTL, certLoadWait
	certCacheTTL = time.Hour
	certLoadWait = 80 * time.Millisecond
	defer func() { certCacheTTL, certLoadWait = oldTTL, oldWait }()
	gen, err := tlscert.Generate([]string{"relay.example.fi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RemoteTLSPutContext(context.Background(), d, &store.RemoteTLS{
		CertPEM: gen.CertPEM, KeyPEM: gen.KeyPEM, Fingerprint: gen.Fingerprint,
		SANs: strings.Join(gen.SANs, ","), NotAfter: gen.NotAfter,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	gate := make(chan struct{})
	certLoadProbe = func() { <-gate } // leader never publishes until the test ends
	defer func() { certLoadProbe = nil }()

	c := &certCache{db: d}
	leaderDone := make(chan struct{})
	go func() { defer close(leaderDone); _, _ = c.get(nil) }()
	time.Sleep(30 * time.Millisecond) // let the leader claim the slot

	start := time.Now()
	cert, err := c.get(nil)
	if err == nil || cert != nil {
		t.Fatalf("waiter on a wedged leader = %v/%v, want an honest error", cert, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waiter parked %v — the deadline did not bite", d)
	}
	close(gate)
	<-leaderDone
	// After the leader lands, a fresh get serves normally (no poison).
	if cert, err := c.get(nil); err != nil || cert == nil {
		t.Errorf("get after the leader landed = %v/%v, want the stored cert", cert, err)
	}
}

// ocr round on #3: the deadline must bound the LEADER, not just the
// waiters. The leader's read runs through RemoteTLSGetContext under that
// ctx (the context-free RemoteTLSGet wrapper was removed in #274 — every
// production caller takes a ctx); with the pool exhausted (sole
// conn held by a transaction) the leader's read must fail at certLoadWait
// and clear the single-flight slot — an unbounded leader parks forever,
// c.loading is never cleared, and every later handshake burns the full
// wait with no self-healing until a connection frees.
func TestCertCacheLeaderBounded(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/leader.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Wedge the pool: one conn allowed, held open — the cert read can
	// never get a connection (conn acquisition is where busy_timeout
	// does NOT help; only the ctx does).
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Fatal(err)
	}

	old := certLoadWait
	certLoadWait = 150 * time.Millisecond
	defer func() {
		certLoadWait = old
		tx.Rollback()
		d.SetMaxOpenConns(4)
	}()

	c := &certCache{db: d}
	// Bounded get: a mutation that removes the leader deadline must make
	// this FAIL in seconds, not hang the suite until the go-test timeout.
	getBounded := func() (time.Duration, error) {
		start := time.Now()
		done := make(chan error, 1)
		go func() { _, err := c.get(nil); done <- err }()
		select {
		case err := <-done:
			return time.Since(start), err
		case <-time.After(3 * time.Second):
			t.Fatal("certCache.get did not return — the leader load is not bounded")
			return 0, nil
		}
	}
	el, err := getBounded()
	if err == nil {
		t.Fatal("leader over an exhausted pool must fail, not serve")
	}
	if el > 2*time.Second {
		t.Fatalf("leader took %v — the load itself is not bounded", el)
	}
	c.mu.Lock()
	loading := c.loading
	c.mu.Unlock()
	if loading != nil {
		t.Error("single-flight slot not cleared after the bounded load — later handshakes would park on a dead leader")
	}
	// Slot cleared: the next call retries (bounded again) instead of
	// parking on the wedged leader. Forcing have=false simulates the TTL
	// expiry that would follow in production.
	c.mu.Lock()
	c.have = false
	c.mu.Unlock()
	if _, err := getBounded(); err == nil {
		t.Fatal("retry over the still-exhausted pool must also fail")
	}
}

// #86 review: apiSrv.Update must be ASSIGNED before any listener starts
// serving — ServeVersion reads the field on every /api/version request, so a
// write after ListenAndServe is a data race (the window is microseconds, so
// the race is unpinnable as a runtime test; the ordering is pinned on the
// source instead). The checker may be Started later (it needs the shutdown
// ctx) — construction is what must precede the listeners.
func TestUpdateCheckerWiredBeforeListeners(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	assign := strings.Index(s, "apiSrv.Update = upChk")
	if assign < 0 {
		t.Fatal("apiSrv.Update assignment not found in main.go")
	}
	firstListen := strings.Index(s, "ListenAndServe")
	if firstListen < 0 {
		t.Fatal("no ListenAndServe in main.go")
	}
	if assign > firstListen {
		t.Error("apiSrv.Update is assigned after the first ListenAndServe — data race with ServeVersion; construct the checker in the apiSrv field block")
	}
}
