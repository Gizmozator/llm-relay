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
	endT := day.Add(time.Duration(end) * time.Minute)
	switch {
	case start < end:
		if m >= start && m < end {
			return endT, true
		}
		return time.Time{}, false
	default: // wraps: evening arm ends tomorrow, morning arm ends today
		if m >= start {
			return endT.AddDate(0, 0, 1), true
		}
		if m < end {
			return endT, true
		}
		return time.Time{}, false
	}
}

func minutesOfDay(t time.Time) int {
	return t.Hour()*60 + t.Minute()
}
