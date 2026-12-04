// The stored raw /v1/models entry (#132): the exact JSON an engine replied
// for one model's catalog row, kept so the drawer's "Report wrong detection"
// modal can show what the engine actually said — the bytes the #129 detector
// crawled — even after that engine is reconfigured or unreachable.
//
// Two rules hold this together, and both live HERE rather than in a caller:
//
//  1. BOUNDED. One entry per model row, overwritten by every probe that sees
//     the model, capped at MaxRawEntryBytes with a visible marker. A chatty
//     or hostile engine cannot grow the DB through this column, and a cut
//     never fails the probe that found it.
//  2. NOT A CATALOG VALUE. Nothing routes, serves or meters from it, and the
//     PATCH door never writes it — an admin editing prices or modalities
//     keeps the evidence of what the engine last said. It is a diagnostic
//     cache, in the same class as backends.last_probe_at, not a field.
package store

import (
	"bytes"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxRawEntryBytes caps the stored copy of one engine entry. Real /v1/models
// entries are a few hundred bytes; 8 KiB is generous headroom for an engine
// that ships a long model card inline, and small enough that a catalog of
// thousands of rows still costs single-digit megabytes at worst.
const MaxRawEntryBytes = 8 << 10

// rawEntryTruncationTag is the STABLE detection key inside the stored marker
// (#136). Detection must never hinge on the marker's full display text: that
// text quotes MaxRawEntryBytes, and a future edit — rewording the sentence
// or raising the cap (a deliberately permitted change, see
// TestMaxRawEntryBytesIsPinned) — would otherwise silently make every
// already-stored truncated row report truncated:false, and the modal would
// pretty-print a value the docs state is not valid JSON.
const rawEntryTruncationTag = "[truncated:"

// RawEntryTruncatedMarker replaces everything past the cap. It is part of the
// stored text on purpose: whoever reads the entry (the modal, a pasted bug
// report) sees that they are holding a prefix, not the engine's whole answer
// — and a truncated entry is not valid JSON, so the modal must not pretend it
// is. A var, not a const: it quotes the cap, and the number cannot drift from
// the constant that enforces it. Detection reads only rawEntryTruncationTag,
// never this text. "at most" (#136): the stored prefix is the cap MINUS the
// marker, so the whole stored copy is at most MaxRawEntryBytes — "its first
// N bytes" overstated by the marker's own length, in a string that ends up
// pasted into bug reports.
var RawEntryTruncatedMarker = fmt.Sprintf(
	"\n…%s the engine entry exceeded %d bytes; the stored copy is at most %d bytes]",
	rawEntryTruncationTag, MaxRawEntryBytes, MaxRawEntryBytes)

// BoundRawEntry turns one engine entry into the string to store: verbatim
// when it fits, a marked prefix when it does not. The returned string is
// never LONGER than MaxRawEntryBytes (the marker is paid for out of the cap),
// and a whitespace-only entry stores as "" = nothing stored (NULL), so a
// probe that saw no body cannot overwrite a good stored entry with junk.
//
// The cut lands on a rune boundary: a raw entry is JSON that may carry
// non-ASCII (a model card with names in it), and a torn UTF-8 sequence would
// be a second, subtler corruption on top of the truncation.
func BoundRawEntry(raw []byte) (stored string, truncated bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false
	}
	if len(raw) <= MaxRawEntryBytes {
		return string(raw), false
	}
	marker := len(RawEntryTruncatedMarker)
	if marker > MaxRawEntryBytes {
		// Unreachable with the shipped marker; belt so a future edit cannot
		// make the "bounded" claim false.
		return "", true
	}
	cut := MaxRawEntryBytes - marker
	// Walk back off a split rune: a raw entry is JSON that may carry non-ASCII
	// (a model card with names in it), and a torn UTF-8 sequence would be a
	// second, subtler corruption on top of the truncation.
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	return string(raw[:cut]) + RawEntryTruncatedMarker, true
}

// SetModelRawEntries persists the entries one probe saw, keyed by catalog row
// id, in ONE transaction: a probe either refreshes all of its evidence or
// none of it. Rows the probe did not see keep their previous entry (the
// engine may have stopped listing them — that is not evidence of nothing).
// An entry that bounds to nothing is skipped rather than clearing the row.
// Returns how many UPDATEs were ISSUED (#136): an id the catalog lost
// between the probe and this write still counts — the number says what this
// call attempted, not what survived.
func SetModelRawEntries(db *sql.DB, entries map[int64][]byte) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	written := 0
	for id, raw := range entries {
		stored, _ := BoundRawEntry(raw)
		if stored == "" {
			continue
		}
		if _, err := tx.Exec(`UPDATE models SET raw_entry=? WHERE id=?`, stored, id); err != nil {
			return 0, err
		}
		written++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return written, nil
}

// RawEntryView is one model row's stored engine entry as the admin endpoint
// serves it: Stored distinguishes "nothing was ever captured" from a real
// (possibly empty-looking) body, Truncated tells the UI the JSON is a prefix
// so it renders as text instead of failing to pretty-print.
type RawEntryView struct {
	Stored    bool   `json:"stored"`
	Raw       string `json:"raw"`
	Truncated bool   `json:"truncated"`
}

// ModelRawEntry reads one row's stored entry. ErrNotFound when the row does
// not exist (the door maps it to 404); a NULL column is a clean
// Stored=false answer, not an error — most rows legitimately have none
// (created before #132, or materialized from a peer).
func ModelRawEntry(db *sql.DB, id int64) (RawEntryView, error) {
	var col sql.NullString
	if err := db.QueryRow(`SELECT raw_entry FROM models WHERE id=?`, id).Scan(&col); err != nil {
		if err == sql.ErrNoRows {
			return RawEntryView{}, ErrNotFound
		}
		return RawEntryView{}, err
	}
	if !col.Valid || col.String == "" {
		return RawEntryView{}, nil
	}
	return RawEntryView{
		Stored: true,
		Raw:    col.String,
		// #136: match the stable tag, not the full marker text (a stored row
		// truncated under an older marker wording still reads truncated),
		// and strings.Contains avoids copying the whole 8 KiB entry into a
		// byte slice just to compare a suffix.
		Truncated: strings.Contains(col.String, rawEntryTruncationTag),
	}, nil
}
