// Ticket #39 frames-codec hardening: the Peek fast path must agree with
// the full envelope parse, duplicate-key frames must be refused rather
// than cross-routed, and Encode must refuse a frame whose t tag is missing
// or wrong before it can poison a peer's channel.
package fed

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The Peek fast path must agree with the full envelope parse for every
// honest shape (canonical order, reordered fields, empty id, tag-only)
// and must bail to the full parse for everything else.
func TestPeekFastPathMatchesFullParse(t *testing.T) {
	full := func(data []byte) (string, string, bool) {
		var e struct {
			T  string `json:"t"`
			ID string `json:"id"`
		}
		if err := json.Unmarshal(data, &e); err != nil || e.T == "" {
			return "", "", false
		}
		return e.T, e.ID, true
	}
	cases := []string{
		`{"t":"ping"}`,
		`{"t":"pong"}`,
		`{"t":"res","id":"r1","status":200}`,
		`{"t":"res_body","id":"r1","data":"eA=="}`,
		`{"t":"res_end","id":"r1"}`,
		`{"t":"res_body","id":"","data":"eA=="}`,
		`{"t":"catalog","models":[],"groups":[]}`,
		`{"t":"req","id":"r1","method":"POST","path":"/v1/x","body":"` + strings.Repeat("A", 4096) + `"}`,
		// Non-canonical shapes (must fall back and still agree):
		`{"id":"r1","t":"res","status":200}`,
		`{"t":"res_body","data":"eA==","id":"r1"}`,
	}
	for _, c := range cases {
		typ, id, err := Peek([]byte(c))
		wt, wi, wok := full([]byte(c))
		if wok && (err != nil || typ != wt || id != wi) {
			t.Errorf("Peek(%s) = %q,%q,%v; full = %q,%q", c, typ, id, err, wt, wi)
		}
		if !wok && err == nil {
			t.Errorf("Peek(%s) accepted an envelope the full parse refuses", c)
		}
	}
	// Shapes the full parse refuses must stay refused (fallback path).
	for _, bad := range []string{`{"t":""}`, `{"t":"res","id":5}`, `not json`, `{"id":"x"}`} {
		if _, _, err := Peek([]byte(bad)); err == nil {
			t.Errorf("Peek(%s) accepted garbage", bad)
		}
	}
}

// Duplicate t keys: encoding/json lets the LAST win. The peek fast path
// BAILS on such frames (attack scan), so Peek resolves them with the same
// last-wins verdict as the full parse and decodeWith agrees with it. The
// decodeWith t-consistency check stays as defense in depth: a caller that
// routed on the FIRST t anyway (a stale peek, a future fast-path
// regression) still gets a per-frame refusal instead of a cross-routed
// payload.
func TestDecodeWithRejectsDuplicateTypeTag(t *testing.T) {
	data := []byte(`{"t":"res_body","id":"x","t":"req","method":"POST","path":"/v1/a"}`)
	typ, id, err := Peek(data)
	if err != nil {
		t.Fatal(err)
	}
	if typ != "req" || id != "x" {
		t.Fatalf("full-parse (last-wins) expected, got typ=%q id=%q", typ, id)
	}
	if _, err := decodeWith(typ, data); err != nil {
		t.Errorf("decodeWith(%q) refused a frame it agrees with: %v", typ, err)
	}
	if _, err := decodeWith("res_body", data); err == nil {
		t.Fatal("decodeWith(res_body) accepted a frame whose payload re-tags itself")
	}
}

// Attack scan: a duplicate top-level "t" or "id" must never let the fast
// path's FIRST-key read disagree with the full parse's LAST-key decode
// (cross-stream injection). fastPeek bails on every duplicate shape —
// canonical and spaced — and Peek then agrees with the full envelope parse
// both ways: the first-wins value is NOT returned, the last-wins value IS.
func TestPeekDuplicateKeyMatrix(t *testing.T) {
	cases := []struct {
		frame string
		typ   string
		id    string
	}{
		{`{"t":"res_body","id":"a","id":"b","data":"eA=="}`, "res_body", "b"},
		{`{"t":"res_body","id":"a","data":"eA==","id":"b"}`, "res_body", "b"},
		{`{"t":"res_body","t":"req","id":"a"}`, "req", "a"},
		{`{"t":"res_body","id":"a","data":"eA==","t":"req"}`, "req", "a"},
		// Spaced duplicates (later fields need not be canonical):
		{`{"t":"res_body","id":"a","x":1,"id" : "b"}`, "res_body", "b"},
		{`{"t":"res_body","id":"a","x":1,"id":  "b"}`, "res_body", "b"},
		// Review round: a comma INSIDE a string value must not hide the next
		// top-level key. A false key-scan that advances the walk past the
		// value's closing quote used to swallow the following top-level
		// comma and the duplicate key's opening quote — the walk must visit
		// EVERY comma position and never let the lookahead advance it.
		{`{"t":"cancel","id":"decoy","x":"y,","id":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","x":"y, ","id":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","x":"y," ,"id":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","x":"y,", "id":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","x":{"k":"y,"},"id":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","x":["y,"],"id":"victim"}`, "cancel", "victim"},
		{`{"t":"res_body","id":"a","x":"y,","t":"req"}`, "req", "a"},
	}
	for _, c := range cases {
		if _, _, ok := fastPeek([]byte(c.frame)); ok {
			t.Errorf("fastPeek(%s) accepted a duplicate-key frame", c.frame)
		}
		typ, id, err := Peek([]byte(c.frame))
		if err != nil || typ != c.typ || id != c.id {
			t.Errorf("Peek(%s) = %q,%q,%v; want %q,%q (last-wins)", c.frame, typ, id, err, c.typ, c.id)
		}
	}
}

// ocr round: encoding/json UNQUOTES object keys and falls back to
// CASE-INSENSITIVE field matching, so a duplicate t/id can ride past a
// literal-byte scanner as "\u0074", "\u0054", "T", "ID" or a mix of these.
// The enumeration must bail on every one of them (escaped keys cannot be
// cheaply unquoted here, so they are refused conservatively) and Peek must
// then agree with the full parse — last-wins, both directions.
func TestPeekDuplicateKeySmuggleMatrix(t *testing.T) {
	cases := []struct {
		frame string
		typ   string
		id    string
	}{
		{`{"t":"res_body","id":"a","\u0074":"req"}`, "req", "a"},
		{`{"t":"res_body","id":"a","\u0054":"req"}`, "req", "a"},
		{`{"t":"res_body","id":"a","\u0074":"req","x":1}`, "req", "a"},
		{`{"t":"res_body","id":"a","T":"req"}`, "req", "a"},
		{`{"t":"res_body","id":"a","t":"req"}`, "req", "a"}, // canonical dup (regression pin)
		{`{"t":"cancel","id":"decoy","\u0069\u0064":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","\u0069d":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","ID":"victim"}`, "cancel", "victim"},
		{`{"t":"cancel","id":"decoy","Id":"victim"}`, "cancel", "victim"},
	}
	for _, c := range cases {
		if _, _, ok := fastPeek([]byte(c.frame)); ok {
			t.Errorf("fastPeek(%s) accepted a smuggled duplicate-key frame", c.frame)
		}
		typ, id, err := Peek([]byte(c.frame))
		if err != nil || typ != c.typ || id != c.id {
			t.Errorf("Peek(%s) = %q,%q,%v; want %q,%q (last-wins)", c.frame, typ, id, err, c.typ, c.id)
		}
	}
	// Non-ASCII key spellings fold unpredictably (Go's Unicode case fold is
	// not reimplemented here), so the enumeration refuses them
	// conservatively — escaped and raw alike — and whatever the full parse
	// decides is what Peek must return.
	for _, frame := range []string{
		`{"t":"cancel","id":"decoy","\u0130d":"victim"}`,
		`{"t":"cancel","id":"decoy","İd":"victim"}`,
	} {
		if _, _, ok := fastPeek([]byte(frame)); ok {
			t.Errorf("fastPeek(%s) accepted a non-ASCII-key frame", frame)
		}
		var e struct {
			T  string `json:"t"`
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(frame), &e); err != nil {
			t.Fatalf("%s: %v", frame, err)
		}
		typ, id, err := Peek([]byte(frame))
		if err != nil || typ != e.T || id != e.ID {
			t.Errorf("Peek(%s) = %q,%q,%v; full parse = %q,%q", frame, typ, id, err, e.T, e.ID)
		}
	}
	// The enumeration is over-conservative rather than unsound for honest
	// frames: an array element equal to "t"/"id" (a header pair
	// ["x","t"]) trips a false-positive bail. Safe direction — the full
	// parse decides and the verdict is unchanged.
	honest := `{"t":"req","id":"r1","headers":[["x","t"],["y","id"]],"body":"eA=="}`
	typ, id, err := Peek([]byte(honest))
	if err != nil || typ != "req" || id != "r1" {
		t.Errorf("Peek(%s) = %q,%q,%v; want req,r1", honest, typ, id, err)
	}
}

// genPeekFrame builds one deterministic pseudo-random frame mixing the
// shapes that broke the scanner before: commas inside string values,
// escaped quotes, nested objects/arrays, spacing after commas, and
// duplicate t/id keys in plain, case-folded and escaped spellings.
func genPeekFrame(rng *rand.Rand) string {
	types := []string{"cancel", "res_body", "req", "res_end"}
	vals := []string{"a", "victim", "decoy", "x,y", `p\"q`, "y,", "y, ", " y", "t", "id", ""}
	dupKeys := []string{`"t"`, `"T"`, `"id"`, `"ID"`, `"\u0074"`, `"\u0069\u0064"`, `"\u0069d"`}
	spaces := []string{"", " ", "  ", "\t"}
	pick := func(ss []string) string { return ss[rng.Intn(len(ss))] }

	var sb strings.Builder
	sb.WriteString(`{"t":"` + pick(types) + `"`)
	if rng.Intn(10) != 0 {
		sb.WriteString(`,"id":"` + pick(vals) + `"`)
	}
	for i := 1 + rng.Intn(4); i > 0; i-- {
		sp := pick(spaces)
		switch rng.Intn(6) {
		case 0:
			sb.WriteString(`,"x"` + sp + `:` + sp + `"` + pick(vals) + `"`)
		case 1:
			sb.WriteString(`,"o":{"k":"y,"` + sp + `}`)
		case 2:
			sb.WriteString(`,"a":["y,"` + sp + `]`)
		case 3:
			sb.WriteString("," + sp + pick(dupKeys) + `:` + sp + `"smuggled"`)
		case 4:
			sb.WriteString(`,"n":1`)
		case 5:
			sb.WriteString(`,"h":[["k","v1,v2"],["k2","t"]]`)
		}
	}
	sb.WriteString("}")
	return sb.String()
}

// Review round: a deterministic differential fuzz (seeded, ~2k shapes)
// over the agreement contract: Peek's verdict must ALWAYS equal the full
// envelope parse (last-wins), and decodeWith on the peeked type must never
// hand back a frame whose own t/id disagree with what Peek routed on.
// Tiny frames, 2000 rounds — well under a second.
func TestPeekDecodeAgreementFuzz(t *testing.T) {
	rng := rand.New(rand.NewSource(20261129))
	for i := 0; i < 2000; i++ {
		frame := genPeekFrame(rng)
		var e envelope
		if err := json.Unmarshal([]byte(frame), &e); err != nil || e.T == "" {
			t.Fatalf("round %d: generator produced an invalid frame %s: %v", i, frame, err)
		}
		typ, id, err := Peek([]byte(frame))
		if err != nil || typ != e.T || id != e.ID {
			t.Fatalf("round %d: Peek(%s) = %q,%q,%v; full parse = %q,%q",
				i, frame, typ, id, err, e.T, e.ID)
		}
		if f, derr := decodeWith(typ, []byte(frame)); derr == nil {
			if frameTField(f) != typ {
				t.Fatalf("round %d: decodeWith(%q) on %s returned t=%q", i, typ, frame, frameTField(f))
			}
			if got := frameIDField(f); got != "" && got != id {
				t.Fatalf("round %d: decodeWith(%q) on %s returned id=%q, peeked %q", i, typ, frame, got, id)
			}
		}
	}
}

// The duplicate-key guard must not cost the honest hot path: canonical
// frames — including a base64 body and header values full of commas —
// still take the fast path.
func TestFastPeekHonestFramesStillFast(t *testing.T) {
	body := strings.Repeat("A", 64)
	cases := []struct{ frame, typ, id string }{
		{`{"t":"res_body","id":"r1","data":"` + body + `"}`, "res_body", "r1"},
		{`{"t":"req","id":"r1","method":"POST","path":"/v1/x","headers":[["accept","a,b,c"],["x","y"]],"body":"eA=="}`, "req", "r1"},
		{`{"t":"ping"}`, "ping", ""},
	}
	for _, c := range cases {
		gotT, gotID, ok := fastPeek([]byte(c.frame))
		if !ok || gotT != c.typ || gotID != c.id {
			t.Errorf("fastPeek(%.40q...) = %q,%q,%v; want fast path %q,%q",
				c.frame, gotT, gotID, ok, c.typ, c.id)
		}
	}
}

// Duplicate id keys: the frame must never be delivered to the request the
// FIRST (fast-path) id names when the full parse disagrees (cross-stream
// injection defense). After the attack-scan fix Peek itself resolves the
// frame last-wins (id="mine"), so it routes to an unknown request and is
// ignored; routeInflight's re-check stays as defense in depth for any
// stale-peek caller. Either way the pump drops it and the channel stays
// healthy.
func TestRouteInflightRejectsDuplicateID(t *testing.T) {
	ws, client := wsPair(t)
	conn := NewConn(ws, Options{Log: log.New(io.Discard, "", 0),
		PingInterval: time.Hour, PongTimeout: time.Hour})
	go conn.Serve(context.Background())
	defer conn.Close(websocket.StatusNormalClosure, "done")

	ch, done, err := conn.OpenRequest("victim")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	wctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	if err := client.Write(wctx, websocket.MessageText,
		[]byte(`{"t":"res_body","id":"victim","id":"mine","data":"s3WNJg=="}`)); err != nil {
		t.Fatal(err)
	}
	// Negative assertion (kept short): the frame must NOT arrive on the
	// victim's channel.
	select {
	case f := <-ch:
		t.Fatalf("duplicate-id frame was delivered to the wrong request: %v", f)
	case <-time.After(500 * time.Millisecond):
	}
	if conn.Closed() {
		t.Error("channel died over a droppable frame")
	}
}

// Encode must refuse a frame whose t tag is missing or wrong: such a frame
// would poison the PEER's channel (Peek error → 1008), so the local bug
// has to fail at the call site instead.
func TestEncodeRejectsBadTypeTag(t *testing.T) {
	if _, err := Encode(&Ping{}); err == nil {
		t.Error("Encode accepted a Ping with no t tag")
	}
	if _, err := Encode(&Res{ID: "x", Status: 200}); err == nil {
		t.Error("Encode accepted a Res with no t tag")
	}
	if _, err := Encode(&Ping{T: "bogus"}); err == nil {
		t.Error("Encode accepted a Ping with a foreign t tag")
	}
	if _, err := Encode(&Ping{T: TPing}); err != nil {
		t.Errorf("Encode rejected an honest ping: %v", err)
	}
	// Value-typed frames (Encode(Ping{T: TPing})) no longer reach Encode
	// at all: FrameType is declared on pointer receivers (attack scan),
	// so a value frame does not satisfy Frame — that call is a compile
	// error, not the old runtime t="" confusion.
}

// Attack scan: a nil or typed-nil frame must be an Encode error, not a
// panic — a nil interface panics on f.FrameType() and a typed-nil pointer
// on the nil receiver's T field inside frameTField, and Conn.Send does not
// recover.
func TestEncodeRejectsNilFrames(t *testing.T) {
	if _, err := Encode(nil); err == nil {
		t.Error("Encode accepted a nil frame")
	}
	if _, err := Encode((*Hello)(nil)); err == nil {
		t.Error("Encode accepted a typed-nil frame")
	}
}

// frameTField (Encode's validator) and frameFactories (Decode's dispatch
// table) are parallel registries (review): a frame type added to one but not
// the other silently breaks the protocol in both directions. Pin that they
// agree — every factory's product reports the type it is registered under,
// and every type constant has a factory.
func TestFrameRegistriesAgree(t *testing.T) {
	for typ, factory := range frameFactories {
		f := factory()
		if f.FrameType() != typ {
			t.Errorf("frameFactories[%q] builds %T whose FrameType is %q", typ, f, f.FrameType())
		}
		// frameTField reads the wire t field, so it can only be checked
		// once T is populated: stamp it via reflection (the field every
		// frame struct declares first) and require the switch to read it
		// back — a type missing from frameTField's switch returns "".
		tv := reflect.ValueOf(f).Elem().FieldByName("T")
		if !tv.IsValid() || tv.Kind() != reflect.String {
			t.Errorf("%T has no string T field — frameTField cannot validate it", f)
			continue
		}
		tv.SetString(typ)
		if got := frameTField(f); got != typ {
			t.Errorf("frameTField(%T) = %q after stamping t=%q "+
				"(frameTField's switch is missing this type?)", f, got, typ)
		}
	}
	constants := []string{THello, THelloAck, TCatalog, TStatus, TReq, TRes,
		TResBody, TResEnd, TCancel, TPing, TPong, TNotices, TPeerHello, TPeerHelloAck}
	if len(constants) != len(frameFactories) {
		t.Errorf("%d type constants vs %d factories — a new frame type must be "+
			"registered in frameFactories AND covered by frameTField", len(constants), len(frameFactories))
	}
	for _, typ := range constants {
		if _, ok := frameFactories[typ]; !ok {
			t.Errorf("frame type constant %q has no factory", typ)
		}
	}
}
