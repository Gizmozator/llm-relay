// Scan-3 store batch (#136), usage reads: a single malformed ts row must
// never 500 a grouped Usage query for every viewer.
package store_test

import (
	"context"
	"testing"
	"time"

	"llm-relay/internal/store"
)

func TestSummarizeUsageMalformedTsDayOffset(t *testing.T) {
	d := migratedDB(t)
	// A malformed ts is a shape the writers tolerate elsewhere (busyBuckets
	// skips such rows); strftime returns NULL for it, and a NULL bucket key
	// scanned into a string used to fail the ENTIRE query — for every viewer
	// whose browser sends a tz offset (the dashboard always sends one).
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: "not-a-timestamp", Endpoint: "chat", Prompt: 1, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertUsage(d, &store.UsageEvent{
		TS: time.Now().UTC().Format(time.RFC3339), Endpoint: "chat", Prompt: 1, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	_, groups, _, err := store.SummarizeUsage(context.Background(), d,
		&store.UsageFilter{AllUsers: true, TZOffset: 120}, "day")
	if err != nil {
		t.Fatalf("malformed row failed the grouped query: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %v, want 2 (the malformed row buckets under its raw date prefix)", groups)
	}
}
