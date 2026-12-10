// #255 ride-along for C.261 (fix-before-test inversion, the #229/#246
// pattern, disclosed): the ErrBadInput sentinel does not exist pre-fix, so
// the identity legs ride WITH the fix. The wire regression (input-shaped
// faults stay 400 with their detail) and the handler shape were pinned RED
// in internal/api/tlsclass255_test.go before any production edit. The
// internal-fault arm (500 + log) is unpinnable end-to-end — crypto/rand
// cannot fail on Linux (#236) — so the sentinel contract IS the pin.
package tlscert_test

import (
	"errors"
	"strings"
	"testing"

	"llm-relay/internal/tlscert"
)

func TestGenerateInputFaultsCarrySentinel(t *testing.T) {
	many := make([]string, tlscert.MaxHosts+1)
	for i := range many {
		many[i] = "h" + string(rune('a'+i%26)) + ".example.invalid"
	}
	for _, hosts := range [][]string{
		nil,
		{""}, // empty entries are skipped → lands on the zero-hosts arm
		{"not a valid name!"},
		many,
	} {
		_, err := tlscert.Generate(hosts)
		if err == nil {
			t.Fatalf("Generate(%v) succeeded, want an ErrBadInput-wrapped rejection (#255)", hosts)
		}
		if !errors.Is(err, tlscert.ErrBadInput) {
			t.Errorf("Generate(%v) = %v, want the ErrBadInput sentinel (#255)", hosts, err)
		}
		// The wrap preserves the rendered text: the classic "tlscert:"
		// prefix survives, so the 400 body is byte-identical to the
		// pre-sentinel era.
		if !strings.HasPrefix(err.Error(), "tlscert: ") {
			t.Errorf("wrapped rejection lost the classic prefix: %q (#255)", err.Error())
		}
	}
}

func TestGenerateValidHostsNotFlaggedBadInput(t *testing.T) {
	// Control: a good request carries no sentinel — the classification never
	// fires on the happy path.
	cert, err := tlscert.Generate([]string{"relay.example.invalid"})
	if err != nil {
		t.Fatalf("valid hosts must generate: %v", err)
	}
	if cert.Fingerprint == "" || len(cert.SANs) != 1 {
		t.Errorf("unexpected cert shape: %+v", cert)
	}
}
