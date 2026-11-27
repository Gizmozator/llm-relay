package admission

import (
	"testing"
	"time"
)

func at(h, m int) time.Time {
	return time.Date(2026, 11, 27, h, m, 0, 0, time.Local)
}

func TestParseSchedule(t *testing.T) {
	for _, tc := range []struct {
		in         string
		start, end int
		ok         bool
	}{
		{"08:00-17:00", 480, 1020, true},
		{"22:00-06:00", 1320, 360, true}, // wraps midnight
		{"00:00-00:00", 0, 0, true},      // degenerate all-day
		{"23:59-00:00", 1439, 0, true},
		{"", 0, 0, false},
		{"8:00-17:00", 0, 0, false}, // single digit
		{"08:0-17:00", 0, 0, false},
		{"08:0017:00", 0, 0, false},  // missing dash
		{"24:00-01:00", 0, 0, false}, // hour out of range
		{"08:60-17:00", 0, 0, false}, // minute out of range
		{"ab:cd-ef:gh", 0, 0, false},
		{"08:00-17:00:00", 0, 0, false},
	} {
		s, e, err := ParseSchedule(tc.in)
		if tc.ok != (err == nil) {
			t.Errorf("ParseSchedule(%q) err=%v want ok=%v", tc.in, err, tc.ok)
			continue
		}
		if tc.ok && (s != tc.start || e != tc.end) {
			t.Errorf("ParseSchedule(%q) = %d,%d want %d,%d", tc.in, s, e, tc.start, tc.end)
		}
	}
}

func TestInSchedule(t *testing.T) {
	// Empty = all day.
	if !inSchedule("", at(3, 0)) {
		t.Error("empty schedule must be all day")
	}
	// Plain window.
	if !inSchedule("08:00-17:00", at(8, 0)) || !inSchedule("08:00-17:00", at(16, 59)) ||
		inSchedule("08:00-17:00", at(17, 0)) || inSchedule("08:00-17:00", at(7, 59)) {
		t.Error("plain window bounds wrong (start inclusive, end exclusive)")
	}
	// Midnight wrap.
	if !inSchedule("22:00-06:00", at(23, 30)) || !inSchedule("22:00-06:00", at(2, 0)) ||
		inSchedule("22:00-06:00", at(6, 0)) || inSchedule("22:00-06:00", at(21, 59)) {
		t.Error("wrap window wrong")
	}
	// Degenerate all-day.
	if !inSchedule("00:00-00:00", at(13, 0)) {
		t.Error("start==end must be all day")
	}
	// Garbage fails closed.
	if inSchedule("nonsense", at(13, 0)) {
		t.Error("unparseable schedule must count as out of schedule")
	}
}

func TestScheduleEnd(t *testing.T) {
	// Inside a plain window: end is today's end.
	end, ok := scheduleEnd("08:00-17:00", at(9, 0))
	if !ok || !end.Equal(at(17, 0)) {
		t.Fatalf("plain end = %v,%v want 17:00", end, ok)
	}
	// Outside: no flip to schedule.
	if _, ok := scheduleEnd("08:00-17:00", at(20, 0)); ok {
		t.Fatal("outside a plain window must not arm an end timer")
	}
	// Wrap: evening arm ends TOMORROW's end, morning arm ends today's.
	end, ok = scheduleEnd("22:00-06:00", at(23, 0))
	if !ok || !end.Equal(at(6, 0).AddDate(0, 0, 1)) {
		t.Fatalf("wrap evening end = %v,%v want tomorrow 06:00", end, ok)
	}
	end, ok = scheduleEnd("22:00-06:00", at(3, 0))
	if !ok || !end.Equal(at(6, 0)) {
		t.Fatalf("wrap morning end = %v,%v want today 06:00", end, ok)
	}
	// All-day forms never end.
	if _, ok := scheduleEnd("", at(9, 0)); ok {
		t.Fatal("empty schedule never ends")
	}
	if _, ok := scheduleEnd("00:00-00:00", at(9, 0)); ok {
		t.Fatal("start==end never ends")
	}
}
