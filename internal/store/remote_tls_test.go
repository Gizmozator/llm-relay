package store_test

import (
	"context"
	"testing"

	"llm-relay/internal/store"
	"llm-relay/internal/testfixture"
)

func TestRemoteTLSSingleRowLifecycle(t *testing.T) {
	d := testfixture.Migrated(t, "tls.db")

	if _, err := store.RemoteTLSGetContext(context.Background(), d); err != store.ErrNotFound {
		t.Fatalf("empty table = %v, want ErrNotFound", err)
	}

	put := func(fp, sans string) {
		if err := store.RemoteTLSPutContext(context.Background(), d, &store.RemoteTLS{
			CertPEM: "CERT-" + fp, KeyPEM: "KEY-" + fp, Fingerprint: fp,
			SANs: sans, NotAfter: "2036-01-01T00:00:00Z", CreatedAt: "2026-01-01T00:00:00Z",
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("sha256:aa", "relay.example.fi")
	got, err := store.RemoteTLSGetContext(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.Fingerprint != "sha256:aa" || got.SANs != "relay.example.fi" || got.CertPEM != "CERT-sha256:aa" {
		t.Fatalf("round-trip = %+v", got)
	}

	// Regenerate replaces the single row (never a second one).
	put("sha256:bb", "10.0.0.5")
	got, err = store.RemoteTLSGetContext(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.Fingerprint != "sha256:bb" {
		t.Fatalf("after replace = %+v", got)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM remote_tls`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("row count = %d (err %v), want 1", n, err)
	}

	if err := store.RemoteTLSDeleteContext(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoteTLSGetContext(context.Background(), d); err != store.ErrNotFound {
		t.Fatalf("after delete = %v, want ErrNotFound", err)
	}
	// Delete on an empty table is not an error.
	if err := store.RemoteTLSDeleteContext(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}
