// Internal test for the fed-leg row guard (scan2 #67): the bucket-axis cap
// bounds BUCKETS, not rows — all=1 with day buckets keeps the axis small
// while the row set itself is unbounded. The per-peer overlap sweep needs
// the rows in Go, so the guard must abort with the honest "too large"
// error while streaming, before memory runs away.
package store

import (
	"strings"
	"testing"
	"time"

	"llm-relay/internal/auth"
	"llm-relay/internal/db"
)

func TestFedPerfRowGuardAborts(t *testing.T) {
	d, err := db.Open(t.TempDir() + "/fedperf-guard.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(d); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	hash, _ := auth.HashPassword("pass1234")
	owner, err := CreateUser(d, "owner", "", hash, "user")
	if err != nil {
		t.Fatal(err)
	}
	peer, _, err := CreatePeer(d, "spoke-a", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Day buckets over a wide window: the axis stays tiny (well under
	// fedPerfMaxBuckets) while the row count is what the guard must catch.
	old := fedPerfMaxRows
	fedPerfMaxRows = 5
	defer func() { fedPerfMaxRows = old }()

	base := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		p := peer.ID
		ev := &UsageEvent{
			TS:       base.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
			Endpoint: "chat", LatencyMS: 10, Status: 200,
			FedDirection: "served", FedPeerID: &p,
		}
		if err := InsertUsage(d, ev); err != nil {
			t.Fatal(err)
		}
	}
	_, err = FedPerf(d, "2026-11-28T00:00:00Z", "2026-11-29T00:00:00Z", 1440)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("6 rows past a 5-row guard = %v, want the window-too-large error", err)
	}
}
