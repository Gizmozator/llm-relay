// Wire codec (plan 2026-11-22-relay-federation task 2): every frame type
// must round-trip through Encode/Decode, binary payloads must ride as
// base64, and the envelope peek must expose t/id for routing.
package fed_test

import (
	"encoding/json"
	"strings"
	"testing"

	"llm-relay/internal/fed"
)

func TestCodecRoundTrip(t *testing.T) {
	cases := []fed.Frame{
		&fed.Hello{T: fed.THello, Proto: 1, Name: "spoke-a", Version: "0.4.2"},
		&fed.HelloAck{T: fed.THelloAck, Proto: 1, Name: "hub-a", Version: "0.4.2",
			FedName: "Home Federation"},
		&fed.Catalog{T: fed.TCatalog, Origin: 3, Models: []fed.CatalogModel{
			{Name: "qwen", UpstreamModel: "qwen-up", PriceIn: 100, PriceOut: 200,
				PriceCacheRead: 10, PriceCacheWrite: 120, ContextLength: 262144,
				BenchTokPerS: 42.5, ConcurrencyLimit: 2, BusyThresholdPct: 80},
		}, Groups: []fed.CatalogGroup{
			{Name: "pool", Members: []fed.CatalogGroupMember{{ModelName: "qwen", Weight: 2}}},
		}},
		&fed.Status{T: fed.TStatus, PeerID: 2, Online: true},
		&fed.Req{T: fed.TReq, ID: "r1", TargetPeer: 4, OriginPeer: 2,
			Method: "POST", Path: "/v1/chat/completions",
			Headers: fed.Headers{{"Content-Type", "application/json"}, {"X-Dup", "a"}, {"X-Dup", "b"}},
			Body:    []byte{0x00, 0x01, 0x02, 0xff}},
		&fed.Res{T: fed.TRes, ID: "r1", Status: 200,
			Headers: fed.Headers{{"Content-Type", "text/event-stream"}}},
		&fed.ResBody{T: fed.TResBody, ID: "r1", Data: []byte{0xde, 0xad, 0xbe, 0xef}},
		&fed.ResEnd{T: fed.TResEnd, ID: "r1", Error: "upstream died"},
		&fed.Cancel{T: fed.TCancel, ID: "r1"},
		&fed.Ping{T: fed.TPing},
		&fed.Pong{T: fed.TPong},
	}
	for _, want := range cases {
		data, err := fed.Encode(want)
		if err != nil {
			t.Fatalf("encode %T: %v", want, err)
		}
		got, err := fed.Decode(data)
		if err != nil {
			t.Fatalf("decode %T (%s): %v", want, data, err)
		}
		if got.FrameType() != want.FrameType() {
			t.Errorf("type = %s, want %s", got.FrameType(), want.FrameType())
		}
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		if string(a) != string(b) {
			t.Errorf("round-trip %s: %s != %s", want.FrameType(), a, b)
		}
	}
}

// TestCodecHelloAckFedNameCompat pins the ticket #23 wire compat in both
// directions: an old hub's ack (no fed_name) must decode cleanly on the
// new spoke with an empty name (the spoke keeps its plain fairness label),
// and a new hub's ack must not break an old spoke — the field rides
// alongside the old ones and a decoder without it still parses the frame.
func TestCodecHelloAckFedNameCompat(t *testing.T) {
	// old hub → new spoke: absent field decodes to the empty name.
	old := []byte(`{"t":"hello_ack","proto":1,"name":"hub-a","version":"0.4.2"}`)
	f, err := fed.Decode(old)
	if err != nil {
		t.Fatalf("decode old ack: %v", err)
	}
	ack, ok := f.(*fed.HelloAck)
	if !ok || ack.FedName != "" || ack.Name != "hub-a" {
		t.Fatalf("old ack decode = %+v, want empty FedName", f)
	}
	// new hub → old spoke: the name is on the wire, and an old-spoke
	// struct (no FedName field) still decodes the frame — encoding/json
	// ignores the unknown member.
	data, err := fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: 1,
		Name: "hub-a", Version: "0.4.2", FedName: "Home Federation"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"fed_name":"Home Federation"`) {
		t.Errorf("fed_name missing from the wire: %s", data)
	}
	var oldSpoke struct {
		T       string `json:"t"`
		Proto   int    `json:"proto"`
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &oldSpoke); err != nil {
		t.Fatalf("old-spoke decode of a new ack: %v", err)
	}
	if oldSpoke.T != fed.THelloAck || oldSpoke.Name != "hub-a" || oldSpoke.Proto != 1 {
		t.Errorf("old-spoke decode = %+v", oldSpoke)
	}
	// A new hub with no name set sends the old shape: the empty field is
	// omitted, so absence and empty mean the same to the spoke.
	data, err = fed.Encode(&fed.HelloAck{T: fed.THelloAck, Proto: 1,
		Name: "hub-a", Version: "0.4.2"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "fed_name") {
		t.Errorf("empty fed_name must be omitted: %s", data)
	}
}

func TestCodecBinaryIsBase64(t *testing.T) {
	// The documented choice: []byte fields marshal as base64 strings.
	data, err := fed.Encode(&fed.ResBody{T: fed.TResBody, ID: "r1", Data: []byte{0, 1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"data":"AAEC"`) {
		t.Errorf("body chunk not base64 on the wire: %s", data)
	}
}

func TestCodecPeek(t *testing.T) {
	typ, id, err := fed.Peek([]byte(`{"t":"res_body","id":"r7","data":"AAA="}`))
	if err != nil || typ != "res_body" || id != "r7" {
		t.Errorf("peek = %q %q %v", typ, id, err)
	}
	if _, _, err := fed.Peek([]byte(`{"id":"x"}`)); err == nil {
		t.Error("frame without t accepted")
	}
}

func TestCodecUnknownType(t *testing.T) {
	if _, err := fed.Decode([]byte(`{"t":"from_the_future"}`)); err == nil {
		t.Error("unknown frame type decoded")
	}
}
