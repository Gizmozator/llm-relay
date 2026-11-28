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

// Duplicate t keys: encoding/json lets the LAST win. When the peek fast
// path read the FIRST t (canonical prefix), a frame parsed as that type
// but re-tagging itself later must be refused by decodeWith (per-frame
// drop) instead of being dispatched with a mismatched payload.
func TestDecodeWithRejectsDuplicateTypeTag(t *testing.T) {
	data := []byte(`{"t":"res_body","id":"x","t":"req","method":"POST","path":"/v1/a"}`)
	typ, id, err := Peek(data)
	if err != nil {
		t.Fatal(err)
	}
	if typ != "res_body" || id != "x" {
		t.Fatalf("fast path expected, got typ=%q id=%q", typ, id)
	}
	if _, err := decodeWith(typ, data); err == nil {
		t.Fatalf("decodeWith(%q) accepted a frame whose payload re-tags itself", typ)
	}
}

// Duplicate id keys: the frame must never be delivered to the request the
// fast-path id names when the full parse disagrees (cross-stream injection
// defense). The pump drops it and the channel stays healthy.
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
		TResBody, TResEnd, TCancel, TPing, TPong, TNotices}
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
