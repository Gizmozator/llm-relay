// The FEATURE enum pins (#122): the mux registration table is the single
// source of truth — registered ⇒ advertised. Every generation route
// declares exactly one feature; the advertised set equals the registered
// set; no POST /v1 route may be hand-added outside the table (it would be
// served but never advertised — the drift the owner's addendum forbids).
package proxy_test

import (
	"io"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"llm-relay/internal/proxy"
)

// wantFeatures is the canonical advertised set — sorted, deduped (images
// ×3 and audio ×3 collapse to one member each). Removing a feature from the
// table or blanking one makes Features() lose a member → this pin goes red.
var wantFeatures = []string{"audio", "chat", "completions", "embeddings", "images", "messages", "moderations", "responses"}

func TestFeaturesAdvertisedSet(t *testing.T) {
	ph := proxy.New(nil, nil, false)
	got := ph.Features()
	if !reflect.DeepEqual(got, wantFeatures) {
		t.Errorf("Features() = %v, want %v", got, wantFeatures)
	}
	if !sort.StringsAreSorted(got) {
		t.Errorf("Features() must be sorted, got %v", got)
	}
	// Stable across calls (the advertisement must not churn).
	if !reflect.DeepEqual(got, ph.Features()) {
		t.Error("Features() not stable across calls")
	}
}

// Every generation route declares a non-empty feature, and the advertised
// set EQUALS the set derived from the table (registered ⇒ advertised —
// Features() may not hand-add or drop members).
func TestGenerationRoutesDeclareFeatures(t *testing.T) {
	ph := proxy.New(nil, nil, false)
	routes := ph.GenerationRoutes()
	if len(routes) == 0 {
		t.Fatal("generation route table is empty")
	}
	seen := map[string]bool{}
	for _, rt := range routes {
		if rt.Feature == "" {
			t.Errorf("route %s declares no feature (registered but never advertised)", rt.Pattern)
		}
		if !strings.HasPrefix(rt.Pattern, "POST /v1/") {
			t.Errorf("generation route %s is not a POST /v1/ route", rt.Pattern)
		}
		if rt.Handler == nil {
			t.Errorf("route %s has no handler", rt.Pattern)
		}
		seen[string(rt.Feature)] = true
	}
	derived := []string{}
	for f := range seen {
		derived = append(derived, f)
	}
	sort.Strings(derived)
	if !reflect.DeepEqual(ph.Features(), derived) {
		t.Errorf("advertised set %v != registered set %v from the table", ph.Features(), derived)
	}
}

// Source pin: no bare `mux.HandleFunc("POST /v1/` line may exist in
// proxy.go — every generation route rides the table. A hand-added line
// would register a route the advertisement never mentions (the exact drift
// the table exists to prevent).
func TestMuxNoBareGenerationRoutes(t *testing.T) {
	src, err := os.ReadFile("proxy.go")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, `mux.HandleFunc("POST /v1/`) {
			t.Errorf("proxy.go:%d registers a POST /v1 route outside the table: %s", i+1, strings.TrimSpace(line))
		}
	}
}

// Behavior pin: every table entry is actually routed by the live mux (the
// table and the mux cannot drift — a pattern in the table that the mux did
// not register would 404; a mux route outside the table is caught by the
// source pin above).
func TestEveryGenerationRouteRouted(t *testing.T) {
	stub := jsonAudioUpstream()
	h := newHarness(t, stub)
	for _, rt := range h.ph.GenerationRoutes() {
		path := strings.TrimPrefix(rt.Pattern, "POST ")
		resp := h.post(t, path, `{"model":"pub-model"}`, nil)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			t.Errorf("table route %s is not routed by the mux", rt.Pattern)
		}
	}
}

// The full server's relay mux must register its generation routes from
// THE table, never by hand (#126): main.go used to hand-write its POST /v1/
// lines, so every media endpoint added to the table since #118 shipped
// 404-ing on the full server while headless (which mounts Mux()) served
// them — and /api/info advertised features the relay did not route. A
// hand-written line here is that bug returning.
func TestMainGoRegistersFromTheTable(t *testing.T) {
	src, err := os.ReadFile("../../cmd/llm-relay/main.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for i, line := range strings.Split(s, "\n") {
		if strings.Contains(line, `HandleFunc("POST /v1/`) {
			t.Errorf("main.go:%d hand-registers a POST /v1 route outside the table loop: %s",
				i+1, strings.TrimSpace(line))
		}
	}
	if !strings.Contains(s, "for _, rt := range ph.GenerationRoutes()") ||
		!strings.Contains(s, "relayMux.HandleFunc(rt.Pattern, rt.Handler)") {
		t.Error("main.go does not register generation routes from ph.GenerationRoutes() — the table loop is the only allowed registration site (#126)")
	}
	// The single-model fetch is a GET (the table enumerates generation
	// capabilities only), so it rides main.go by hand — pin that it is
	// there, with the catch-all pattern the slash-name fix requires.
	if !strings.Contains(s, `HandleFunc("GET /v1/models/{rest...}", ph.ModelInfo)`) {
		t.Error(`main.go does not route GET /v1/models/{rest...} — the single-model fetch is unreachable on the full server`)
	}
}
