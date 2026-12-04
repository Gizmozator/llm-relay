// Scan-3 (#137) regression pins: failover 502 attribution to the last
// attempted candidate, client-gone classification on the buffered path,
// and refused-redirect Location passthrough.
package proxy_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// A group whose every member fails must meter the 502 row against the LAST
// attempted candidate, not the first-ranked pick: model/backend were only
// reassigned in the success branch, so the row (and fedOf()) could name a
// backend the walk never reached last.
func TestFailover502AttributesLastCandidate(t *testing.T) {
	gh := newGroupHarness(t)
	mA, upA := gh.addMember(t, "eng-a", "mm-a")
	mB, upB := gh.addMember(t, "eng-b", "mm-b")
	gh.makeGroup(t, "fail-g", []store.GroupMemberInput{
		{ModelID: mA.ID, Position: 0}, {ModelID: mB.ID, Position: 1},
	})

	// Probe the ranking: with both live, the session's first-ranked member
	// answers, which pins which member the all-down walk tries LAST.
	st, body := gh.chat(t, "fail-g", "s-rank")
	if st != 200 {
		t.Fatalf("probe status = %d, want 200: %s", st, body)
	}
	wantLast := mB
	if stamp(body) == "eng-b" {
		wantLast = mA
	}

	// Both engines go down: every attempt fails at the transport level.
	upA.Close()
	upB.Close()
	st, _ = gh.chat(t, "fail-g", "s-rank")
	if st != http.StatusBadGateway {
		t.Fatalf("all-down status = %d, want 502", st)
	}
	mid, req := gh.usageRow(t, 2) // probe row + 502 row
	if req != "fail-g" {
		t.Errorf("502 row model_requested = %q, want fail-g", req)
	}
	if mid != wantLast.ID {
		t.Errorf("502 row attributed to model id %d, want last-attempted member %d (%s): "+
			"the row named the first-ranked pick, which may not be who failed last",
			mid, wantLast.ID, wantLast.Name)
	}
}

// A client hang-up while the relay buffers a non-streaming reply must be
// metered as 499 (like the stream path), not 500: the read fails with
// context-cancelled because the upstream request rides r.Context().
func TestNonStreamClientGoneMeteredAs499(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush() // headers reach the relay; the body is what stalls
		}
		select {
		case <-time.After(5 * time.Second):
		case <-release:
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"late"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	h := newHarness(t, up)

	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err == nil {
		resp.Body.Close()
		t.Fatal("client should have timed out mid-body")
	}

	row := h.usageRow(t)
	if row.Status != 499 {
		t.Errorf("usage status = %d, want 499 (client gone, not a server error)", row.Status)
	}
}

// A refused 3xx (ErrUseLastResponse) is only meaningful with its target:
// the relay must forward Location, or the caller gets a bodiless redirect
// the SDKs surface as an opaque failure.
func TestRefusedRedirectForwardsLocation(t *testing.T) {
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://misconfigured.example/v1/chat/completions", http.StatusFound)
	})
	h := newHarness(t, up)
	// The test client must not follow the redirect either — that is the
	// very behavior the relay refuses on the backend leg.
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"pub-model","messages":[]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 passthrough", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "misconfigured.example") {
		t.Errorf("Location = %q, want the upstream target forwarded", loc)
	}
}
