// scan2 #19: the SSRF DNS check must run under the request ctx — the bare
// net.LookupIP had no deadline, so a hung resolver parked the admin write
// indefinitely. A canceled ctx must abort the lookup path at once.
package api

import (
	"context"
	"testing"
)

func TestCheckUserBackendURLHonorsCtx(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A hostname (not an IP literal) forces the resolver path; the canceled
	// ctx must surface as the honest "does not resolve" refusal, fast.
	if err := checkUserBackendURL(ctx, "http://relay-check.invalid:8080"); err == nil {
		t.Fatal("canceled ctx must abort the DNS check, not hang or pass unchecked")
	}
	// The IP-literal path never touches the resolver: unchanged behaviour.
	if err := checkUserBackendURL(ctx, "http://169.254.169.254/latest/meta-data"); err == nil {
		t.Error("metadata IP must stay blocked regardless of ctx")
	}
}
