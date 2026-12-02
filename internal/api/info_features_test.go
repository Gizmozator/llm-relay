// /api/info gains `features` (#122): the feature enum advertised ALWAYS
// (the relay's identity, not a flag), additive — every pre-existing field
// keeps its exact shape, and the only new key is `features`.
package api_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

// Wired: the features the proxy table derived ride /api/info, and the old
// fields are byte-identical (same keys, same values — the payload is the
// pre-#122 shape plus exactly one new key).
func TestInfoFeaturesAdvertised(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	e.api.RelayURL = "https://relay.example.fi"
	e.api.DashboardURL = "https://dashboard.example.fi"
	e.api.Features = []string{"audio", "chat", "moderations"}
	tok := login(t, e)
	resp := e.do(t, http.MethodGet, "/api/info", "", tok)
	var info map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var feats []string
	if err := json.Unmarshal(info["features"], &feats); err != nil {
		t.Fatalf("features missing or not an array: %s", info["features"])
	}
	if !reflect.DeepEqual(feats, []string{"audio", "chat", "moderations"}) {
		t.Errorf("features = %v, want the wired sorted set", feats)
	}
	// Additive pin: the old fields keep their exact values, and the key
	// set is exactly the pre-#122 set plus "features" (no flag is on in
	// this env, so no other optional key may appear).
	want := map[string]string{
		"relay_url":     `"https://relay.example.fi"`,
		"dashboard_url": `"https://dashboard.example.fi"`,
		"currency":      `"EUR"`,
	}
	for k, v := range want {
		if string(info[k]) != v {
			t.Errorf("%s = %s, want %s (old field must not change)", k, info[k], v)
		}
	}
	if len(info) != len(want)+1 {
		t.Errorf("info keys = %d (%v), want exactly the 3 old fields + features", len(info), info)
	}
}

// Emitted ALWAYS: a Server built without the wiring (no proxy attached)
// answers the empty set — the key is present and an array, never null.
// Clients branch on absence = old relay; a wired relay never omits it.
func TestInfoFeaturesAlwaysPresent(t *testing.T) {
	e := newTestEnv(t, http.NotFoundHandler())
	// e.api.Features stays nil (struct-literal Server, not wired).
	tok := login(t, e)
	resp := e.do(t, http.MethodGet, "/api/info", "", tok)
	var info map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if string(info["features"]) != "[]" {
		t.Errorf("features = %s, want [] (always present, empty when unwired — never null)", info["features"])
	}
}
