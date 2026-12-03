package proxy

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// probeBackend returns a server whose /health answers healthBody (HTTP 200)
// and whose /v1/models always lists one model.
func probeBackend(t *testing.T, healthBody string) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Write([]byte(healthBody))
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"m"}]}`))
		}
	}))
	t.Cleanup(up.Close)
	return up
}

// Real backends report /health version in different shapes: a plain string
// or an object (halogen-style api/engine/match). The probe must record the
// version when it can — and never let the version affect the model list.
func TestProbeHealthVersionShapes(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"string version", `{"version":"1.2.3"}`, "1.2.3"},
		{"object prefers api over engine", `{"version":{"api":"0.20.7","engine":"0.19.1","match":false}}`, "0.20.7"},
		{"object engine only", `{"version":{"engine":"0.20.7","match":true}}`, "0.20.7"},
		{"object without api or engine", `{"version":{"match":true}}`, ""},
		{"no version field", `{"status":"ok"}`, ""},
		{"null version", `{"version":null}`, ""},
		{"numeric version", `{"version":5}`, ""},
		{"malformed body", `<html>not json</html>`, ""},
		{"empty body", ``, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := probeBackend(t, tc.body)
			res := Probe(context.Background(), up.URL, "")
			if res.Version != tc.want {
				t.Errorf("version = %q, want %q", res.Version, tc.want)
			}
			// Informational only: whatever /health said, the model list
			// must still land complete.
			if !res.OK || len(res.Models) != 1 || res.Models[0].ID != "m" {
				t.Errorf("probe must still list models regardless of /health shape: %+v", res)
			}
		})
	}
}

// A /health body no parser can read must not abort or empty the probe: the
// version is dropped, the model list is returned as if /health were silent.
func TestProbeVersionFailureNeverBlocksModels(t *testing.T) {
	up := probeBackend(t, `}{ not json`)
	res := Probe(context.Background(), up.URL, "")
	if res.Version != "" {
		t.Errorf("version = %q from a malformed /health, want empty", res.Version)
	}
	if res.Error != "" {
		t.Errorf("error = %q, want empty", res.Error)
	}
	if !res.OK || len(res.Models) != 1 || res.Models[0].ID != "m" {
		t.Errorf("model list blocked by a version parse failure: %+v", res)
	}
}

// Engine meta (#37): halogen-style entries advertise context_length,
// max_tokens_cap and max_tokens_default beside the id. The probe parses
// them defensively — absent, null, wrong type, negative or float spellings
// never fail the probe; usable numbers land on the discovered model.
func TestProbeParsesEngineMeta(t *testing.T) {
	cases := []struct {
		name        string
		entry       string
		wantCtx     int64
		wantCap     int64
		wantDefault int64
	}{
		{"full halogen entry", `{"id":"hal","context_length":262144,"max_tokens_cap":8192,"max_tokens_default":1024}`, 262144, 8192, 1024},
		{"no meta", `{"id":"hal"}`, 0, 0, 0},
		{"null meta", `{"id":"hal","max_tokens_cap":null,"max_tokens_default":null}`, 0, 0, 0},
		{"string garbage", `{"id":"hal","max_tokens_cap":"lots","max_tokens_default":[]}`, 0, 0, 0},
		{"negative clamps to unset", `{"id":"hal","context_length":-5,"max_tokens_cap":-1}`, 0, 0, 0},
		{"float spelling", `{"id":"hal","max_tokens_cap":8192.0}`, 0, 8192, 0},
		{"object garbage", `{"id":"hal","max_tokens_cap":{"a":1}}`, 0, 0, 0},
		// Beyond int64 the float→int cast is implementation-defined on
		// amd64 (yields INT64_MIN): an out-of-range positive must read as
		// unset, never as a negative.
		{"float beyond int64", `{"id":"hal","max_tokens_cap":9.3e18}`, 0, 0, 0},
		{"float overflow exponent", `{"id":"hal","max_tokens_cap":1e999}`, 0, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/models" {
					io.WriteString(w, `{"data":[`+tc.entry+`]}`)
				}
			}))
			defer up.Close()
			res := Probe(context.Background(), up.URL, "")
			if !res.OK || len(res.Models) != 1 {
				t.Fatalf("garbage meta must never fail the probe: %+v", res)
			}
			m := res.Models[0]
			if m.ID != "hal" {
				t.Errorf("id = %q", m.ID)
			}
			if m.ContextLength != tc.wantCtx || m.MaxTokensCap != tc.wantCap || m.MaxTokensDefault != tc.wantDefault {
				t.Errorf("meta = ctx %d cap %d def %d, want %d/%d/%d",
					m.ContextLength, m.MaxTokensCap, m.MaxTokensDefault,
					tc.wantCtx, tc.wantCap, tc.wantDefault)
			}
		})
	}
}

// #129 ocr 2: per-entry tolerance must not make a wholly unreadable model list
// invisible. {"data":["gpt-4","gpt-3.5"]} is a shape real OpenAI-compatible
// stubs return; every entry is skipped, so the probe reports OK with no models
// — which is exactly what an engine that advertises nothing looks like in the
// UI and in RecordProbe. The verdict stays OK (the engine DID answer), the
// operator gets the reason and the count.
func TestProbeAllEntriesUnreadableIsVisible(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":["gpt-4","gpt-3.5",{"id":5},{"name":"no-id"}]}`)
		}
	}))
	defer up.Close()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	res := Probe(context.Background(), up.URL, "")
	log.SetOutput(old)
	if !res.OK || res.Error != "" {
		t.Fatalf("the verdict must stay OK for an unreadable list: %+v", res)
	}
	if len(res.Models) != 0 {
		t.Fatalf("models = %v, want none", res.Models)
	}
	if !strings.Contains(buf.String(), "none could be read") {
		t.Errorf("a fully skipped list logged nothing about it: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "4") {
		t.Errorf("the line should name how many entries were skipped: %q", buf.String())
	}
	// The healthy path stays silent: no line, no false alarm.
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"m"},{"id":""}]}`)
		}
	}))
	defer good.Close()
	buf.Reset()
	log.SetOutput(&buf)
	res = Probe(context.Background(), good.URL, "")
	log.SetOutput(old)
	if !res.OK || len(res.Models) != 1 {
		t.Fatalf("probe = %+v", res)
	}
	if strings.Contains(buf.String(), "none could be read") {
		t.Errorf("a list that produced models still warned: %q", buf.String())
	}
}

// scan2 #48: the probe client must never consult HTTP(S)_PROXY — the
// forwarding transport sets no Proxy, and a discovery verdict reached via
// the env proxy would call "up" a backend forwarding cannot reach while
// carrying the backend Authorization to a host the operator never
// configured. Structural assertion (same idiom as the healthClient test):
// the shared transport has no Proxy hook at all.
func TestProbeTransportNoEnvProxy(t *testing.T) {
	if probeTransport.Proxy != nil {
		t.Error("probe transport must not consult env proxies (Proxy must be nil)")
	}
}

// scan2 #49: a wedged /health must not eat into the models leg's budget.
// The health leg sleeps past its own 3 s deadline while /v1/models answers
// after 1 s: sequential legs would need ~4 s, concurrent ones ~3 s — the
// difference is what kept a slow tunneled connector's models leg inside
// (or outside) the caller's 10 s probe budget.
func TestProbeWedgedHealthDoesNotDelayModels(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			time.Sleep(3500 * time.Millisecond) // outlives the 3 s health deadline
			w.Write([]byte(`{"version":"too-late"}`))
		case "/v1/models":
			time.Sleep(1 * time.Second)
			w.Write([]byte(`{"data":[{"id":"m"}]}`))
		}
	}))
	t.Cleanup(up.Close)
	start := time.Now()
	res := Probe(context.Background(), up.URL, "")
	elapsed := time.Since(start)
	if !res.OK || len(res.Models) != 1 {
		t.Fatalf("models leg must succeed despite the wedged health: %+v", res)
	}
	if res.Version != "" {
		t.Errorf("version = %q, want empty (the wedged health must not land)", res.Version)
	}
	// Concurrent: max(3 s health deadline, 1 s models) ≈ 3 s.
	// Sequential (the old shape): 3 s + 1 s = 4 s.
	if elapsed > 3700*time.Millisecond {
		t.Errorf("probe took %v — the health leg is delaying the models leg", elapsed)
	}
}

// ocr round on #49: the health leg runs on its own goroutine, outside the
// HTTP handler's recover, and client.Do runs arbitrary RoundTrippers (the
// tunneled remote transport among them). A panic must be contained into
// "no version" — and must still land a value on the channel, or the success
// path's <-verCh blocks with no deadline of its own.
type panicOnHealth struct{ inner http.RoundTripper }

func (p panicOnHealth) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/health" {
		panic("boom from a wedged round tripper")
	}
	return p.inner.RoundTrip(r)
}

func TestProbeHealthLegPanicContained(t *testing.T) {
	up := probeBackend(t, `{"version":"v9"}`)
	client := &http.Client{
		Transport: panicOnHealth{inner: up.Client().Transport},
		Timeout:   5 * time.Second,
	}
	done := make(chan ProbeResult, 1)
	go func() { done <- ProbeWith(context.Background(), client, up.URL, "") }()
	var res ProbeResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ProbeWith did not return — the panic escaped or the version wait wedged")
	}
	if !res.OK || len(res.Models) != 1 {
		t.Fatalf("models leg must be unaffected by the health panic: %+v", res)
	}
	if res.Version != "" {
		t.Errorf("version = %q, want empty (panicked leg degrades to no version)", res.Version)
	}
}
