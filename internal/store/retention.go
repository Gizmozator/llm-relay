// Usage data retention (plan 2026-11-25-usage-retention-v1). usage_log is
// the only table this setting caps; the operator can bound it with a
// retention setting (0 = keep forever, the default: upgrading must never
// delete history silently). The purge deletes in small batches, each its
// own short transaction — one big DELETE would hold the SQLite write lock
// for seconds and starve the small connection pool (the 504 lesson from
// the fed-stats query), which is exactly what batching avoids.
//
// Deliberate unbounded sibling (#136, decision recorded #186): audit_log is
// append-only too — inserts only, and no prune path BY DESIGN: the log is
// the tamper-evidence trail, so a delete path is precisely what must never
// exist, and pruning the compliance trail to reclaim disk would defeat the
// property it exists for. This setting bounds usage_log alone; an operator
// reading "retention" as the whole-database cap would be wrong.
package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// SettingUsageRetentionDays is the settings key holding the retention
// window in days: "0" (or absent) keeps rows forever.
const SettingUsageRetentionDays = "usage_retention_days"

// Retention bounds accepted from the API: 0 = forever; otherwise at least
// a month (shorter windows would eat the stats pages' own history) and at
// most ten years (a day count that big is a typo, not a policy).
const (
	RetentionForever = 0
	retentionMinDays = 30
	retentionMaxDays = 3650
)

// purgeBatch is the rows-per-DELETE batch. Small enough that each
// statement stays milliseconds even on weak hardware, large enough that a
// big backlog drains in seconds.
const purgeBatch = 1000

// RetentionPassBatches caps one startup/daily drain pass (scan2 #73):
// an uncapped drain of a multi-million-row backlog is thousands of
// back-to-back write transactions — it starves the single SQLite write
// lock from live traffic for as long as it runs. A capped pass leaves the
// remainder to the next daily loop (the `more` flag says so in the log);
// 1000 batches = 1 M rows per pass, far above any honest daily drift and
// far below a disaster backlog.
const RetentionPassBatches = 1000

// ValidRetentionDays reports whether days is an accepted retention value.
func ValidRetentionDays(days int) bool {
	return days == RetentionForever || (days >= retentionMinDays && days <= retentionMaxDays)
}

// RetentionDays reads the configured retention. Unset or unparseable
// values read as forever: a junk setting must never cause deletion.
// A parseable but out-of-range value is CLAMPED to the nearest valid
// bound (#40): SetRetentionDays only ever writes 0 or 30..3650, but an
// out-of-band UPDATE or a restored older DB can hold anything — and a
// stored "5" would otherwise purge 25 days of history the API never
// allowed deleting. Clamping keeps the read monotonic in the stored value
// and never deletes more than the closest API-representable setting
// would have (1..29 → 30). An OVERSIZED value is NOT clamped down (#136):
// 99999 days unambiguously means "keep essentially everything", and
// clamping it to 3650 would DELETE up to a decade of history the stored
// value asked to keep — the one clamp direction that can destroy history,
// so oversized values read as forever, the same "a junk setting must never
// cause deletion" rule that maps unparseable and negative values there.
func RetentionDays(db *sql.DB) (int, error) {
	v, err := GetSetting(db, SettingUsageRetentionDays)
	if errors.Is(err, ErrNotFound) {
		return RetentionForever, nil
	}
	if err != nil {
		return 0, err
	}
	d, perr := strconv.Atoi(v)
	if perr != nil || d < 0 {
		return RetentionForever, nil
	}
	switch {
	case d == 0:
		return RetentionForever, nil
	case d < retentionMinDays:
		return retentionMinDays, nil
	case d > retentionMaxDays:
		// #136: forever, not the ceiling — see the doc above.
		return RetentionForever, nil
	default:
		return d, nil
	}
}

// SetRetentionDays stores the retention setting (validated).
func SetRetentionDays(db *sql.DB, days int) error {
	if !ValidRetentionDays(days) {
		return ErrInvalid
	}
	return SetSetting(db, SettingUsageRetentionDays, strconv.Itoa(days))
}

// RetentionCutoff returns the exclusive upper bound for deletion ("":
// nothing may be deleted) — rows strictly older than now-minus-days are
// purged, so a row stamped exactly at the cutoff survives. days <= 0
// means forever. ts is UTC RFC3339 text, so the comparison is
// lexicographic and exact.
func RetentionCutoff(now time.Time, days int) string {
	if days <= RetentionForever {
		return ""
	}
	return now.UTC().AddDate(0, 0, -days).Format(time.RFC3339)
}

// PurgeOldUsage deletes usage rows with ts < cutoff in batches of
// purgeBatch rows, each DELETE its own transaction. maxBatches caps the
// work per call (0 = drain everything). It reports the rows deleted and
// whether the cutoff still matches rows (more == the next pass has work
// left). An empty cutoff deletes nothing. ctx cancels BETWEEN batches
// (scan2 #73): a wedged shutdown must not sit through a full drain, and
// each DELETE itself stays bounded by the SQLite busy timeout.
func PurgeOldUsage(ctx context.Context, db *sql.DB, cutoff string, maxBatches int) (deleted int64, more bool, err error) {
	if cutoff == "" {
		return 0, false, nil
	}
	for batch := 0; maxBatches == 0 || batch < maxBatches; batch++ {
		if err := ctx.Err(); err != nil {
			return deleted, true, err
		}
		res, err := db.ExecContext(ctx, `DELETE FROM usage_log WHERE id IN
			(SELECT id FROM usage_log WHERE ts < ? LIMIT ?)`, cutoff, purgeBatch)
		if err != nil {
			return deleted, true, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, true, err
		}
		deleted += n
		if n < purgeBatch {
			return deleted, false, nil
		}
	}
	// Batch budget spent on a full batch: there may well be more.
	return deleted, true, nil
}

// PurgeByRetention reads the retention setting and purges accordingly;
// the whole enforcement point, shared by the daily loop and the settings
// PUT. Returns rows deleted (0 when retention is forever).
func PurgeByRetention(ctx context.Context, db *sql.DB, maxBatches int) (int64, bool, error) {
	days, err := RetentionDays(db)
	if err != nil {
		return 0, false, err
	}
	return PurgeOldUsage(ctx, db, RetentionCutoff(time.Now(), days), maxBatches)
}
