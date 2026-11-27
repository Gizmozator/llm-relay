// End-to-end admission gate tests (ticket #33): real HTTP through the relay
// walk, a fake upstream whose requests the test releases one by one, so the
// queue behaviour (wait, FIFO release, 429 at depth, owner fast-pass
// overtake, abort cleanup) is observed at the wire, not just in the queue
// core.
package proxy_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-relay/internal/admission"
	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// gateUpstream blocks every request until the test releases them one at a
// time, announcing each arrival so the test can see exactly which requests
// reached the engine and in what order.
type gateUpstream struct {
	mu      sync.Mutex
	arrived chan string
	proceed []chan struct{}
}

func newGateUpstream() *gateUpstream {
	return &gateUpstream{arrived: make(chan string, 16)}
}

func (u *gateUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// Health probe (GET /v1/models): answer immediately. A group walk
		// filters candidates on backend health — a blocked probe would
		// read as "unhealthy" and empty the candidate list.
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[]}`)
		return
	}
	u.mu.Lock()
	ch := make(chan struct{})
	u.proceed = append(u.proceed, ch)
	u.mu.Unlock()
	u.arrived <- r.URL.Path
	<-ch
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"choices":[{"message":{"content":"hi"}}],
		"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
}

// release finishes the oldest still-blocked upstream request. When nothing
// is blocked yet (the slot handoff from the just-finished request takes a
// moment), it waits for the next arrival and releases that — so a release
// always means "let the running request finish and admit its successor".
func (u *gateUpstream) release(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		u.mu.Lock()
		if len(u.proceed) > 0 {
			close(u.proceed[0])
			u.proceed = u.proceed[1:]
			u.mu.Unlock()
			return
		}
		u.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("release: nothing arrived to release")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (u *gateUpstream) waitArrival(t *testing.T, want time.Duration) {
	t.Helper()
	select {
	case <-u.arrived:
	case <-time.After(want):
		t.Fatalf("no upstream arrival within %v", want)
	}
}

func (u *gateUpstream) expectNoArrival(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case p := <-u.arrived:
		t.Fatalf("unexpected upstream arrival: %s", p)
	case <-time.After(d):
	}
}

const chatBody = `{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`

// postAsync fires a chat request with the harness key and reports its
// status when it completes.
func (h *harness) postAsync(body string) <-chan int {
	ch := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+h.key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- 0
			return
		}
		resp.Body.Close()
		ch <- resp.StatusCode
	}()
	return ch
}

// postAs fires a chat request with an arbitrary key.
func (h *harness) postAs(key, body string) <-chan int {
	ch := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- 0
			return
		}
		resp.Body.Close()
		ch <- resp.StatusCode
	}()
	return ch
}

// gateHarness: the standard harness with the admission gate wired and test
// knobs; the model row gets the given patch before the test starts.
func gateHarness(t *testing.T, knobs admission.Knobs, patch store.ModelPatch) (*harness, *gateUpstream) {
	t.Helper()
	up := newGateUpstream()
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	h := newHarnessWithURL(t, srv)
	h.ph.Admission = admission.New(knobs)
	if _, err := store.UpdateModelPatch(h.db, 1, patch); err != nil {
		t.Fatal(err)
	}
	return h, up
}

func fn64(i int64) *int64   { return &i }
func strp(s string) *string { return &s }

// AC: limit 1 — request 2 waits, starts when a slot frees.
func TestProxyAdmissionQueuesAndReleases(t *testing.T) {
	h, up := gateHarness(t, admission.Knobs{MaxWait: 5 * time.Second, RetryAfter: time.Second},
		store.ModelPatch{ConcurrencyLimit: fn64(1)})
	r1 := h.postAsync(chatBody)
	up.waitArrival(t, 2*time.Second)
	r2 := h.postAsync(chatBody)
	up.expectNoArrival(t, 100*time.Millisecond) // queued behind r1
	if q, _ := h.ph.Admission.Snapshot(1); q != 1 {
		t.Fatalf("queued=%d want 1", q)
	}
	up.release(t) // r1 finishes → r2 admitted
	up.waitArrival(t, time.Second)
	if st := <-r1; st != 200 {
		t.Fatalf("r1 status %d", st)
	}
	up.release(t)
	if st := <-r2; st != 200 {
		t.Fatalf("r2 status %d", st)
	}
	if q, _ := h.ph.Admission.Snapshot(1); q != 0 {
		t.Fatalf("queued=%d want 0 after drain", q)
	}
}

// AC: queue depth (default = limit) exceeded → 429 with Retry-After.
func TestProxyAdmissionQueueFull429(t *testing.T) {
	h, up := gateHarness(t, admission.Knobs{MaxWait: 5 * time.Second, RetryAfter: 2 * time.Second},
		store.ModelPatch{ConcurrencyLimit: fn64(1)}) // depth defaults to 1
	r1 := h.postAsync(chatBody)
	up.waitArrival(t, 2*time.Second)
	r2 := h.postAsync(chatBody) // fills the depth-1 waiting room
	time.Sleep(150 * time.Millisecond)
	// The third request is rejected immediately (not queued).
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions", strings.NewReader(chatBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third request status %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("429 without Retry-After header")
	}
	up.release(t)
	if st := <-r1; st != 200 {
		t.Fatalf("r1 status %d", st)
	}
	up.release(t)
	if st := <-r2; st != 200 {
		t.Fatalf("r2 status %d", st)
	}
}

// AC: the backend owner's request overtakes the queued batch request.
func TestProxyAdmissionOwnerOvertakes(t *testing.T) {
	h, up := gateHarness(t, admission.Knobs{MaxWait: 5 * time.Second, RetryAfter: time.Second},
		store.ModelPatch{ConcurrencyLimit: fn64(1), FastpassMode: strp("owner")})
	// bob (h.key) is a plain user; make alice the backend owner.
	hash, _ := auth.HashPassword("y")
	alice, err := store.CreateUser(h.db, "alice", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetBackendOwner(h.db, 1, &alice.ID); err != nil {
		t.Fatal(err)
	}
	aplain, kh, prefix, _ := auth.GenerateAPIKey()
	if _, err := store.CreateKey(h.db, alice.ID, "k", kh, prefix); err != nil {
		t.Fatal(err)
	}

	b1 := h.postAs(h.key, chatBody) // batch occupies the only slot
	up.waitArrival(t, 2*time.Second)
	b2 := h.postAs(h.key, chatBody) // batch queued
	time.Sleep(150 * time.Millisecond)
	al := h.postAs(aplain, chatBody) // owner arrives last, jumps the queue
	time.Sleep(150 * time.Millisecond)
	up.release(t) // b1 finishes → the freed slot must go to the OWNER
	if st := <-b1; st != 200 {
		t.Fatalf("b1 status %d", st)
	}
	// The next upstream arrival is alice's request — proof she overtook
	// b2 (which is still queued behind her).
	up.waitArrival(t, time.Second)
	up.release(t) // alice finishes
	if st := <-al; st != 200 {
		t.Fatalf("owner status %d", st)
	}
	// b2 is admitted the moment alice's slot frees and blocks at the
	// upstream; its client must NOT have completed yet.
	up.waitArrival(t, time.Second)
	select {
	case st := <-b2:
		t.Fatalf("batch overtook its place: status %d", st)
	case <-time.After(50 * time.Millisecond):
	}
	up.release(t) // b2 finishes
	if st := <-b2; st != 200 {
		t.Fatalf("b2 status %d", st)
	}
}

// AC: a client that hangs up while queued leaves no ghost waiter: the depth
// drops and the next request waits only for the real slot.
func TestProxyAdmissionAbortNoLeak(t *testing.T) {
	h, up := gateHarness(t, admission.Knobs{MaxWait: 5 * time.Second, RetryAfter: time.Second},
		store.ModelPatch{ConcurrencyLimit: fn64(1)})
	r1 := h.postAsync(chatBody)
	up.waitArrival(t, 2*time.Second)

	// A queued client that cancels its request.
	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
			h.server.URL+"/v1/chat/completions", strings.NewReader(chatBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+h.key)
		_, err := http.DefaultClient.Do(req)
		gone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if q, _ := h.ph.Admission.Snapshot(1); q == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancelling client never queued")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-gone; err == nil {
		t.Fatal("canceled request returned no error")
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		if q, _ := h.ph.Admission.Snapshot(1); q == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("aborted waiter left in the queue (ghost)")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The next request waits only for r1's slot — no ghost ahead of it.
	r3 := h.postAsync(chatBody)
	up.expectNoArrival(t, 80*time.Millisecond)
	up.release(t) // r1 done → r3 admitted (the ghost did not steal its turn)
	up.waitArrival(t, time.Second)
	if st := <-r1; st != 200 {
		t.Fatalf("r1 status %d", st)
	}
	up.release(t)
	if st := <-r3; st != 200 {
		t.Fatalf("r3 status %d", st)
	}
}

// Reviewer round 1, finding 3: the admission WAIT budget is shared across
// the whole group retry-walk, not per candidate — a request must never
// consume len(candidates)×MaxWait of a held connection. Two members, both
// at capacity: the walk waits MaxWait ONCE, fails over with the budget
// spent, and answers 429.
func TestProxyAdmissionWalkSharedBudget(t *testing.T) {
	up1 := newGateUpstream()
	s1 := httptest.NewServer(up1)
	t.Cleanup(s1.Close)
	h := newHarnessWithURL(t, s1)
	h.ph.Admission = admission.New(admission.Knobs{MaxWait: 600 * time.Millisecond, RetryAfter: time.Second})
	up2 := newGateUpstream()
	s2 := httptest.NewServer(up2)
	t.Cleanup(s2.Close)
	b2, err := store.CreateBackend(h.db, "node-b", s2.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := store.CreateModel(h.db, b2.ID, "up-id2", "pool-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateModel(h.db, m2.ID, nil, nil,
		[4]*int64{ptr(100), ptr(200), ptr(10), ptr(0)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, m2.ID} {
		if _, err := store.UpdateModelPatch(h.db, id,
			store.ModelPatch{ConcurrencyLimit: fn64(1)}); err != nil {
			t.Fatal(err)
		}
	}
	g, err := store.CreateGroup(h.db, "gpool")
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := store.UpdateGroup(h.db, g.ID, nil, &on, []store.GroupMemberInput{
		{ModelID: 1, Weight: 1}, {ModelID: m2.ID, Weight: 1}}); err != nil {
		t.Fatal(err)
	}

	// Occupy the one slot on EACH member.
	r1 := h.postAsync(`{"model":"pub-model","messages":[{"role":"user","content":"hi"}]}`)
	up1.waitArrival(t, 2*time.Second)
	r2 := h.postAsync(`{"model":"pool-b","messages":[{"role":"user","content":"hi"}]}`)
	up2.waitArrival(t, 2*time.Second)

	// The group request: both members full. Shared budget ⇒ total wait
	// ≈ MaxWait (one clock), NOT 2×MaxWait (per-candidate clocks).
	start := time.Now()
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpool","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("group request status %d (%s), want 429", resp.StatusCode, body)
	}
	if elapsed >= 1100*time.Millisecond {
		t.Fatalf("walk consumed %v — per-candidate budgets (2×600ms) not shared", elapsed)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("walk gave up after %v — the first candidate should get the full budget", elapsed)
	}
	up1.release(t)
	if st := <-r1; st != 200 {
		t.Fatalf("r1 status %d", st)
	}
	up2.release(t)
	if st := <-r2; st != 200 {
		t.Fatalf("r2 status %d", st)
	}
}
