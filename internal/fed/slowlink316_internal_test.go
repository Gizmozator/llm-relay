// Wire-survival pins for max-size frames (#316 round 4, review O5/O6).
//
// O5: Encode must not HTML-escape. json.Marshal escapes &<> to 6-byte
// \u00XX sequences; forwarded headers ride a denylist (fed headers), so a
// spoke's client can stuff ~1 MiB of raw header bytes that inflate ~6× on
// the wire — a MaxBody-compliant frame would then exceed the peer's
// derived ReadLimit headroom and kill the channel, breaking the very
// invariant the ReadLimit derivation claims.
//
// O6: coder/websocket implements the write ctx deadline by closing the
// WHOLE connection (setupWriteTimeout → context.AfterFunc → c.close()),
// and WS control frames cannot interleave inside one data frame, so a
// receiver mid-assembly cannot pong — both the 10s WriteTimeout and the
// peer's pong watch bound how large a single frame may be on a slow link.
// The streaming lane stays inside the envelope by chunking res_body well
// below MaxBody.
package fed

import (
	"strings"
	"testing"
)

// A frame whose forwarded header carries raw &<> bytes must reach the
// wire unescaped (still valid JSON — old peers decode it identically)
// and round-trip through Decode untouched.
func TestEncodeDoesNotHTMLEscape(t *testing.T) {
	f := &Req{T: TReq, ID: "r1", Method: "POST", Path: "/v1/chat/completions",
		Headers: Headers{{"X-Mark", "a&b<c>d"}, {"X-Quote", `say "hi" & bye`}},
		Body:    []byte("x")}
	b, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, esc := range []string{`\u0026`, `\u003c`, `\u003e`} {
		if strings.Contains(s, esc) {
			t.Fatalf("Encode HTML-escaped the frame (found %s): header bytes inflate ~6× on the wire and can exceed the peer's ReadLimit headroom", esc)
		}
	}
	if !strings.Contains(s, "a&b<c>d") {
		t.Errorf("encoded frame lost the raw marker: %s", s)
	}
	got, err := Decode(b)
	if err != nil {
		t.Fatalf("unescaped frame does not decode: %v", err)
	}
	req, ok := got.(*Req)
	if !ok {
		t.Fatalf("decoded %T, want *Req", got)
	}
	if len(req.Headers) != 2 || req.Headers[0][1] != "a&b<c>d" || req.Headers[1][1] != `say "hi" & bye` {
		t.Errorf("round-trip lost header bytes: %+v", req.Headers)
	}
}

// servedWriter must split a large upstream write into ≤ 3 MiB res_body
// frames: one MaxBody-granular frame (~42.7 MiB base64) takes longer than
// the 10s write deadline / pong watch on any link below ~4.3 MB/s, and
// coder/websocket kills the whole channel when the write ctx expires
// mid-flush. Small frames keep the streaming lane alive on links at the
// documented minimum rate.
func TestServedWriterChunksBelowCap(t *testing.T) {
	const maxChunk = 3 << 20
	var sizes []int
	w := &servedWriter{id: "r1", send: func(f Frame) error {
		if rb, ok := f.(*ResBody); ok {
			sizes = append(sizes, len(rb.Data))
		}
		return nil
	}}
	payload := make([]byte, 7<<20)
	n, err := w.Write(payload)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(payload) {
		t.Fatalf("Write = %d, want %d", n, len(payload))
	}
	if len(sizes) == 0 {
		t.Fatal("no res_body frames emitted")
	}
	total := 0
	for _, s := range sizes {
		if s > maxChunk {
			t.Fatalf("res_body chunk = %d bytes > 3 MiB: a single frame that size dies mid-flush on a slow link (#316 O6)", s)
		}
		total += s
	}
	if total != len(payload) {
		t.Fatalf("chunked total = %d, want %d", total, len(payload))
	}
}
