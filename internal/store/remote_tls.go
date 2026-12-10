package store

import (
	"context"
	"database/sql"
	"errors"
)

// RemoteTLS is the instance's self-signed TLS certificate row (single-row
// table; plan 2026-11-24-remote-tls-v1). The API layer decides what to
// expose: fingerprint/SANs/expiry are public-ish admin info, the key never
// leaves the server, and the cert PEM is offered only in the generate
// response (for optional install behind an external proxy).
type RemoteTLS struct {
	CertPEM     string `json:"-"`
	KeyPEM      string `json:"-"`
	Fingerprint string `json:"fingerprint"`
	SANs        string `json:"sans"` // comma-separated host list
	NotAfter    string `json:"not_after"`
	CreatedAt   string `json:"created_at"`
}

// RemoteTLSGetContext returns the current certificate row, ErrNotFound when
// the instance has not generated one (TLS listener then fails handshakes
// until a cert exists — or, in a proxied deployment, is simply not used).
// It takes a caller context (ocr round on #49): the TLS listener's certCache
// runs the load under a deadline so a pool-exhaustion wedge cannot park the
// single-flight leader forever. The context-free RemoteTLSGet wrapper was
// removed in #274 — zero production callers, and a bare-name read is exactly
// the trap this ticket closes.
func RemoteTLSGetContext(ctx context.Context, db *sql.DB) (*RemoteTLS, error) {
	var t RemoteTLS
	err := db.QueryRowContext(ctx, `SELECT cert_pem, key_pem, fingerprint, sans, not_after, created_at
		FROM remote_tls WHERE id=1`).
		Scan(&t.CertPEM, &t.KeyPEM, &t.Fingerprint, &t.SANs, &t.NotAfter, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// RemoteTLSPutContext replaces the certificate atomically (regenerate = one
// write: no window where the row is missing and handshakes would fail),
// under a caller context (#136): a bare db.Exec parks forever on conn
// acquisition from the 4-conn pool — the same wedge #49 was filed for, which
// the read side already guards against. The context-free RemoteTLSPut wrapper
// was removed in #274 (zero production callers).
func RemoteTLSPutContext(ctx context.Context, db *sql.DB, t *RemoteTLS) error {
	_, err := db.ExecContext(ctx, `INSERT INTO remote_tls (id, cert_pem, key_pem, fingerprint, sans, not_after, created_at)
		VALUES (1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET cert_pem=excluded.cert_pem, key_pem=excluded.key_pem,
			fingerprint=excluded.fingerprint, sans=excluded.sans,
			not_after=excluded.not_after, created_at=excluded.created_at`,
		t.CertPEM, t.KeyPEM, t.Fingerprint, t.SANs, t.NotAfter, t.CreatedAt)
	return err
}

// RemoteTLSDeleteContext removes the certificate under a caller context
// (#136). New handshakes fail until a new one is generated; live channels
// and established TLS sessions are unaffected — the listener's
// GetCertificate serves the row through a short-TTL cache, so the delete
// applies within that TTL (#40). The context-free RemoteTLSDelete wrapper
// was removed in #274 (zero production callers).
func RemoteTLSDeleteContext(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM remote_tls WHERE id=1`)
	return err
}
