// #227 C.51: validateHubDial checked u.Host != "" — but url.Parse("https://:443")
// yields Host=":443" (non-empty) while Hostname() is "": a host-less URL passed
// validation and the dialer would have been pointed at nothing. peering.go's
// twin check already carries the Hostname() rule; hubconns must match it.
package store_test

import (
	"errors"
	"testing"

	"llm-relay/internal/store"
)

func TestHubDialRejectsHostlessURL(t *testing.T) {
	d := migratedDB(t)
	for i, raw := range []string{"https://:443", "https://:8080/v1/chat"} {
		label := []string{"hostless-a", "hostless-b"}[i]
		if _, err := store.CreateHubConnection(d, label, raw, "fed-a", "", true); !errors.Is(err, store.ErrFedConfig) {
			t.Fatalf("host-less hub_url %q = %v, want ErrFedConfig", raw, err)
		}
	}
	// The re-point door enforces the same rule (same validator).
	ok, err := store.CreateHubConnection(d, "anchor", "https://hub.example.fi", "fed-a", "", true)
	if err != nil {
		t.Fatalf("control create refused: %v", err)
	}
	hUrl := "https://:443"
	if _, err := store.UpdateHubConnection(d, ok.ID, store.HubConnectionPatch{HubURL: &hUrl}); !errors.Is(err, store.ErrFedConfig) {
		t.Fatalf("host-less re-point = %v, want ErrFedConfig", err)
	}
	// Controls: honest shapes still pass, including an IPv6 literal.
	if _, err := store.CreateHubConnection(d, "ok6", "https://[::1]:8443/", "tok", "", true); err != nil {
		t.Fatalf("https hub_url with IPv6 host refused: %v", err)
	}
}
