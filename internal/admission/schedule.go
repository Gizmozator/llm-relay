package admission

import (
	"fmt"
	"time"
)

// The daily fast-pass schedule is a single "HH:MM-HH:MM" window evaluated in
// server-local time (the container's TZ env — no per-model timezone in v1).
// An empty schedule is active all day; end < start wraps past midnight;
// start == end is the same 24-hour span (degenerate all-day, never empty).
// Weekday masks are deliberately out of scope (ticket #33).

// ParseSchedule validates the "HH:MM-HH:MM" shape and returns both bounds as
// minutes since local midnight. It is exported for the store's PATCH
// validation: a bad format must be a 400 at edit time, never a silently
// inert window at request time.
func ParseSchedule(s string) (start, end int, err error) {
	if len(s) != 11 || s[2] != ':' || s[5] != '-' || s[8] != ':' {
		return 0, 0, fmt.Errorf("fastpass_schedule must be HH:MM-HH:MM (got %q)", s)
	}
	digits := [4]int{}
	for i, pos := range [4]int{0, 3, 6, 9} {
		c1, c2 := s[pos]-'0', s[pos+1]-'0'
		if c1 > 9 || c2 > 9 {
			return 0, 0, fmt.Errorf("fastpass_schedule must be HH:MM-HH:MM (got %q)", s)
		}
		digits[i] = int(c1)*10 + int(c2)
	}
	if digits[0] > 23 || digits[2] > 23 {
		return 0, 0, fmt.Errorf("fastpass_schedule hour out of range (got %q)", s)
	}
	if digits[1] > 59 || digits[3] > 59 {
		return 0, 0, fmt.Errorf("fastpass_schedule minute out of range (got %q)", s)
	}
	return digits[0]*60 + digits[1], digits[2]*60 + digits[3], nil
}

// inSchedule reports whether now falls inside the schedule window. An
// unparseable schedule counts as OUT of schedule (fail closed: a garbage
// column value must never grant priority; the PATCH guard makes that state
// unreachable through the API).
func inSchedule(s string, now time.Time) bool {
	if s == "" {
		return true
	}
	start, end, err := ParseSchedule(s)
	if err != nil {
		return false
	}
	m := minutesOfDay(now)
	switch {
	case start == end: // 24-hour span
		return true
	case start < end:
		return m >= start && m < end
	default: // wraps past midnight
		return m >= start || m < end
	}
}

// scheduleEnd returns the next instant after now at which an in-schedule
// window flips off (the queue's one-shot timer wakes there to disarm the
// priority window: "schedule end disarms an armed window immediately").
// ok=false when now is outside the window or the window never ends
// (empty schedule, start == end) — those flips need no timer.
func scheduleEnd(s string, now time.Time) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	start, end, err := ParseSchedule(s)
	if err != nil || start == end {
		return time.Time{}, false
	}
	m := minutesOfDay(now)
	// Local midnight of now, built from the wall-clock fields (time.Truncate
	// is UTC-anchored and would land on the wrong day off-UTC).
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// The end is a WALL-CLOCK time, not midnight + an absolute duration:
	// across a DST fall-back Add slides the instant off the wall time
	// inSchedule compares against (NY 08:00-17:00 on a switch day: endT
	// lands on 16:00 EST while the window stays open until 17:00 wall),
	// and the mismatch arms a d=0 timer that re-fires for the whole
	// repeated hour — the pathology armTimerLocked already guards for the
	// tail deadline. Build both arms from the wall-clock fields instead.
	endT := time.Date(now.Year(), now.Month(), now.Day(), end/60, end%60, 0, 0, now.Location())
	// resolveEnd hands back the day's wall-clock end only if it is still
	// ahead of now, correcting both DST pathologies:
	//
	// Spring-forward GAP: when the end wall time does not exist on that day
	// (it falls inside the gap), time.Date resolves it with the post-gap
	// offset, landing the instant BEFORE the transition — the round trip
	// fails (NY 2026-03-08, "01:00-02:30": endT reads 01:30 EST, minutes
	// round-trip to 90 ≠ 150). Handing endT back fires the timer while
	// inSchedule still says "in window"; the re-evaluation then finds no
	// future end instant and the armed window would linger until the
	// IdleWindow tail. The window really closes at the transition itself
	// (the wall clock jumps past the end there: 01:59 EST → 03:00 EDT), so
	// binary-search the offset change in the 24 h after endT (bounded,
	// ~45 Zone calls, at worst twice a year). If no transition is found,
	// report no end timer — the IdleWindow tail re-evaluates within
	// minutes, a wrong deadline would not.
	//
	// Fall-back REPEAT: inside a fall-back's REPEATED hour the wall-clock
	// minutes say "in window" while time.Date has picked the FIRST
	// (pre-transition) occurrence, which is already past ("00:00-01:30" on
	// an America/New_York switch day, now = 01:15 EST — the second 01:15).
	// Handing back a past instant arms d=0 → immediate fire → timerFired
	// re-evaluates unchanged state → re-arm d=0: the spin armTimerLocked
	// already guards for the tail deadline. Step to the SECOND occurrence:
	// the location's UTC offset dropped across the transition, and an hour
	// past the first occurrence is already on the post-transition side
	// (every real fall-back is ≤ 1 h), so the offset delta names the gap
	// between the two occurrences of the same wall time. If even that is
	// past, say "no end timer" rather than hand back a past instant — the
	// caller's consider() skips zero times.
	resolveEnd := func(t time.Time) (time.Time, bool) {
		if minutesOfDay(t) != end { // spring-forward gap (see above)
			_, offLo := t.Zone()
			lo, hi := t, t.Add(24*time.Hour)
			if _, offHi := hi.Zone(); offHi == offLo {
				return time.Time{}, false // no transition to find
			}
			for hi.Sub(lo) > time.Second {
				mid := lo.Add(hi.Sub(lo) / 2)
				if _, off := mid.Zone(); off == offLo {
					lo = mid
				} else {
					hi = mid
				}
			}
			if hi.After(now) {
				return hi, true
			}
			return time.Time{}, false
		}
		if t.After(now) {
			return t, true
		}
		_, off1 := t.Zone()
		if _, off2 := t.Add(time.Hour).Zone(); off2 < off1 {
			t = t.Add(time.Duration(off1-off2) * time.Second)
		}
		if t.After(now) {
			return t, true
		}
		return time.Time{}, false
	}
	switch {
	case start < end:
		if m >= start && m < end {
			return resolveEnd(endT)
		}
		return time.Time{}, false
	default: // wraps: evening arm ends tomorrow, morning arm ends today
		if m >= start {
			tomorrow := day.AddDate(0, 0, 1)
			// Same wall-clock construction and the same DST corrections
			// as today's arm (#137).
			tomorrowEnd := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(),
				end/60, end%60, 0, 0, now.Location())
			return resolveEnd(tomorrowEnd)
		}
		if m < end {
			return resolveEnd(endT)
		}
		return time.Time{}, false
	}
}

func minutesOfDay(t time.Time) int {
	return t.Hour()*60 + t.Minute()
}
