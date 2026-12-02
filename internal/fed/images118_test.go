// #118 (amended): a peer-forwarded image request is refused over the live
// federation channel — even though the receiving relay's own mux now
// routes /v1/images/generations locally (the both-sides-new case). The
// local (non-fed) image call on the same relay must keep working: the
// refusal is the tunnel gate, not a missing route.
package fed_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/fed"
)

func TestFedImageGenerationRefusedOnTunnel(t *testing.T) {
	hub, spoke, peer := federationUp(t)

	// Local control: the spoke's own mux serves the image route (its
	// engine answers) — so the refusal below can only come from the fed
	// gate, and local image generation on a federation relay is unaffected.
	body := `{"model":"alpha","prompt":"a red fox"}`
	req, _ := http.NewRequest("POST", spoke.srv.URL+"/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+spoke.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := spoke.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(out), "b64_json") {
		t.Fatalf("local image call on the spoke = %d %s, want 200 with data", resp.StatusCode, out)
	}

	// Tunnel: the hub injects a raw Req frame for the image path at the
	// spoke (the shape of a compromised hub naming whatever it likes).
	// The spoke's mux WOULD serve it — the fed gate must refuse first.
	id := fmt.Sprintf("img-%d", time.Now().UnixNano())
	ch, release, err := hub.mgr.Hub().OpenRequest(peer.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := hub.mgr.Send(peer.ID, &fed.Req{T: fed.TReq, ID: id, Method: "POST",
		Path: "/v1/images/generations", Body: []byte(body)}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(fedWaitTimeout)
	for {
		select {
		case f := <-ch:
			switch fr := f.(type) {
			case *fed.ResEnd:
				if fr.Error != "path not served over the federation" {
					t.Fatalf("image Req frame: ResEnd error = %q, want the path refusal", fr.Error)
				}
				return
			case *fed.Res, *fed.ResBody:
				t.Fatalf("image Req frame was SERVED over the tunnel (%T) — the fed gate must refuse", f)
			}
		case <-deadline:
			t.Fatal("timeout waiting for the tunnel refusal")
		}
	}
}
