// Scan-3 hardening round (ticket #138), Conn send lanes: SendTimeout must
// honour its documented ctrl-lane routing for Pong, not just Ping.
package fed

import (
	"io"
	"log"
	"testing"
	"time"
)

// [scan-3 low] SendTimeout's doc promises Send's ctrl-lane routing, but
// only Ping was upgraded: a Pong passed to SendTimeout queued on the bulk
// lane, head-of-line-blocked behind a full out queue — the exact failure
// the ctrl lane exists to eliminate — and was then dropped with a spurious
// send error. Pong must ride ctrl, and a full ctrl lane must drop (not
// stall) exactly like Send.
func TestSendTimeoutPongUsesCtrlLane(t *testing.T) {
	c := &Conn{out: make(chan rawFrame, 1), ctrl: make(chan rawFrame, 4),
		closed: make(chan struct{}), opts: Options{Log: log.New(io.Discard, "", 0)}}
	c.out <- rawFrame{} // data lane full, never drained (no writer exists)
	start := time.Now()
	if err := c.SendTimeout(&Pong{T: TPong}, 50*time.Millisecond); err != nil {
		t.Fatalf("pong send failed on a wedged data lane: %v", err)
	}
	if el := time.Since(start); el > 40*time.Millisecond {
		t.Fatalf("pong waited %v — it queued on the bulk lane, not ctrl", el)
	}
	select {
	case <-c.ctrl:
	default:
		t.Fatal("pong did not land on the ctrl lane")
	}
	// ctrl full too: drop with a log, return nil — never stall the
	// caller (Send's policy, mirrored).
	for i := 0; i < cap(c.ctrl); i++ {
		c.ctrl <- rawFrame{}
	}
	if err := c.SendTimeout(&Pong{T: TPong}, 50*time.Millisecond); err != nil {
		t.Fatalf("pong on a full ctrl lane: %v, want a silent drop", err)
	}
}
