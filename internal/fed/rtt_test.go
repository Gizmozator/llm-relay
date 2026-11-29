// End-to-end pong RTT measurement (ticket #54): two Conns over a real WS
// pair — A pings on its short-interval pinger, B's read pump auto-pongs,
// A's read pump matches each pong to its ping and reports the round trip
// through the Options.RTT hook. This is the exact path the hub uses for
// link latency (zero extra traffic: the pinger already runs in production).
package fed_test

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	"llm-relay/internal/fed"
)

func TestPongRTTOverLiveChannel(t *testing.T) {
	srvWS, cliWS := livePair(t)
	logg := log.New(io.Discard, "", 0)

	samples := make(chan time.Duration, 16)
	a := fed.NewConn(srvWS, fed.Options{
		PingInterval: 30 * time.Millisecond,
		PongTimeout:  5 * time.Second,
		Log:          logg,
		RTT:          func(d time.Duration) { samples <- d },
	})
	// B never pings (interval effectively off) — every pong A sees answers
	// one of A's own pings.
	b := fed.NewConn(cliWS, fed.Options{
		PingInterval: time.Hour,
		PongTimeout:  5 * time.Second,
		Log:          logg,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Serve(ctx)
	go b.Serve(ctx)
	defer a.Close(1000, "done")

	// Two samples prove the ping→pong loop and the FIFO both work.
	for i := 0; i < 2; i++ {
		select {
		case d := <-samples:
			if d <= 0 {
				t.Fatalf("sample %d: RTT %v, want > 0", i, d)
			}
			if d > 5*time.Second {
				t.Fatalf("sample %d: RTT %v implausibly large", i, d)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("sample %d: no pong RTT recorded within 5s", i)
		}
	}
}

// A Conn without the RTT hook must stay byte-for-byte inert on the pong
// path (the remote-backend registry reuses Options and never records).
func TestPongWithoutHookIsInert(t *testing.T) {
	srvWS, cliWS := livePair(t)
	logg := log.New(io.Discard, "", 0)
	a := fed.NewConn(srvWS, fed.Options{PingInterval: 30 * time.Millisecond, PongTimeout: 5 * time.Second, Log: logg})
	b := fed.NewConn(cliWS, fed.Options{PingInterval: time.Hour, PongTimeout: 5 * time.Second, Log: logg})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Serve(ctx)
	go b.Serve(ctx)
	defer a.Close(1000, "done")
	// The channel must stay alive (pongs flowing, no hook to call): give it
	// several ping intervals, then confirm neither side died.
	select {
	case <-a.Done():
		t.Fatal("hub-side channel died with no RTT hook installed")
	case <-b.Done():
		t.Fatal("peer-side channel died with no RTT hook installed")
	case <-time.After(300 * time.Millisecond):
		// still alive after ~10 ping intervals
	}
}
