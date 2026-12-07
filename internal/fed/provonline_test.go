// Provider health stamp (#113): the catalog frame carries the provider's
// per-model verdict (pointer: explicit false survives omitempty, absent =
// old sender = assume online), a health transition re-pushes the catalog,
// and the consumer persists the flag on the borrowed row — the row stays
// VISIBLE, flagged offline (the owner decision: never withhold).
package fed_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"llm-relay/internal/fed"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// wireHealth mirrors main.go's #113 seams onto a test relay: the health
// cache re-pushes the catalog on a verdict flip, and the frame builder
// stamps entries from the cached verdicts.
func wireHealth(r *relay) {
	r.ph.Health.Changed = r.mgr.BackendHealthChanged
	r.mgr.SetBackendHealthy(r.ph.Health.CachedOnline)
}

// shortHealthTTL shrinks the probe cache TTL for one test (a verdict flip
// must be observable without waiting a minute); restored on cleanup.
func shortHealthTTL(t *testing.T) {
	t.Helper()
	old := proxy.HealthTTL
	proxy.HealthTTL = 10 * time.Millisecond
	t.Cleanup(func() { proxy.HealthTTL = old })
}

// probeNow drives one Status pass — the dashboard poll's job in production:
// stale entries re-probe, a flipped verdict fires the Changed hook.
func probeNow(t *testing.T, r *relay) {
	t.Helper()
	bs, err := store.ListBackends(r.db)
	if err != nil {
		t.Fatal(err)
	}
	r.ph.Health.Status(context.Background(), bs)
}

// toggleEngine is a mock engine whose /health can be failed on demand —
// the terom case: 502s behind a live tunnel, then 200s again.
type toggleEngine struct {
	srv  *httptest.Server
	down atomic.Bool
}

func newToggleEngine(t *testing.T) *toggleEngine {
	t.Helper()
	e := &toggleEngine{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if e.down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"version":"mock"}`)
	})
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

// shareOnEngine shares a model whose backend answers from a toggleEngine.
func shareOnEngine(t *testing.T, r *relay, name string, e *toggleEngine) *store.Model {
	t.Helper()
	b, err := store.CreateBackend(r.db, "engine-"+name, e.srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateModel(r.db, b.ID, name+"-up", name)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelFedVisibility(r.db, m.ID, store.FedVisAll, nil); err != nil {
		t.Fatal(err)
	}
	r.mgr.CatalogChanged()
	return m
}

// providerFlag reads the materialized row's persisted provider stamp; -1 =
// no row (which would mean the frame WITHHELD the model — the owner
// decision forbids that: offline rows stay visible, flagged).
func providerFlag(t *testing.T, d *sql.DB, alias, urlCond string) int {
	t.Helper()
	var v int
	err := d.QueryRow(`SELECT m.fed_provider_online FROM models m
		JOIN backends b ON b.id=m.backend_id
		WHERE m.alias=? AND b.base_url `+urlCond, alias).Scan(&v)
	if err == sql.ErrNoRows {
		return -1
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Wire round-trip: explicit false survives encode/decode, an online stamp
// and an absent field are indistinguishable on the wire (absent = assume
// online), and an old frame without the field decodes as no claim.
func TestCatalogFrameProviderOnlineWire(t *testing.T) {
	off := false
	cat := &fed.Catalog{T: fed.TCatalog, Models: []fed.CatalogModel{
		{Name: "up", UpstreamModel: "u"},
		{Name: "down", UpstreamModel: "d", Online: &off},
	}}
	raw, err := fed.Encode(cat)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"online":false`) {
		t.Fatalf("frame does not carry the offline stamp: %s", raw)
	}
	if strings.Count(string(raw), `"online"`) != 1 {
		t.Fatalf("the unstamped entry leaked an online field: %s", raw)
	}
	back, err := fed.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	decoded := back.(*fed.Catalog)
	if decoded.Models[0].Online != nil {
		t.Errorf("unstamped entry decoded a claim: %v, want nil (assume online)", *decoded.Models[0].Online)
	}
	if decoded.Models[1].Online == nil || *decoded.Models[1].Online {
		t.Error("round-trip lost the explicit offline stamp")
	}
	// Old sender (pre-#113): no field at all → no claim → today's behaviour.
	old, err := fed.Decode([]byte(`{"t":"catalog","models":[{"name":"x","upstream_model":"x"}],"groups":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if old.(*fed.Catalog).Models[0].Online != nil {
		t.Error("a frame without the field must decode as NO claim")
	}
}

// The spoke side end to end: the engine dies behind the live tunnel (the
// terom 502s), the next probe flips the verdict, the debounced re-push
// lands the offline stamp on the hub's borrowed row — the row STAYS (never
// withheld) and flips back when the engine recovers (502s then 200s).
func TestSpokeHealthTransitionRestampsHub(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	peer, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")
	wireHealth(spoke)
	shortHealthTTL(t)

	eng := newToggleEngine(t)
	shareOnEngine(t, spoke, "terom", eng)
	spoke.becomeSpoke(hub, tok)
	peerCond := fmt.Sprintf("= '%s'", store.PeerBackendURL(peer.ID))
	poll(t, "row materialized stamped online", func() bool {
		return providerFlag(t, hub.db, "terom", peerCond) == 1
	})

	eng.down.Store(true)
	poll(t, "hub row stamped offline after the probe", func() bool {
		probeNow(t, spoke)
		return providerFlag(t, hub.db, "terom", peerCond) == 0
	})

	eng.down.Store(false)
	poll(t, "hub row stamped online again after recovery", func() bool {
		probeNow(t, spoke)
		return providerFlag(t, hub.db, "terom", peerCond) == 1
	})
}

// The hub's own models carry the same stamp on its own push (the hub is the
// provider for its own capacity): the spoke's borrowed hub:// row flips
// offline when the hub's engine dies and back when it recovers.
func TestHubOwnModelsHealthStamp(t *testing.T) {
	hub := newRelay(t, "hub")
	hub.becomeHub()
	wireHealth(hub)
	shortHealthTTL(t)
	_, tok := hub.enroll("spoke-a")
	hub.serveConnect()
	spoke := newRelay(t, "spoke-a")

	eng := newToggleEngine(t)
	shareOnEngine(t, hub, "own", eng)
	spoke.becomeSpoke(hub, tok)
	poll(t, "hub model materialized on the spoke stamped online", func() bool {
		return providerFlag(t, spoke.db, "own", "LIKE 'hub://c%'") == 1
	})

	eng.down.Store(true)
	poll(t, "spoke row stamped offline after the hub probe", func() bool {
		probeNow(t, hub)
		return providerFlag(t, spoke.db, "own", "LIKE 'hub://c%'") == 0
	})

	eng.down.Store(false)
	poll(t, "spoke row stamped online again after hub recovery", func() bool {
		probeNow(t, hub)
		return providerFlag(t, spoke.db, "own", "LIKE 'hub://c%'") == 1
	})
}
