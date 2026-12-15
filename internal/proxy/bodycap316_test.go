// Honest reporting of body-cap refusals (#316): a request body over the
// federation body cap is refused at the SENDER (the fed tunnel wraps
// proxy.ErrBodyOverCap) — that is a request-size problem, not an upstream
// outage, and the walk must not report it as the upstream-down 502. When
// every candidate of the walk cap-refuses, the answer is an honest 413
// naming the cap (a client-facing contract) and how to shrink; in a mixed
// walk the answer stays 502 but the cap-refused attempt carries its own
// class, never "connection failed".
//
// Round-4 pins (review O1/O2/O4/O8): the advertised number must never sit
// ABOVE the enforced cap (floor, not round; sub-MiB caps name no number),
// a multi-cap walk names the SMALLEST cap (the only one every refusing
// route still honors), the 413 fires only when every candidate was
// actually attempted (gate-skipped candidates could still serve full
// size), and the text stays route-neutral (a caller must not learn its
// request crossed a federation tunnel).
package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/admission"
	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// capRefuseTransport reproduces the walk's failure shapes without a live
// tunnel: a candidate whose host contains one of the caps keys gets the
// error the fed tunnel returns for an over-cap body (wrapping
// proxy.ErrBodyOverCap), every other candidate gets a plain
// connection-refused dial error. The map value is the cap the refusal
// carries — production wrap sites carry fed.MaxBody through the typed
// proxy.BodyOverCapError, and the client-facing 413 text is derived from
// it; a value <= 0 wraps the bare sentinel (no cap carried) to pin the
// honest no-number fallback. Distinct per-host caps model the #317 world
// where different peers carry different caps.
type capRefuseTransport struct{ caps map[string]int64 }

func (t capRefuseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for host, capBytes := range t.caps {
		if !strings.Contains(req.URL.Host, host) {
			continue
		}
		if capBytes <= 0 {
			return nil, fmt.Errorf("federation tunnel: request body over the cap: %w", proxy.ErrBodyOverCap)
		}
		return nil, fmt.Errorf("federation tunnel: request body over the %d cap: %w",
			capBytes, &proxy.BodyOverCapError{Cap: capBytes})
	}
	return nil, errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
}

// errEnvelope decodes the error envelope returning both message and type
// (errMessage pins the api_error shape of the 502; a 413 carries
// request_too_large).
func errEnvelope(t *testing.T, body string) (string, string) {
	t.Helper()
	var j struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatalf("error body is not the error envelope: %q", body)
	}
	return j.Error.Message, j.Error.Type
}

// The single-cap-refusal walk on the dashboard chat channel: 413 with the
// cap named and shrink advice — not the upstream-down 502 — and the usage
// row records the honest status. The number is the FLOORED cap: the
// enforced limit is 32 MiB − 4 KiB, so the message must say 31 MiB —
// "32 MiB" would sit 4 KiB ABOVE the cap and a client trimming to the
// advertised limit would be refused again, the exact deterministic-retry
// trap this ticket kills (round-4 O1). The text names no route type: an
// API caller has no business learning its request crossed a federation
// tunnel (round-4 O8, #31 discipline).
func TestBodyOverCapChatAnswers413(t *testing.T) {
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "fedpeer")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{caps: map[string]int64{"127.0.0.1": 32<<20 - 4<<10}}}
	rec := chatDispatch(t, gh, "fed-m")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	msg, typ := errEnvelope(t, rec.Body.String())
	if typ != "request_too_large" {
		t.Errorf("error type = %q, want request_too_large", typ)
	}
	for _, want := range []string{"body limit", "31 MiB", "compact"} {
		if !strings.Contains(msg, want) {
			t.Errorf("413 message %q missing %q", msg, want)
		}
	}
	if strings.Contains(strings.ToLower(msg), "federation") {
		t.Errorf("413 message names the route type (disclosure + wrong for remote routes): %q", msg)
	}
	// The usage row records the honest status, not the upstream-down 502.
	if _, requested := gh.usageRow(t, 1); requested != "fed-m" {
		t.Fatalf("usage row requested = %q, want fed-m", requested)
	}
	var status int
	var errText string
	if err := gh.db.QueryRow(`SELECT status_code, error FROM usage_log ORDER BY id DESC LIMIT 1`).
		Scan(&status, &errText); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusRequestEntityTooLarge {
		t.Errorf("usage-row status = %d, want 413", status)
	}
	if errText != "request body over cap" {
		t.Errorf("usage-row error text = %q, want the stable cap phrase", errText)
	}
}

// The 413 is not chat-specific: ordinary /v1 traffic gets the same honest
// answer. The cap number is a client-facing contract, so naming it leaks no
// internals (#31 discipline holds — no addresses, no peer names) — and the
// phrase stays route-neutral (O8).
func TestBodyOverCapOrdinaryAnswers413(t *testing.T) {
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "fedpeer")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{caps: map[string]int64{"127.0.0.1": 32<<20 - 4<<10}}}
	st, body := gh.chat(t, "fed-m", "s-1")
	if st != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", st, body)
	}
	msg, typ := errEnvelope(t, body)
	if typ != "request_too_large" || !strings.Contains(msg, "body limit") {
		t.Errorf("ordinary 413 = %q / %q, want the honest cap message", typ, msg)
	}
	if strings.Contains(strings.ToLower(msg), "federation") {
		t.Errorf("ordinary 413 names the route type: %q", msg)
	}
}

// Mixed walk: one candidate cap-refuses, the other dials dead. The answer
// stays 502 (the pool really is partly down), but the cap-refused attempt
// must not masquerade as a connection failure — its class names the size
// problem so the chat page can tell the two apart.
func TestBodyOverCapMixedWalkKeeps502Class(t *testing.T) {
	gh := newGroupHarness(t)
	mA, upA := gh.addMember(t, "fed-a", "m-a")
	mB, _ := gh.addMember(t, "fed-b", "m-b")
	gh.makeGroup(t, "pool", []store.GroupMemberInput{{ModelID: mA.ID}, {ModelID: mB.ID}})
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{
		caps: map[string]int64{strings.TrimPrefix(upA.URL, "http://"): 32<<20 - 4<<10}}}
	rec := chatDispatch(t, gh, "pool")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
	msg := errMessage(t, rec.Body.String())
	if !strings.Contains(msg, "request too large for this route") {
		t.Errorf("mixed 502 = %q, want the cap class named", msg)
	}
	if !strings.Contains(msg, "connection refused") {
		t.Errorf("mixed 502 = %q, want the dial class beside it", msg)
	}
	if strings.Contains(msg, "connection failed") {
		t.Errorf("cap refusal classed as a connection failure: %q", msg)
	}
}

// The MiB figure in the 413 message is DERIVED from the cap the refusing
// route carried (#316 review F1): a hardcoded "(32 MiB)" would silently
// lie the day the cap moves. Legs: a refusal carrying a different cap
// must print THAT cap; a refusal carrying no cap must print no number
// rather than invent one; and a sub-MiB cap must fall through to the
// no-number branch instead of rendering "(0 MiB)" (round-4 O1).
func TestBodyOverCapMessageTracksErrorCap(t *testing.T) {
	// (i) a 5 MiB-carrying refusal prints 5 MiB, not the current default.
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "fedpeer")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{caps: map[string]int64{"127.0.0.1": 5 << 20}}}
	rec := chatDispatch(t, gh, "fed-m")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	msg, _ := errEnvelope(t, rec.Body.String())
	if !strings.Contains(msg, "5 MiB") || strings.Contains(msg, "32 MiB") {
		t.Errorf("413 message = %q, want the 5 MiB cap the refusal carried, not a hardcoded 32", msg)
	}

	// (ii) a refusal carrying no cap prints no number (honest fallback).
	gh2 := newGroupHarness(t)
	b2 := deadBackend(t, gh2, "fedpeer")
	if _, err := store.CreateModel(gh2.db, b2.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh2.ph.Client = &http.Client{Transport: capRefuseTransport{caps: map[string]int64{"127.0.0.1": 0}}}
	rec2 := chatDispatch(t, gh2, "fed-m")
	if rec2.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec2.Code, rec2.Body.String())
	}
	msg2, _ := errEnvelope(t, rec2.Body.String())
	if strings.Contains(msg2, "MiB") {
		t.Errorf("capless refusal invented a size: %q", msg2)
	}
	if !strings.Contains(msg2, "body limit") {
		t.Errorf("capless 413 lost the honest phrasing: %q", msg2)
	}

	// (iii) a sub-MiB cap floors to zero — name no number, never "(0 MiB)".
	gh3 := newGroupHarness(t)
	b3 := deadBackend(t, gh3, "fedpeer")
	if _, err := store.CreateModel(gh3.db, b3.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh3.ph.Client = &http.Client{Transport: capRefuseTransport{caps: map[string]int64{"127.0.0.1": 512 << 10}}}
	rec3 := chatDispatch(t, gh3, "fed-m")
	if rec3.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec3.Code, rec3.Body.String())
	}
	msg3, _ := errEnvelope(t, rec3.Body.String())
	if strings.Contains(msg3, "MiB") {
		t.Errorf("sub-MiB cap rendered a zero/rounded size: %q", msg3)
	}
	if !strings.Contains(msg3, "body limit") {
		t.Errorf("sub-MiB 413 lost the honest phrasing: %q", msg3)
	}
}

// A walk whose candidates refuse at DIFFERENT caps must name the
// SMALLEST one (round-4 O2): the advertised limit has to be satisfiable
// on every route that refused, or the client shrinks under a cap another
// candidate still refuses and the honest 413 turns into a 502 on retry.
// Today both wrap sites carry the same constant so the bug is latent —
// #317 (per-peer caps) makes it live, so it is pinned now.
//
// Ranking note: this harness's conversation-derived session HRW-ranks
// fed-b first (deterministic — rankMembers is stable), so the BIG cap
// sits on fed-b: pre-fix first-wins code then advertises 32 MiB and dies
// on the assertion. The assertion itself is order-independent — the
// message must always name the minimum.
func TestBodyOverCapMinCapNamed(t *testing.T) {
	gh := newGroupHarness(t)
	mA, upA := gh.addMember(t, "fed-a", "m-a")
	mB, upB := gh.addMember(t, "fed-b", "m-b")
	gh.makeGroup(t, "pool", []store.GroupMemberInput{{ModelID: mA.ID}, {ModelID: mB.ID}})
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{caps: map[string]int64{
		strings.TrimPrefix(upA.URL, "http://"): 5 << 20,        // second attempt: the small cap
		strings.TrimPrefix(upB.URL, "http://"): 32<<20 - 4<<10, // first attempt: the BIG cap
	}}}
	rec := chatDispatch(t, gh, "pool")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	msg, _ := errEnvelope(t, rec.Body.String())
	if !strings.Contains(msg, "5 MiB") || strings.Contains(msg, "31 MiB") || strings.Contains(msg, "32 MiB") {
		t.Errorf("413 message = %q, want the smallest cap (5 MiB): a bigger number is refused again by the small-cap route on retry", msg)
	}
}

// The 413 claims EVERY route refused on size — that is only honest when
// every candidate was actually attempted. An admission-gate skip (queue
// full/timeout on a non-last candidate) never dials and appends no
// attempt; the skipped backend might well serve the same body after a
// short wait, so the honest answer stays the existing 429/502 semantics
// (round-4 O4). Shape: the gate sits on the FIRST-ranked member (this
// harness's session-hash ranks fed-b first — see the note in
// TestBodyOverCapMinCapNamed) and the cap refusal on the last, so the
// pre-fix code sees attempts=[cap-refusal] and answers the false-every
// 413. B's only slot is occupied from the test: the walk's AcquireWait
// for B queues, times out, and SKIPS B — B is never dialed → 502.
func TestBodyOverCapGateSkipKeeps502(t *testing.T) {
	gh := newGroupHarness(t)
	mA, upA := gh.addMember(t, "fed-a", "m-a")
	mB, _ := gh.addMember(t, "fed-b", "m-b")
	gh.makeGroup(t, "pool", []store.GroupMemberInput{{ModelID: mA.ID}, {ModelID: mB.ID}})
	if _, err := gh.db.Exec(`UPDATE models SET concurrency_limit = 1 WHERE id = ?`, mB.ID); err != nil {
		t.Fatal(err)
	}
	gh.ph.Admission = admission.New(admission.Knobs{MaxWait: 50 * time.Millisecond, RetryAfter: time.Second})
	// Occupy B's only slot from the test: the walk's AcquireWait for B
	// queues, times out, and SKIPS B — B is never dialed.
	rel, err := gh.ph.Admission.AcquireWait(context.Background(),
		admission.Spec{ModelID: mB.ID, ConcurrencyLimit: 1}, 0, 0)
	if err != nil {
		t.Fatalf("occupying B's slot: %v", err)
	}
	defer rel()
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{
		caps: map[string]int64{strings.TrimPrefix(upA.URL, "http://"): 32<<20 - 4<<10}}}
	rec := chatDispatch(t, gh, "pool")
	if rec.Code == http.StatusRequestEntityTooLarge {
		t.Fatalf("413 after skipping an untried candidate — B could serve full-size after a wait; the honest answer is 502/429 semantics (%s)", rec.Body.String())
	}
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
}
