// Fairness red-limit (ticket #26): consuming federation resources requires
// contributing. The admin sets how far a user may run "in the red" — net =
// served − consumed over a reset window, negative = red — before their /v1
// consumption is cut off (the proxy answers 429 + Retry-After). Serving and
// metering keep running: the ledger must keep recording so a user can climb
// out of the red by hosting, only consumption is blocked.
//
// The global limit + unit + reset window live in the settings table (the
// same idiom as the other federation settings); the per-user override is a
// nullable column on users (migration 0021, NULL = inherit; since #58 the
// negative sentinel in that column means exempt). Admins are
// exempt. The net itself is computed by FedUserTotals over the window — the
// exact fairness ledger the stats pages show, so the cutoff and the table
// can never disagree (hub and spoke alike: FedUserTotals is role-agnostic).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

// Settings keys for the red-limit block. All three are public config (not
// secrets): the admin pair echoes them back and audits every write.
const (
	SettingFedRedLimit  = "fed_red_limit"
	SettingFedRedUnit   = "fed_red_unit"
	SettingFedRedWindow = "fed_red_window"
)

// Units and reset windows. EUR means the configured display currency (the
// limit is compared against cost_total, i.e. micro-units of that currency);
// tokens means TOTAL tokens (prompt + completion — prompt already contains
// the cached and cache-write buckets, so in + out + cache is exactly this
// sum). Windows: rolling 7d/30d, UTC calendar week/month, or all-time.
const (
	FedRedUnitEUR    = "eur"
	FedRedUnitTokens = "tokens"

	FedRedWindow7D    = "7d"
	FedRedWindow30D   = "30d"
	FedRedWindowWeek  = "week"  // ISO week, Monday 00:00 UTC
	FedRedWindowMonth = "month" // calendar month, 1st 00:00 UTC
	FedRedWindowAll   = "all"   // the retained ledger, never resets
)

// FedRedOff is the sentinel limit meaning "off (unlimited)" — the default,
// and the value the UI writes to disable enforcement. Any limit ≥ 0 is
// active: it is the MAXIMUM red allowed, so net < −limit trips the cutoff
// (limit 0 = must never be net negative; limit 50 = up to 50 in the red).
// Since #58 it doubles as the per-user EXEMPT marker: users.fed_red_limit
// stores it to mean "this account is never cut off", which FedRedCheck
// honors for free — it already treats any negative effective limit as off.
const FedRedOff = -1.0

// fedRedLimitMax bounds a configured limit (both units). Above it a float
// EUR value would overflow the micro-unit int64 (1e12 × 1e6 = 1e18, still
// inside int64), and no honest token count needs more.
const fedRedLimitMax = 1e12

// FedRedAllSince is the all-time window's lower bound: lexicographically
// below every RFC3339 timestamp the ledger stores, so ">= since" matches
// every retained row without a special case in the queries. All-time means
// exactly the RETAINED ledger — rows purged by usage retention are gone
// and cannot count (the UI copy says so).
const FedRedAllSince = "0000-01-01T00:00:00Z"

// fedRedAllRetry is the fixed Retry-After for the all-time window: there is
// no reset to count down to, so a blocked user is pointed at a sane fixed
// interval (documented in the API contract). Climbing out is possible at
// any time by serving, so the value is an advisory poll interval, not a
// promise of release.
const fedRedAllRetry = 3600 * time.Second

// FedRedLimitConfig is the global red-limit block (GET/PUT payload).
type FedRedLimitConfig struct {
	Limit  float64 `json:"limit"`
	Unit   string  `json:"unit"`
	Window string  `json:"window"`
}

// ValidFedRedUnit / ValidFedRedWindow admit exactly the documented values.
func ValidFedRedUnit(u string) bool { return u == FedRedUnitEUR || u == FedRedUnitTokens }

func ValidFedRedWindow(w string) bool {
	switch w {
	case FedRedWindow7D, FedRedWindow30D, FedRedWindowWeek, FedRedWindowMonth, FedRedWindowAll:
		return true
	}
	return false
}

// validFedRedLimit: the off sentinel or a finite maximum red in range.
func validFedRedLimit(l float64) bool {
	if l == FedRedOff {
		return true
	}
	return !math.IsNaN(l) && !math.IsInf(l, 0) && l >= 0 && l <= fedRedLimitMax
}

// GetFedRedLimitConfig reads the block with the documented defaults: off,
// EUR, rolling 30 days. A stored value that cannot parse (hand-edited DB)
// falls back to its default rather than failing every proxy request that
// consults the limit — fail-open is the whole point of the off default.
//
// #136: ONE statement, one snapshot. The three keys are one logical block —
// PutFedRedLimitConfig writes them in a single tx precisely because a torn
// mix (new limit against the old unit) enforces the wrong thing — so the
// read may not be three implicit transactions either: a PUT committing
// between separate GetSetting calls could serve exactly the torn block the
// write side refuses to create.
//
// #292: ctx-first like every federation read since #187, and the callers
// split by who waits. The admin handlers pass the request ctx: a config
// SELECT loses nothing to cancellation (no ledger row, no credit leg —
// #239's harm judgment does not transfer), so a hung-up admin fails fast
// instead of parking a pooled connection. The proxy's settings flight
// passes its RUNNER'S deadline-bound context, never a waiter's: every
// concurrent caller shares the one published entry, so a disconnected
// reader must not be able to fail the read for the others — #187's reason
// for keeping the verdict off the request path, and FedRedCheck's contract
// for the ledger walk, both stand here unchanged.
func GetFedRedLimitConfig(ctx context.Context, db *sql.DB) (FedRedLimitConfig, error) {
	out := FedRedLimitConfig{Limit: FedRedOff, Unit: FedRedUnitEUR, Window: FedRedWindow30D}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN (?, ?, ?)`,
		SettingFedRedLimit, SettingFedRedUnit, SettingFedRedWindow)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return out, err
		}
		switch k {
		case SettingFedRedLimit:
			if f, perr := strconv.ParseFloat(v, 64); perr == nil && validFedRedLimit(f) {
				out.Limit = f
			}
		case SettingFedRedUnit:
			if ValidFedRedUnit(v) {
				out.Unit = v
			}
		case SettingFedRedWindow:
			if ValidFedRedWindow(v) {
				out.Window = v
			}
		}
	}
	return out, rows.Err()
}

// PutFedRedLimitConfig validates and persists the whole block (PUT = full
// replacement, same convention as the federation settings pair). One tx:
// the three keys are one logical block — a torn write (new limit against
// the old unit) would enforce the wrong unit until the next save, so the
// same inlined-UPSERT rule as PutFederationSettings applies.
func PutFedRedLimitConfig(db *sql.DB, in FedRedLimitConfig) error {
	if !validFedRedLimit(in.Limit) {
		return fmt.Errorf("%w: red limit must be -1 (off) or 0..%.0f", ErrFedConfig, fedRedLimitMax)
	}
	if !ValidFedRedUnit(in.Unit) {
		return fmt.Errorf("%w: red limit unit must be eur or tokens", ErrFedConfig)
	}
	if !ValidFedRedWindow(in.Window) {
		return fmt.Errorf("%w: red limit window must be 7d, 30d, week, month or all", ErrFedConfig)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	keys := map[string]string{
		SettingFedRedLimit:  strconv.FormatFloat(in.Limit, 'g', -1, 64),
		SettingFedRedUnit:   in.Unit,
		SettingFedRedWindow: in.Window,
	}
	for k, v := range keys {
		if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FedRedWindowBounds resolves a reset window against now (UTC): the
// [since, until) ledger bounds the fairness query takes (until "" = open)
// plus the duration until the next reset — the Retry-After a cut-off user
// is handed. Rolling windows have no fixed reset instant, so their reset is
// one full window length: while blocked the user consumes nothing new, so
// after a full length every row that made them red has aged out of the
// window and the cutoff is guaranteed to lift (serving only helps).
// Calendar windows reset at their UTC boundary; all-time never resets and
// gets the fixed advisory interval.
func FedRedWindowBounds(window string, now time.Time) (since, until string, reset time.Duration) {
	now = now.UTC()
	switch window {
	case FedRedWindow7D:
		return now.Add(-7 * 24 * time.Hour).Format(time.RFC3339), "", 7 * 24 * time.Hour
	case FedRedWindow30D:
		return now.Add(-30 * 24 * time.Hour).Format(time.RFC3339), "", 30 * 24 * time.Hour
	case FedRedWindowWeek:
		start := isoWeekStart(now)
		end := start.AddDate(0, 0, 7)
		return start.Format(time.RFC3339), end.Format(time.RFC3339), end.Sub(now)
	case FedRedWindowMonth:
		start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 1, 0)
		return start.Format(time.RFC3339), end.Format(time.RFC3339), end.Sub(now)
	default: // FedRedWindowAll (validated at write; anything else behaves as all)
		return FedRedAllSince, "", fedRedAllRetry
	}
}

// isoWeekStart returns Monday 00:00 UTC of the ISO week containing t: the
// ISO weekday (Mon=1..Sun=7) says how many days back from t's date the
// Monday sits.
func isoWeekStart(t time.Time) time.Time {
	t = t.UTC()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	wd := int(day.Weekday())
	if wd == 0 {
		wd = 7 // Sunday is the 7th ISO weekday
	}
	return day.AddDate(0, 0, -(wd - 1))
}

func isoWeek1Monday(year int) time.Time {
	jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	wd := int(jan4.Weekday())
	if wd == 0 {
		wd = 7
	}
	return jan4.AddDate(0, 0, -(wd - 1))
}

// isoWeekRe matches the stats API's week parameter form: "YYYY-Www".
var isoWeekRe = regexp.MustCompile(`^(\d{4})-W(\d{2})$`)

// ISOWeekStart parses "YYYY-Www" (ISO 8601) into Monday 00:00 UTC of that
// week. A week number the year does not have (e.g. 2026-W53) is rejected by
// round-tripping the computed Monday's own ISO week.
func ISOWeekStart(s string) (time.Time, error) {
	m := isoWeekRe.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, errors.New("week must be YYYY-Www")
	}
	year, _ := strconv.Atoi(m[1])
	week, _ := strconv.Atoi(m[2])
	if year < 1 || year > 9999 || week < 1 || week > 53 {
		return time.Time{}, errors.New("week out of range")
	}
	mon := isoWeek1Monday(year).AddDate(0, 0, (week-1)*7)
	if y, w := mon.ISOWeek(); y != year || w != week {
		return time.Time{}, errors.New("week does not exist in that year")
	}
	return mon, nil
}

// FedRedCheck answers whether userID is over the red limit right now, and
// what Retry-After to hand them when they are. The effective limit is the
// user's override when set (≥ 0 = explicit limit; the negative exempt
// sentinel = never cut off, #58), else the global limit; a negative
// effective limit (the off sentinel) disables the check. Admins are exempt.
// The net is folded from FedUserTotals scoped to the user — the same
// double-entry ledger the fairness pages render, on a hub and on a spoke
// alike.
//
// ctx bounds every query in this call (#204, converting #187's contract to
// the red path). The caller is the proxy's red gate, and the ctx it passes
// is the SINGLEFLIGHT RUNNER'S OWN deadline-bound context — one per flight,
// shared by every waiter reading the published verdict, and deliberately
// NOT any waiter's request ctx: a disconnected browser must not fail the
// check for the others (#187's reason for keeping this off the request
// path stands). What #204 adds is that the runner's ctx carries a deadline
// (redStoreTimeout): when it expires the queued-or-running query stops and
// its pooled connection goes back to the pool, instead of an abandoned
// goroutine holding one of the four until the store happens to finish.
// Do not add callers that pass a per-request ctx here, and do not pass
// context.Background() — an undeadlined ctx re-opens the abandonment.
func FedRedCheck(ctx context.Context, db *sql.DB, cfg FedRedLimitConfig, userID int64, now time.Time) (blocked bool, retry time.Duration, err error) {
	var role string
	var lim sql.NullFloat64
	err = db.QueryRowContext(ctx, `SELECT role, fed_red_limit FROM users WHERE id=?`, userID).Scan(&role, &lim)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, ErrNotFound
	}
	if err != nil {
		return false, 0, err
	}
	if role == "admin" {
		return false, 0, nil
	}
	limit := cfg.Limit
	if lim.Valid {
		limit = lim.Float64
	}
	if limit < 0 {
		return false, 0, nil // off (global off and no override)
	}
	since, until, retry := FedRedWindowBounds(cfg.Window, now)
	// #187 made this the ONE production caller of FedUserTotals that had no
	// request to hang a ctx on, and #204 gave it the runner's deadline
	// instead: the ctx below is the singleflight flight's own
	// context.WithTimeout, so the whole ledger walk — every pass inside
	// FedUserTotals — stops when the flight's deadline expires and the
	// pooled connections go back. See the function comment for why it is
	// not a waiter's ctx and must never become one.
	totals, err := FedUserTotals(ctx, db, since, until, userID)
	if err != nil {
		return false, 0, err
	}
	var served, consumed FedCounts
	for _, t := range totals {
		if t.UserID == userID {
			served, consumed = t.Served, t.Consumed
			break
		}
	}
	if cfg.Unit == FedRedUnitTokens {
		// TOTAL tokens: prompt (which already contains the cached and
		// cache-write buckets) + completion, per side.
		net := float64(served.Prompt+served.Completion) - float64(consumed.Prompt+consumed.Completion)
		return net < -limit, retry, nil
	}
	netMicro := served.CostMicro - consumed.CostMicro
	return float64(netMicro) < -limit*1e6, retry, nil
}
