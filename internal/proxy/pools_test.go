// Provider pools end-to-end (ticket #31): the response attribution echo for
// expose_members groups (stream and non-stream, hidden groups untouched),
// and a pool over TWO federated members — two spokes behind the hub — that
// must spread sessions across both, answer as the member that served, and
// meter each row against the serving peer.
package proxy_test

import (
	"context"
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-relay/internal/store"
)

// echoUpstream stamps the model name it RECEIVED (the relay's rewritten
// wire name) into both the model field and the message content, so a test
// can tell which member's upstream id answered, and serves chat SSE when
// asked to stream.
func echoUpstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		name, _ := body["model"].(string)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"model\":%q,\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n", name)
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"model\":%q,\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n", name)
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c1","model":%q,"choices":[{"message":{"content":"served:%s"}}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":5}}`, name, name)
	})
}

// poolHarness: two local members (qwen-a/up-a, qwen-b/up-b) on the harness
// engine, pooled under "pool" with expose_members set as asked and enabled.
func poolHarness(t *testing.T, expose bool) *harness {
	t.Helper()
	h := newHarness(t, echoUpstream())
	backends, err := store.ListBackends(h.db)
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateModel(h.db, backends[0].ID, "up-a", "qwen-a")
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateModel(h.db, backends[0].ID, "up-b", "qwen-b")
	if err != nil {
		t.Fatal(err)
	}
	g, err := store.CreateGroup(h.db, "pool")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	_, err = store.UpdateGroup(h.db, g.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: a.ID, Weight: 1, Position: 0},
		{ModelID: c.ID, Weight: 1, Position: 1},
	}, store.WithExposeMembers(expose))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPoolAttributionEchoNonStreaming(t *testing.T) {
	h := poolHarness(t, true)
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pool","messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "s1"})
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	defer resp.Body.Close()
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	// The echo names the member that served, and the upstream stamp proves
	// it is the member whose engine actually answered.
	want := map[string]string{"qwen-a": "served:up-a", "qwen-b": "served:up-b"}
	if got, ok := want[out.Model]; !ok {
		t.Fatalf("response model = %q, want a member name", out.Model)
	} else if out.Choices[0].Message.Content != got {
		t.Errorf("served stamp %q does not match attributed member %q", out.Choices[0].Message.Content, out.Model)
	}
}

func TestPoolAttributionEchoStreaming(t *testing.T) {
	h := poolHarness(t, true)
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pool","stream":true,"messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "s2"})
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	defer resp.Body.Close()
	names := map[string]bool{"qwen-a": true, "qwen-b": true}
	sawDone, dataLines := false, 0
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			sawDone = true
			continue
		}
		dataLines++
		var chunk struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("data line not JSON after rewrite: %q", line)
		}
		if !names[chunk.Model] {
			t.Errorf("stream chunk model = %q, want a member name", chunk.Model)
		}
	}
	if dataLines != 2 || !sawDone {
		t.Errorf("stream shape changed: %d data lines, [DONE]=%v", dataLines, sawDone)
	}
}

func TestHiddenGroupKeepsPassThrough(t *testing.T) {
	h := poolHarness(t, false)
	resp := h.post(t, "/v1/chat/completions",
		`{"model":"pool","messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "s3"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	var out struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	// No expose flag: the historical byte-for-byte pass-through — the
	// engine's own id, not the relay member name.
	if out.Model != "up-a" && out.Model != "up-b" {
		t.Errorf("hidden group model = %q, want the upstream echo (pass-through)", out.Model)
	}
}

// fakeFed is the FedTransport seam: it answers peer:// requests locally,
// recording which peer served and the wire name the hub put on the frame.
type fakeFed struct {
	mu   sync.Mutex
	hits map[string]int
}

func (f *fakeFed) RoundTripFed(req *http.Request) (*http.Response, error) {
	var body map[string]any
	_ = json.NewDecoder(req.Body).Decode(&body)
	wire, _ := body["model"].(string)
	f.mu.Lock()
	f.hits[req.URL.Host]++
	f.mu.Unlock()
	payload := fmt.Sprintf(`{"id":"c1","model":"remote-name","served_peer":%q,"served_wire":%q,`+
		`"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
		req.URL.Host, wire)
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}, nil
}

func (f *fakeFed) IsHub() bool { return true }

// noUsageUpstream answers with a completion whose content is heavy in
// <, > and & and carries NO usage payload — metering then falls back to the
// text statistics, exactly the bytes the attribution rewrite must never
// reach (ticket #31 review 1/2).
func noUsageUpstream(content string, stream bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"model\":\"up\",\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", content)
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c1","model":"up","choices":[{"message":{"content":%q}}]}`, content)
	})
}

// twinPools: two same-length groups over two same-priced members of one
// engine — "pool-a" exposes its members, "pool-b" hides them. Same-length
// names keep request-derived estimates comparable between the two paths.
func twinPools(t *testing.T, content string, stream bool) *harness {
	t.Helper()
	h := newHarness(t, noUsageUpstream(content, stream))
	backends, err := store.ListBackends(h.db)
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateModel(h.db, backends[0].ID, "up-a", "qwen-a")
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateModel(h.db, backends[0].ID, "up-b", "qwen-b")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	for _, tc := range []struct {
		name   string
		member int64
		expose bool
	}{{"pool-a", a.ID, true}, {"pool-b", c.ID, false}} {
		g, err := store.CreateGroup(h.db, tc.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateGroup(h.db, g.ID, nil, &yes,
			[]store.GroupMemberInput{{ModelID: tc.member, Weight: 1}},
			store.WithExposeMembers(tc.expose)); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func usageRowsByGroup(t *testing.T, h *harness) map[string]store.UsageRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, rows, err := store.UsageDetail(context.Background(), h.db, &store.UsageFilter{AllUsers: true}, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 2 {
			out := map[string]store.UsageRow{}
			for _, r := range rows {
				if r.ModelRequ != nil {
					out[*r.ModelRequ] = r
				}
			}
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 2 usage rows, got %d", len(rows))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPoolMeteringReadsOriginalBytes(t *testing.T) {
	content := "<html>&amp; & <b>bold</b></html> entities <>& <>& <>& words & more <>&"
	h := twinPools(t, content, false)

	respA := h.post(t, "/v1/chat/completions", `{"model":"pool-a","messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "m1"})
	respA.Body.Close()
	if respA.StatusCode != 200 {
		t.Fatalf("expose pool status %d", respA.StatusCode)
	}
	respB := h.post(t, "/v1/chat/completions", `{"model":"pool-b","messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "m2"})
	respB.Body.Close()
	if respB.StatusCode != 200 {
		t.Fatalf("hidden group status %d", respB.StatusCode)
	}

	rows := usageRowsByGroup(t, h)
	a, b := rows["pool-a"], rows["pool-b"]
	// Byte-diff of the metering columns: the exposed pool must bill exactly
	// like the hidden one — the rewrite is decoration of forwarded bytes
	// only, never of the bytes ExtractUsage/estimation read.
	if a.Prompt != b.Prompt || a.Completion != b.Completion || a.Cached != b.Cached ||
		a.CacheWrite != b.CacheWrite || a.CostMicro != b.CostMicro || a.Estimated != b.Estimated {
		t.Errorf("metering differs:\n expose: prompt=%d completion=%d cached=%d cw=%d cost=%d est=%v\n hidden: prompt=%d completion=%d cached=%d cw=%d cost=%d est=%v",
			a.Prompt, a.Completion, a.Cached, a.CacheWrite, a.CostMicro, a.Estimated,
			b.Prompt, b.Completion, b.Cached, b.CacheWrite, b.CostMicro, b.Estimated)
	}
	if a.Completion == 0 || !a.Estimated {
		t.Fatalf("estimation did not run (completion=%d estimated=%v) — test proves nothing", a.Completion, a.Estimated)
	}
}

func TestPoolMeteringReadsOriginalBytesStream(t *testing.T) {
	content := "<html>&amp; & <b>bold</b></html> entities <>& <>& <>& words & more <>&"
	h := twinPools(t, content, true)

	respA := h.post(t, "/v1/chat/completions", `{"model":"pool-a","stream":true,"messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "m1"})
	respA.Body.Close()
	if respA.StatusCode != 200 {
		t.Fatalf("expose pool status %d", respA.StatusCode)
	}
	respB := h.post(t, "/v1/chat/completions", `{"model":"pool-b","stream":true,"messages":[{"role":"user","content":"hello there"}]}`,
		map[string]string{"X-Session-Id": "m2"})
	respB.Body.Close()
	if respB.StatusCode != 200 {
		t.Fatalf("hidden group status %d", respB.StatusCode)
	}

	rows := usageRowsByGroup(t, h)
	a, b := rows["pool-a"], rows["pool-b"]
	// The SSE accumulator must have fed on the ORIGINAL data payloads: the
	// <>&-heavy deltas estimate identically through the exposed pool.
	if a.Prompt != b.Prompt || a.Completion != b.Completion || a.Cached != b.Cached ||
		a.CacheWrite != b.CacheWrite || a.CostMicro != b.CostMicro || a.Estimated != b.Estimated {
		t.Errorf("stream metering differs:\n expose: prompt=%d completion=%d cached=%d cw=%d cost=%d est=%v\n hidden: prompt=%d completion=%d cached=%d cw=%d cost=%d est=%v",
			a.Prompt, a.Completion, a.Cached, a.CacheWrite, a.CostMicro, a.Estimated,
			b.Prompt, b.Completion, b.Cached, b.CacheWrite, b.CostMicro, b.Estimated)
	}
	if a.Completion == 0 || !a.Estimated {
		t.Fatalf("stream estimation did not run (completion=%d estimated=%v)", a.Completion, a.Estimated)
	}
}

func TestPoolOverTwoFederatedMembers(t *testing.T) {
	h := newHarness(t, http.NotFoundHandler()) // nothing local is servable
	fed := &fakeFed{hits: map[string]int{}}
	h.ph.Fed = fed

	var ownerID int64
	if err := h.db.QueryRow(`SELECT id FROM users WHERE username='bob'`).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	alice, _, err := store.CreatePeer(h.db, "alice", ownerID)
	if err != nil {
		t.Fatal(err)
	}
	bob, _, err := store.CreatePeer(h.db, "bobspoke", ownerID)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(peerID int64, name string, priceIn, priceOut int64) int64 {
		sb, err := store.EnsureSyntheticBackend(h.db, "peer-"+name, store.PeerBackendURL(peerID))
		if err != nil {
			t.Fatal(err)
		}
		m, err := store.CreateModel(h.db, sb.ID, "unused", "qwen-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateModel(h.db, m.ID, nil, nil,
			[4]*int64{&priceIn, &priceOut, new(int64), new(int64)}); err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	aliceModel := mk(alice.ID, "alice", 100, 200)
	bobModel := mk(bob.ID, "bob", 300, 200)
	g, err := store.CreateGroup(h.db, "qwen-pool")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := store.UpdateGroup(h.db, g.ID, nil, &yes, []store.GroupMemberInput{
		{ModelID: aliceModel, Weight: 1, Position: 0},
		{ModelID: bobModel, Weight: 1, Position: 1},
	}, store.WithExposeMembers(true)); err != nil {
		t.Fatal(err)
	}

	// /v1/models: the pool AND both members, each exactly once (no dupes).
	req, _ := http.NewRequest(http.MethodGet, h.server.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+h.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cat); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	count := map[string]int{}
	for _, e := range cat.Data {
		count[e.ID]++
	}
	for _, want := range []string{"qwen-pool", "qwen-alice", "qwen-bob"} {
		if count[want] != 1 {
			t.Errorf("/v1/models %q count = %d, want exactly 1", want, count[want])
		}
	}

	// Sessions spread across BOTH spokes; every reply is attributed to the
	// member that served, and the frame carried that member's catalog name.
	peerOf := map[string]string{"qwen-alice": fmt.Sprint(alice.ID), "qwen-bob": fmt.Sprint(bob.ID)}
	seen := map[string]int{}
	for i := 0; i < 16; i++ {
		resp := h.post(t, "/v1/chat/completions",
			fmt.Sprintf(`{"model":"qwen-pool","messages":[{"role":"user","content":"hello there %d"}]}`, i),
			map[string]string{"X-Session-Id": fmt.Sprintf("sess-%d", i)})
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("session %d: status %d: %s", i, resp.StatusCode, b)
		}
		var out struct {
			Model      string `json:"model"`
			ServedPeer string `json:"served_peer"`
			ServedWire string `json:"served_wire"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		host, ok := peerOf[out.Model]
		if !ok {
			t.Fatalf("session %d: model = %q, want a member name", i, out.Model)
		}
		if out.ServedPeer != host {
			t.Errorf("session %d: attributed %q but peer %s served", i, out.Model, out.ServedPeer)
		}
		if out.ServedWire != out.Model {
			t.Errorf("session %d: wire name %q, want the member catalog name %q", i, out.ServedWire, out.Model)
		}
		seen[out.Model]++
	}
	if seen["qwen-alice"] == 0 || seen["qwen-bob"] == 0 {
		t.Errorf("pool did not spread: %v", seen)
	}

	// Per-peer metering: every consumed usage row names the serving peer,
	// and both peers appear. The recorder flushes on its own tick — wait
	// for all 16 consumed rows (plus the hub's mirrored served rows).
	var consumed []int64 // fed_peer_id of each consumed row
	deadline := time.Now().Add(5 * time.Second)
	for {
		consumed = consumed[:0]
		q, err := h.db.Query(`SELECT fed_peer_id FROM usage_log WHERE fed_direction='consumed'`)
		if err != nil {
			t.Fatal(err)
		}
		for q.Next() {
			var p *int64
			if err := q.Scan(&p); err != nil {
				q.Close()
				t.Fatal(err)
			}
			if p == nil {
				q.Close()
				t.Fatal("consumed row without peer")
			}
			consumed = append(consumed, *p)
		}
		q.Close()
		if len(consumed) == 16 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(consumed) != 16 {
		t.Errorf("consumed rows = %d, want 16", len(consumed))
	}
	perPeer := map[int64]int{}
	for _, p := range consumed {
		perPeer[p]++
	}
	if perPeer[alice.ID] == 0 || perPeer[bob.ID] == 0 {
		t.Errorf("per-peer metering did not cover both spokes: %v", perPeer)
	}
}
