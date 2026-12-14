// Honest reporting of body-cap refusals (#316): a request body over the
// federation body cap is refused at the SENDER (the fed tunnel wraps
// proxy.ErrBodyOverCap) — that is a request-size problem, not an upstream
// outage, and the walk must not report it as the upstream-down 502. When
// every candidate of the walk cap-refuses, the answer is an honest 413
// naming the cap (a client-facing contract) and how to shrink; in a mixed
// walk the answer stays 502 but the cap-refused attempt carries its own
// class, never "connection failed".
package proxy_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// capRefuseTransport reproduces the walk's two failure shapes without a
// live tunnel: a candidate whose host matches capHost gets the error the
// fed tunnel returns for an over-cap body (wrapping proxy.ErrBodyOverCap),
// every other candidate gets a plain connection-refused dial error.
// capBytes is the cap the refusal carries — production wrap sites carry
// fed.MaxBody through the typed proxy.BodyOverCapError, and the client-
// facing 413 text is derived from it; capBytes <= 0 wraps the bare
// sentinel (no cap carried) to pin the honest no-number fallback.
type capRefuseTransport struct {
	capHost  string
	capBytes int64
}

func (t capRefuseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Host, t.capHost) {
		if t.capBytes <= 0 {
			return nil, fmt.Errorf("federation tunnel: request body over the cap: %w", proxy.ErrBodyOverCap)
		}
		return nil, fmt.Errorf("federation tunnel: request body over the %d cap: %w",
			t.capBytes, &proxy.BodyOverCapError{Cap: t.capBytes})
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
// row records the honest status.
func TestBodyOverCapChatAnswers413(t *testing.T) {
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "fedpeer")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{capHost: "127.0.0.1", capBytes: 32<<20 - 4<<10}}
	rec := chatDispatch(t, gh, "fed-m")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	msg, typ := errEnvelope(t, rec.Body.String())
	if typ != "request_too_large" {
		t.Errorf("error type = %q, want request_too_large", typ)
	}
	for _, want := range []string{"federation body limit", "32 MiB", "compact"} {
		if !strings.Contains(msg, want) {
			t.Errorf("413 message %q missing %q", msg, want)
		}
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
// internals (#31 discipline holds — no addresses, no peer names).
func TestBodyOverCapOrdinaryAnswers413(t *testing.T) {
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "fedpeer")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{capHost: "127.0.0.1", capBytes: 32<<20 - 4<<10}}
	st, body := gh.chat(t, "fed-m", "s-1")
	if st != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", st, body)
	}
	msg, typ := errEnvelope(t, body)
	if typ != "request_too_large" || !strings.Contains(msg, "federation body limit") {
		t.Errorf("ordinary 413 = %q / %q, want the honest cap message", typ, msg)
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
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{capHost: strings.TrimPrefix(upA.URL, "http://"), capBytes: 32<<20 - 4<<10}}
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
// lie the day the cap moves — the same comment-coupling class the ticket
// set out to remove. Legs: a refusal carrying a different cap must print
// THAT cap, and a refusal carrying no cap must print no number rather
// than invent one.
func TestBodyOverCapMessageTracksErrorCap(t *testing.T) {
	// (i) a 5 MiB-carrying refusal prints 5 MiB, not the current default.
	gh := newGroupHarness(t)
	b := deadBackend(t, gh, "fedpeer")
	if _, err := store.CreateModel(gh.db, b.ID, "up-m", "fed-m"); err != nil {
		t.Fatal(err)
	}
	gh.ph.Client = &http.Client{Transport: capRefuseTransport{capHost: "127.0.0.1", capBytes: 5 << 20}}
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
	gh2.ph.Client = &http.Client{Transport: capRefuseTransport{capHost: "127.0.0.1", capBytes: 0}}
	rec2 := chatDispatch(t, gh2, "fed-m")
	if rec2.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", rec2.Code, rec2.Body.String())
	}
	msg2, _ := errEnvelope(t, rec2.Body.String())
	if strings.Contains(msg2, "MiB") {
		t.Errorf("capless refusal invented a size: %q", msg2)
	}
	if !strings.Contains(msg2, "federation body limit") {
		t.Errorf("capless 413 lost the honest phrasing: %q", msg2)
	}
}
