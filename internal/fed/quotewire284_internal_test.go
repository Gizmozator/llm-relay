// Ticket #284 — the %q-quoting sweep of the remaining raw wire-path log
// sites, pinned BEHAVIORALLY at each class's emit sites (ticket v0.5.2
// anchors re-located on this tree @ 6727d3da; #283's merge drifted the
// serve.go metering block +10/+11 lines):
//
//	Class 1 — mt.path in meterTransit (serve.go :971/:978/:983) and its
//	peering twin meterTransitLink (:1085/:1092/:1097). Reachability per
//	the ticket's mitigation analysis: meterTransit runs only on a clean
//	ResEnd and a control-char path dies at the target-side URL parse, so
//	it is never metered; the reachable residue is NON-ASCII DISPLAY
//	SPOOFING riding a served path's FRAGMENT — fedEndpointFor cuts at
//	"?#…" on purpose, so "/v1/chat/completions#\u202e…" still matches a
//	metered endpoint while the raw bytes ride into the log line. U+202E
//	(RIGHT-TO-LEFT OVERRIDE) is a public Unicode bidi control character,
//	embedded here purely as the spoofing fixture. The control-char arm
//	(:971 only) is belt-and-braces BEYOND the verified reachability: it
//	pins the escape contract in case such a path ever arrives.
//
//	Class 2 — the five panic guards that log req.ID (serve.go :354/:405/
//	:521/:576/:801). Post-#228 the decode boundary (validWireRequestID in
//	Conn.Serve) kills control-char ids before a handler ever sees them —
//	the ticket verifies that mitigation TRUE — so quoting these sites is
//	same-class belt-and-braces. The pins call the guarded functions
//	DIRECTLY (the internal-test seam, bypassing the wire gate) exactly
//	like harden48's [41] guard tests, and drive real panics through the
//	proven levers (nil-db store reads, an injected panicking handler).
//	Four of the five carry the #228 forged-ID fixture end to end through
//	the guard's log line. transitFrame (:576) cannot: its own
//	registerTransit gate (#228) refuses malformed ids before any panicking
//	read, so that subtest pins the format conversion with an HONEST id —
//	the quoted rendering is the only observable difference there, and
//	that is exactly what the sweep changes.
//
// The pins compile against the PRE-FIX tree on purpose (fail-first): every
// assertion demands the %-quoted rendering, which the pristine raw-%s lines
// do not produce. No post-fix symbol is referenced.
package fed

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"llm-relay/internal/proxy"
	"llm-relay/internal/store"
)

// usageBody284 is a tail payload proxy.ExtractUsage accepts (the same shape
// harden48's pump test rides), so the metering arms walk past usage
// extraction down to the deeper failure branches they pin.
const usageBody284 = `{"usage":{"prompt_tokens":5,"completion_tokens":2}}`

// spoofPath284: a METERED endpoint whose fragment carries U+202E. The
// fragment is stripped before the endpoint match, so the path meters — while
// the raw bidi-override bytes are what a raw-%s log line would hand a
// forger. Public Unicode fixture, no identity or host rides it.
const spoofPath284 = "/v1/chat/completions#\u202eFAKE"

// escapedSpoof284 is spoofPath284's tail as it must appear once %q renders
// it: strconv.Quote escapes U+202E (a non-printable format character) as
// the six characters \u202e.
const escapedSpoof284 = `completions#\u202eFAKE`

// ctrlPath284 is the belt-and-braces fixture: newline + ANSI erase inside
// the fragment. NOT reachable in production per the ticket's mitigation
// analysis (the target-side URL parse kills it first) — pinned anyway so
// the escape contract holds even if that boundary ever moves.
const ctrlPath284 = "/v1/chat/completions#forged\nLINE\x1b[2K"

// assertQuoted284 is the class-shared shape: the captured log line MUST
// carry the quoted rendering and MUST NOT carry the raw fixture bytes.
// Pre-fix both arms fail (raw present, quoted absent); post-fix both hold.
func assertQuoted284(t *testing.T, out, quotedWant, rawBanned string) {
	t.Helper()
	if !strings.Contains(out, quotedWant) {
		t.Errorf("log line does not carry the quoted form %q:\n%s", quotedWant, out)
	}
	if strings.Contains(out, rawBanned) {
		t.Errorf("raw unquoted bytes rode the log line (%q present):\n%s", rawBanned, out)
	}
}

// Class 1: every mt.path log site must %-quote the path. Each arm drives
// one early-return branch of meterTransit / meterTransitLink with the
// spoofed path; none of the arms reaches the ledger write (they all return
// at the pinned log line), so no db rows are needed except where the arm
// pins the store-lookup branch itself.
func TestMeterTransitQuotesSpoofedPath(t *testing.T) {
	newCap := func() (*syncBuf, *Manager) {
		buf := &syncBuf{}
		return buf, &Manager{opts: Options{Log: log.New(buf, "", 0)}}
	}

	t.Run("transit_no_usage", func(t *testing.T) {
		buf, m := newCap()
		// Empty tail: usage extraction fails at :970 → the :971 log line.
		mt := &transitMeter{path: spoofPath284, reqBody: []byte(`{"model":"m"}`)}
		m.meterTransit(9, 7, mt)
		assertQuoted284(t, buf.String(), escapedSpoof284, "\u202eFAKE")
	})

	t.Run("transit_control_char_belt", func(t *testing.T) {
		buf, m := newCap()
		mt := &transitMeter{path: ctrlPath284, reqBody: []byte(`{"model":"m"}`)}
		m.meterTransit(9, 7, mt)
		out := buf.String()
		// Both escape classes must hold: \n as backslash-n, ESC as \x1b.
		if !strings.Contains(out, `forged\nLINE\x1b[2K`) {
			t.Errorf("control chars not escaped in the log line:\n%s", out)
		}
		if strings.Contains(out, "forged\nLINE") || strings.Contains(out, "\x1b[2K") {
			t.Errorf("raw control bytes rode the log line:\n%q", out)
		}
	})

	t.Run("transit_model_unreadable", func(t *testing.T) {
		buf, m := newCap()
		mt := &transitMeter{path: spoofPath284, reqBody: []byte(`{`)}
		mt.feed([]byte(usageBody284)) // extraction OK → falls through to the reqBody parse
		m.meterTransit(9, 7, mt)
		assertQuoted284(t, buf.String(), escapedSpoof284, "\u202eFAKE")
	})

	t.Run("transit_no_materialized_row", func(t *testing.T) {
		buf, m := newCap()
		m.db = scanDB(t) // migrated, empty: the lookup answers (nil, nil)
		mt := &transitMeter{path: spoofPath284, reqBody: []byte(`{"model":"m"}`)}
		mt.feed([]byte(usageBody284))
		m.meterTransit(9, 7, mt)
		assertQuoted284(t, buf.String(), escapedSpoof284, "\u202eFAKE")
	})

	t.Run("link_no_usage", func(t *testing.T) {
		buf, m := newCap()
		mt := &transitMeter{path: spoofPath284, reqBody: []byte(`{"model":"m"}`)}
		m.meterTransitLink(9, 3, mt)
		assertQuoted284(t, buf.String(), escapedSpoof284, "\u202eFAKE")
	})

	t.Run("link_model_unreadable", func(t *testing.T) {
		buf, m := newCap()
		mt := &transitMeter{path: spoofPath284, reqBody: []byte(`{`)}
		mt.feed([]byte(usageBody284))
		m.meterTransitLink(9, 3, mt)
		assertQuoted284(t, buf.String(), escapedSpoof284, "\u202eFAKE")
	})

	t.Run("link_no_materialized_row", func(t *testing.T) {
		buf, m := newCap()
		m.db = scanDB(t)
		mt := &transitMeter{path: spoofPath284, reqBody: []byte(`{"model":"m"}`)}
		mt.feed([]byte(usageBody284))
		m.meterTransitLink(9, 3, mt)
		assertQuoted284(t, buf.String(), escapedSpoof284, "\u202eFAKE")
	})
}

// Class 2: the five panic guards must %-quote req.ID. Each arm drives a
// REAL panic through the guard's function (the levers harden48 [41] proved:
// nil-db store reads, an injected panicking handler) and demands the
// quoted rendering of the id in the captured guard line.
func TestPanicGuardsQuoteWireIDs(t *testing.T) {
	quoted := strconv.Quote(forgedID) // the #228 injection fixture, same package

	t.Run("serve_frame_entry_guard", func(t *testing.T) {
		buf := &syncBuf{}
		ws, _ := wsPair(t)
		c := NewConn(ws, hardenOpts())
		// nil db: the peer-owner read at the top of serveFrame panics
		// before runServed's inner guard is ever installed.
		m := &Manager{opts: Options{Log: log.New(buf, "", 0)}}
		m.serveFrame(c, &store.Peer{ID: 1, OwnerUserID: 1}, 1, 0,
			&Req{T: TReq, ID: forgedID, Method: "POST",
				Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
		assertQuoted284(t, buf.String(),
			"serve "+quoted+" panicked", "serve "+forgedID+" panicked")
	})

	t.Run("peering_serve_frame_entry_guard", func(t *testing.T) {
		buf := &syncBuf{}
		ws, _ := wsPair(t)
		c := NewConn(ws, hardenOpts())
		// nil db: the link partner-name read panics inside the entry window.
		m := &Manager{opts: Options{Log: log.New(buf, "", 0)}}
		m.servePeerFrame(c, 3, &Req{T: TReq, ID: forgedID, Method: "POST",
			Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
		assertQuoted284(t, buf.String(),
			"peering: serve "+quoted+" panicked", "peering: serve "+forgedID+" panicked")
	})

	t.Run("served_request_inner_guard", func(t *testing.T) {
		buf := &syncBuf{}
		ws, _ := wsPair(t)
		c := NewConn(ws, hardenOpts())
		m := &Manager{opts: Options{Log: log.New(buf, "", 0)},
			served: map[string]context.CancelFunc{}}
		// registerServed deliberately does NOT re-gate the id charset
		// (#283 ticket boundary), so the forged id reaches ServeHTTP — and
		// the injected handler panics inside the inner guard's window.
		m.AttachServe(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom284")
		}))
		m.runServed(c, &proxy.FedServe{OriginPeer: 1},
			&Req{T: TReq, ID: forgedID, Method: "POST",
				Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
		assertQuoted284(t, buf.String(),
			"served request "+quoted+" panicked", "served request "+forgedID+" panicked")
	})

	t.Run("transit_frame_guard", func(t *testing.T) {
		buf := &syncBuf{}
		hub := NewHub(nil, hardenOpts(), "hub", "v")
		ws, _ := wsPair(t)
		target := NewConn(ws, hardenOpts())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go target.Serve(ctx)
		hub.register(&entry{conn: target, info: PeerInfo{PeerID: 7}})
		m := &Manager{hub: hub, opts: Options{Log: log.New(buf, "", 0)},
			served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
		// HONEST id on purpose: registerTransit's #228 charset gate refuses
		// a malformed id before any panicking read, so the forged fixture
		// cannot reach this guard through the function itself. The nil-db
		// attribution read still panics (harden48 [41]'s lever), and the
		// quoted rendering of the honest id is the observable sweep effect.
		m.transitFrame(9, 1, &Req{T: TReq, ID: "r284", TargetPeer: 7,
			Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)})
		assertQuoted284(t, buf.String(), `transit "r284" panicked`, "transit r284 panicked")
	})

	t.Run("transit_pump_guard", func(t *testing.T) {
		buf := &syncBuf{}
		hub := NewHub(nil, hardenOpts(), "hub", "v")
		tws, _ := wsPair(t)
		target := NewConn(tws, hardenOpts())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go target.Serve(ctx)
		hub.register(&entry{conn: target, info: PeerInfo{PeerID: 7}})
		rws, _ := wsPair(t)
		from := NewConn(rws, hardenOpts())
		go from.Serve(ctx)
		hub.register(&entry{conn: from, info: PeerInfo{PeerID: 9}})
		m := &Manager{hub: hub, opts: Options{Log: log.New(buf, "", 0)},
			served: map[string]context.CancelFunc{}, transit: map[string]*transitRoute{}}
		_, release, err := hub.OpenRequest(7, "anchor284") // hold the target slot
		if err != nil {
			t.Fatal(err)
		}
		ch := make(chan Frame, 4)
		// The pump has NO id gate of its own (the wire gate lives upstream in
		// Conn.Serve), so the forged fixture rides straight through to the
		// guard's log line: meterTransit's nil-db read panics on the clean
		// ResEnd, exactly like harden48's pump test.
		req := &Req{T: TReq, ID: forgedID, TargetPeer: 7,
			Path: "/v1/chat/completions", Body: []byte(`{"model":"m"}`)}
		mt := &transitMeter{path: req.Path, reqBody: req.Body}
		ch <- &ResBody{T: TResBody, ID: forgedID, Data: []byte(usageBody284)}
		ch <- &ResEnd{T: TResEnd, ID: forgedID}
		m.pumpTransit(from, 9, req, ch, nil, nil, mt, release)
		assertQuoted284(t, buf.String(),
			"transit pump "+quoted+" panicked", "transit pump "+forgedID+" panicked")
	})
}
