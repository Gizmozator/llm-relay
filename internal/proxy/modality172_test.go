// #172: a group's published/gated modality union is a promise about the POOL,
// so the member that actually answers must be able to keep it. Two shapes are
// pinned here end-to-end:
//
//   - the image-capable member's engine is DOWN: an image request to the
//     pooled name is refused with ZERO dials — it must never be dialed to the
//     text-only member that is up — while a text request to the same name
//     still serves.
//   - both engines are UP: every image request lands on the capable member,
//     whichever way the session hash ranks the two, so the narrowing never
//     sends non-text traffic to a member that cannot see it and never stops
//     the pooled name from serving what it can.
package proxy_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"llm-relay/internal/store"
)

// modelRecorder is an upstream that remembers how often it was DIALED (POSTs
// only — the health cache probes the same base URL with GETs and those are not
// traffic) and the last upstream model id it was dialed with, so a test can
// tell WHICH member of a group answered. The proxy rewrites `model` to the
// member's upstream id before the dial, which is exactly the identity needed.
type modelRecorder struct {
	seen  atomic.Int64
	last  atomic.Value
	inner http.Handler
}

func (m *modelRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		m.inner.ServeHTTP(w, r) // a health probe, not a dial
		return
	}
	m.seen.Add(1)
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(raw)))
	var peek struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(raw, &peek) == nil {
		m.last.Store(peek.Model)
	}
	m.inner.ServeHTTP(w, r)
}

func (m *modelRecorder) lastModel() string {
	if v, ok := m.last.Load().(string); ok {
		return v
	}
	return ""
}

// closedEngineURL returns the URL of an engine that is not there: a server
// started and immediately closed is a guaranteed connection refusal, so the
// health cache marks that backend offline on its first probe.
func closedEngineURL() string {
	dead := httptest.NewServer(okUpstream())
	url := dead.URL
	dead.Close()
	return url
}

// groupOver builds an enabled group named "pool" over the given models, in
// position order.
func groupOver(t *testing.T, g *modGateHarness, modelIDs ...int64) {
	t.Helper()
	grp, err := store.CreateGroup(g.h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	in := make([]store.GroupMemberInput, 0, len(modelIDs))
	for i, id := range modelIDs {
		in = append(in, store.GroupMemberInput{ModelID: id, Position: i})
	}
	if _, err := store.UpdateGroup(g.h.db, grp.ID, nil, ptrTrue(), in); err != nil {
		t.Fatal(err)
	}
}

func setImageInput(t *testing.T, g *modGateHarness, modelID int64) {
	t.Helper()
	img := []string{"text", "image"}
	if _, err := store.UpdateModelPatch(g.h.db, modelID, store.ModelPatch{InputModalities: &img}); err != nil {
		t.Fatal(err)
	}
}

// The capable member is offline: the pooled name still DECLARES image (some
// member does), so the union gate lets the request through — and the walk must
// then refuse it instead of dialing the text-only member that is up.
func TestGroupModalityRefusedWhenCapableMemberDown(t *testing.T) {
	live := &modelRecorder{inner: okUpstream()}
	g := newGateHarnessWith(t, live)
	dead, err := store.CreateBackend(g.h.db, "dead-vision", closedEngineURL(), "")
	if err != nil {
		t.Fatal(err)
	}
	vision, err := store.CreateModel(g.h.db, dead.ID, "up-vision", "vision-m")
	if err != nil {
		t.Fatal(err)
	}
	setImageInput(t, g, vision.ID)
	// pub-model (text, live upstream) first, so the walk would otherwise dial
	// it: position order and least-loaded both favour the reachable member.
	groupOver(t, g, 1, vision.ID)

	resp, errBody := g.postJSON(t, "/v1/chat/completions",
		strings.Replace(gateBodies["/v1/chat/completions"]["image"], "pub-model", "pool", 1))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("image with the capable member offline: status = %d (%v), want 503", resp.StatusCode, errBody)
	}
	if errBody["code"] != "no_capable_member" {
		t.Errorf("code = %q, want no_capable_member (body %v)", errBody["code"], errBody)
	}
	if !strings.Contains(errBody["message"], "image") {
		t.Errorf("message %q does not name the modality the client asked for", errBody["message"])
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("503 carries no Retry-After: the capability is real and may come back")
	}
	if got := live.seen.Load(); got != 0 {
		t.Errorf("refusal dialed the live text-only upstream %d times, want 0", got)
	}

	// The same pooled name still serves what the reachable member can do:
	// the refusal is about the modality, not the group.
	textBody := strings.Replace(gateBodies["/v1/chat/completions"]["text"], "pub-model", "pool", 1)
	resp2 := g.h.post(t, "/v1/chat/completions", textBody, nil)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("text request to the same group: status = %d, want 200", resp2.StatusCode)
	}
	if got := live.seen.Load(); got != 1 {
		t.Errorf("text request dialed %d times, want 1", got)
	}
}

// Both engines are up: the image request must land on the capable member for
// EVERY session, i.e. the narrowing runs before ranking rather than as a
// fallback after a failed dial.
func TestGroupModalityRoutesToCapableMember(t *testing.T) {
	recText := &modelRecorder{inner: okUpstream()}
	srvText := httptest.NewServer(recText)
	defer srvText.Close()
	recVis := &modelRecorder{inner: okUpstream()}
	srvVis := httptest.NewServer(recVis)
	defer srvVis.Close()

	g := newGateHarnessWith(t, okUpstream())
	beText, err := store.CreateBackend(g.h.db, "text-be", srvText.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	beVis, err := store.CreateBackend(g.h.db, "vis-be", srvVis.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	mText, err := store.CreateModel(g.h.db, beText.ID, "up-text", "m-text")
	if err != nil {
		t.Fatal(err)
	}
	mVis, err := store.CreateModel(g.h.db, beVis.ID, "up-vision", "m-vis")
	if err != nil {
		t.Fatal(err)
	}
	setImageInput(t, g, mVis.ID)
	groupOver(t, g, mText.ID, mVis.ID)

	// Distinct sessions spread over the hash ring: whichever member ranks
	// first, the image traffic may only ever reach the vision member.
	for i := 0; i < 6; i++ {
		body := strings.Replace(gateBodies["/v1/chat/completions"]["image"], "pub-model", "pool", 1)
		resp := g.h.post(t, "/v1/chat/completions", body,
			map[string]string{"X-Session-Id": fmt.Sprintf("s%d", i)})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("image request %d: status = %d, want 200", i, resp.StatusCode)
		}
	}
	if got := recText.seen.Load(); got != 0 {
		t.Errorf("text-only member was dialed %d times with image traffic, want 0", got)
	}
	if got := recVis.seen.Load(); got != 6 {
		t.Errorf("vision member got %d dials, want 6", got)
	}
	if got := recVis.lastModel(); got != "up-vision" {
		t.Errorf("vision member was dialed as %q, want its own upstream id", got)
	}
}
