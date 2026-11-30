// #72 across the federation boundary: an oversized client X-Session-Id must
// never reach usage_log.session_id raw. Two boundaries are pinned here: the
// hub's own metering of the client header, and the fed SERVE path — a
// malicious or buggy hub can push any header at a spoke (an honest hub
// forwards X-Session-Id ON PURPOSE — affinity must survive the hop, see
// fed.StripRequestHeaders — so the bound is the spoke's own seam, never the
// sender's manners), and the spoke's serve path re-enters the same proxy
// handler that normalizes.
package fed_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"llm-relay/internal/fed"
)

func TestFedServedSessionIdBounded(t *testing.T) {
	hub, spoke, peer := federationUp(t)

	huge := strings.Repeat("s", 200_000)
	sum := sha256.Sum256([]byte(huge))
	want := "h:" + hex.EncodeToString(sum[:])

	// Hub-side metering: two chats with the same oversized header must both
	// collapse to the same digest on the hub's ledger (bounded + stable).
	for i := 0; i < 2; i++ {
		resp, body := hub.chat("alpha", huge)
		if resp.StatusCode != 200 {
			t.Fatalf("hub chat %d = %d %s", i, resp.StatusCode, body)
		}
	}

	// The serve boundary: inject a raw Req frame carrying the megabyte
	// header straight at the spoke (tunnelReq's shape, plus headers).
	id := fmt.Sprintf("huge-%d", time.Now().UnixNano())
	ch, release, err := hub.mgr.Hub().OpenRequest(peer.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	body := `{"model":"alpha","messages":[{"role":"user","content":"hello there friend"}]}`
	if err := hub.mgr.Send(peer.ID, &fed.Req{T: fed.TReq, ID: id, Method: "POST",
		Path: "/v1/chat/completions", Body: []byte(body),
		Headers: fed.Headers{{"X-Session-Id", huge}}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(fedWaitTimeout)
status:
	for {
		select {
		case f := <-ch:
			switch fr := f.(type) {
			case *fed.ResEnd:
				if fr.Error != "" {
					t.Fatalf("injected frame failed: %s", fr.Error)
				}
				break status
			}
		case <-deadline:
			t.Fatal("timeout waiting for injected frame response")
		}
	}

	// Neither ledger may hold a raw oversized id anywhere (the security
	// property), and the digest must be present on both sides: on the hub
	// (both chats collapsed to the SAME digest — stability; each chat
	// writes its consumed row plus the mirrored served row) and on the
	// spoke (the injected frame's served row). Reverting the
	// normalization lands the 200 KB header and fails every check below.
	checks := []struct {
		name   string
		db     *sql.DB
		digest int
	}{
		{"hub", hub.db, 2},
		{"spoke", spoke.db, 1},
	}
	for _, c := range checks {
		poll(t, c.name+": digest rows landed", func() bool {
			return countRows(c.db, `SELECT COUNT(*) FROM usage_log WHERE session_id=?`, want) >= c.digest
		})
		if n := countRows(c.db, `SELECT COUNT(*) FROM usage_log WHERE LENGTH(session_id) > 128`); n != 0 {
			t.Errorf("%s: %d usage rows carry an unbounded session_id", c.name, n)
		}
	}
}
