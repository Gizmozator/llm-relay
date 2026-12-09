// #227 C.112: checkUserBackendURL validated Hostname() only, so a
// user:pass@host base_url rode through the SSRF gate and persisted verbatim
// — the credential then echoed into the admin views and the audit trail.
// The loopback literal keeps the pin offline-deterministic (the IP path
// never touches the resolver).
package api

import (
	"context"
	"strings"
	"testing"
)

func TestCheckUserBackendURLRejectsUserinfo(t *testing.T) {
	err := checkUserBackendURL(context.Background(), "http://probeuser:probeSecret1@127.0.0.1:8080/v1")
	if err == nil {
		t.Fatal("userinfo base_url passed the check")
	}
	// The refusal must name the field, never echo the credential.
	if strings.Contains(err.Error(), "probeuser") || strings.Contains(err.Error(), "probeSecret1") {
		t.Fatalf("error echoes the credential: %v", err)
	}
}
