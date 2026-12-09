// The ONE vocabulary for labelling a usage row's user (ticket #150).
//
// usage_log.user_id holds real `users.id` values AND deliberate NON-USER
// ledger identities — none of them a deletion, all of them previously rendered
// as "(deleted user)" wherever a usage row names its user:
//
//	 0        the spoke's own federation identity (internal/fed/serve.go)
//	-1        the Federation virtual account          (FedVirtualUserID)
//	≤ -2      one federation via one hub connection   (FedConnVirtualID)
//	≤ -1e9    a peering partner org                   (PeerLinkVirtualID)
//	≥ 1       a local account; its users row may be gone
//
// The fairness ledger has always named these (FedVirtualUser,
// FedConnVirtualUser, PeerLinkVirtualUser — see fedstats.go and peering.go);
// the Usage pages never learned the vocabulary. This file is where every view
// that labels a usage row's user gets the same answer, so one row cannot read
// "Federation" on the fairness page and "(deleted user)" on the Usage page.
//
// Labels are resolved in Go, not in SQL: the strings come from the same
// helpers the ledger folds with (no second copy of "Federation - " or
// "Peer: " to drift), and the hub/partner names are read the way the ledger
// reads them (HubConnectionNames, PeerLinkNames, same fallbacks).
package store

import (
	"context"
	"database/sql"
	"strings"
)

const (
	// SpokeFedUserID is the box-level identity a serving spoke meters its own
	// SERVED rows against (internal/fed/serve.go): this box answering the
	// federation, not any local account. Never a users row (users.id is
	// AUTOINCREMENT, ≥ 1), so 0 is free as a sentinel.
	SpokeFedUserID = int64(0)
	// SpokeFedUser is that identity's display name: what UserLabeler resolves
	// user_id 0 to, and what fed/serve.go stamps as the served row's username
	// (the pair with SpokeFedUserID is its only owner). The by-key column's
	// federation marker (keyGroupExpr{Admin,Scoped}) is a DIFFERENT column —
	// it reads the same word and adds its own ` · <peer>` decoration, but it
	// is its own SQL literal, not this constant, and so is the synthetic
	// federation KEY's name in fed/serve.go.
	SpokeFedUser = "federation"
	// DeletedUserLabel is reserved for exactly one case: a user_id ≥ 1 whose
	// users row is gone. A non-user identity must never fall into it.
	DeletedUserLabel = "(deleted user)"
)

// ReservedUserLabel reports whether a username would collide with one of the
// non-user identity labels above (#150). summarizeByUser folds same-label id
// buckets, so a live account named `federation` or `Peer: <x>` would merge
// into an identity row on the Usage page while the fairness ledger — which
// keys by id — kept them apart: the two pages would disagree again, which is
// the exact class this ticket closes. The labels are therefore refused at the
// username writers (api.validateUsername) instead of filtered at read, the
// rule #135 set for the audit actor namespace.
//
// The three fixed markers match exactly; the two families whose tail is
// operator-supplied (a hub's or a partner's name) are a PREFIX rule, because
// any "Federation - <x>" / "Peer: <x>" name could shadow a real identity —
// those names are not enumerable at signup time. Matching is exact-case for
// the same reason the fold is: labels are compared as strings.
//
// Residual reach, quantified and adjudicated document-only (#257): the rule
// gates every API username writer (signup, admin create, both rename
// paths), but NOT the env bootstrap — cmd/llm-relay/main.go deliberately
// does not mirror it (ADMIN_USERNAME is the operator's own word on an empty
// database, and refusing to boot would be the harsher failure than a Usage
// page that folds two buckets) — and accounts created before #150 shipped
// (v0.5.0) can still squat a reserved label. If one exists WITH usage rows,
// summarizeByUser folds its buckets into the identity row while the id-keyed
// fairness ledger keeps them apart: the two pages disagree, this ticket's
// closing class. No such row is known, and none is detectable from here.
// The repair needs no code: renaming the account through any validated
// writer re-folds every historical bucket at once, because labels resolve
// from the users table at READ time — which is why a defensive read-side
// fold or a data migration were rejected as disproportionate to a
// self-service, operator-owned state.
func ReservedUserLabel(name string) bool {
	switch {
	case name == SpokeFedUser, name == FedVirtualUser, name == DeletedUserLabel:
		return true
	case strings.HasPrefix(name, fedConnLabelPrefix), strings.HasPrefix(name, peerLabelPrefix):
		return true
	}
	return false
}

// UserLabeler turns a usage row's user_id into its display label.
//
// One labeler per query (it is not safe for concurrent use). The two name
// tables it needs are read lazily — on the first non-user id the query
// actually shows — so an all-local page view costs nothing extra over the
// plain username join it replaces.
//
// The ctx is the READ's own context (#187), stored because the lazy load can
// fire at any point in the row loop: those two name queries take a pooled
// connection like any other, and a reader who has gone away must not be
// holding one. A labeler therefore lives exactly as long as the read that
// built it — never longer, and never shared across requests.
type UserLabeler struct {
	ctx         context.Context
	db          *sql.DB
	connNames   map[int64]string
	linkNames   map[int64]string
	namesLoaded bool
}

// NewUserLabeler returns a labeler for queries against db. It does no I/O;
// see UserLabeler for when the name tables are read.
//
// Use this only where NO row cursor is open when Label runs (a one-off row, or
// a fold over an already-closed result set). A query that labels rows WHILE
// its own cursor is open must use NewCursorLabeler instead.
func NewUserLabeler(ctx context.Context, db *sql.DB) *UserLabeler {
	return &UserLabeler{ctx: ctx, db: db}
}

// NewCursorLabeler returns a labeler whose two name tables are ALREADY
// loaded, for a query whose rows are labelled while the row cursor is open.
//
// The lazy load in Label issues two queries on the same *sql.DB, and an open
// *sql.Rows holds its pooled connection for the whole loop — so loading from
// inside the loop is a hold-and-wait, not mere contention: with the
// 4-connection pool (internal/db/db.go), four concurrent views can each take
// a cursor and then all four block in loadNames waiting for a fifth
// connection that nobody will release, because each is still holding its own.
// The requests hang until the client hangs up. Warming before the cursor
// opens takes the extra connection while none is held.
//
// It costs two small reads of hub_connections / peering_links per query,
// which is why the lazy form still exists for callers with no cursor open.
func NewCursorLabeler(ctx context.Context, db *sql.DB) *UserLabeler {
	l := &UserLabeler{ctx: ctx, db: db}
	l.loadNames()
	return l
}

// Label resolves one usage_log.user_id. `username` is whatever the caller's
// LEFT JOIN on users produced ("" when there is no row) and is only consulted
// for a real account id.
func (l *UserLabeler) Label(userID int64, username string) string {
	switch {
	case userID > 0:
		// A local account: its name, or the deletion marker — and ONLY here.
		// This is the one case the LEFT JOIN miss may produce.
		if username == "" {
			return DeletedUserLabel
		}
		return username
	case userID == SpokeFedUserID:
		// This box serving the federation (a spoke's served rows).
		return SpokeFedUser
	case userID == FedVirtualUserID:
		// The plain Federation account — the remote side as seen from this
		// box with no per-connection split (the pre-#24 bucket the ledger
		// still folds). It is NOT a hub connection, so it must be answered
		// before the band below (FedConnVirtualConnID(-1) would name a
		// connection 0 that never existed).
		return FedVirtualUser
	default:
		l.loadNames()
		if InPeerLinkBand(userID) {
			return PeerLinkVirtualUser(linkLabel(l.linkNames, PeerLinkVirtualLinkID(userID)))
		}
		return FedConnVirtualUser(connLabel(l.connNames, FedConnVirtualConnID(userID)))
	}
}

// loadNames reads the two small name tables once. A read failure only costs
// the decoration — the label falls back to the id-shaped "hub N"/"link N",
// the same rule GetHubFedName follows (a label must never fail a query). A
// cancelled ctx is the same kind of non-event: the read that built this
// labeler is already going away, and the decoration is not what it was
// waiting for (#187).
func (l *UserLabeler) loadNames() {
	if l.namesLoaded {
		return
	}
	l.namesLoaded = true
	if m, err := HubConnectionNames(l.ctx, l.db); err == nil {
		l.connNames = m
	}
	if m, err := PeerLinkNames(l.ctx, l.db); err == nil {
		l.linkNames = m
	}
}

// UserLabel is the one-off form of UserLabeler.Label for a caller with a
// single row to label. A query over many rows must build one labeler instead
// so the name tables are read once.
func UserLabel(ctx context.Context, db *sql.DB, userID int64, username string) string {
	return NewUserLabeler(ctx, db).Label(userID, username)
}
