// Regression pins for #264 — the scheduleEnd DST edges. The ticket's premise
// (finding C.235: "no scheduleEnd references in internal/admission tests";
// the wrap-evening arm across a spring-forward gap "unpinned") is REFUTED on
// the scanned tree itself: v0.5.2 and main are byte-identical for
// schedule.go/scan2_test.go, and scan2_test.go already carries
// TestScheduleEndSpringForwardGap pinning the plain window AND the wrap
// EVENING arm whose tomorrow-end falls in the gap ("23:00-02:30" from
// 2026-03-07 23:30). Mutation-proving the ticket's slip claim ("an
// off-by-one-day regression there would slip past the current pins") kills
// it: building tomorrowEnd from `day` instead of `tomorrow` resolves the end
// to a PAST instant, scheduleEnd answers ok=false, and the UNMODIFIED pin
// dies on its !ok leg. What nothing pinned yet is the complementary arm set,
// added here — all green at birth BY DESIGN (refute-and-pin: no defect
// exists, so no fail-first RED exists; #267/#244 precedent).
//
// Host independence is structural: every instant below is built in an
// explicit time.LoadLocation("America/New_York"), never time.Local, and the
// verdict path is pure arithmetic on injected instants — no time.Now(), no
// sleeps, no goroutines — so the pins produce identical verdicts under any
// host TZ (re-proved by running the suite under TZ=America/New_York and
// TZ=Asia/Tokyo) and race-clean under -race.
//
// The stdlib rules these corrections ride on are themselves pinned (see
// TestScheduleDstStdlibResolutionRules), with the 2026 transition instants
// DERIVED from Go's zone data rather than hardcoded from memory.
package admission

import (
	"testing"
	"time"
)

// nyZone loads America/New_York, skipping when tzdata is unavailable (the
// scan2_test.go discipline). Every instant in this file is built in the
// returned location.
func nyZone(t *testing.T) *time.Location {
	t.Helper()
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata not available:", err)
	}
	return ny
}

// TestScheduleDstStdlibResolutionRules pins the two Go time-package
// resolution rules the scheduleEnd corrections depend on, plus a
// from-zone-data derivation of the 2026 America/New_York transition instants
// (hourly offset walk — the dates the other pins name must BE the dates the
// zone data holds, not dates remembered):
//
//   - a wall time inside the spring-forward GAP resolves with the post-gap
//     offset and lands BEFORE the transition: time.Date(2026-03-08 02:30,
//     NY) is the 06:30 UTC instant whose wall reads 01:30 EST, so the
//     minutesOfDay(endT) != end round trip fails and names the gap;
//   - a wall time inside the fall-back REPEAT resolves to the FIRST
//     (pre-transition) occurrence: time.Date(2026-11-01 01:30, NY) is EDT.
//
// If a Go/tzdata change ever breaks these rules, this test fails loudly
// instead of production timers misfiring silently.
func TestScheduleDstStdlibResolutionRules(t *testing.T) {
	ny := nyZone(t)

	// Derive the year's transitions from the zone data itself.
	transition := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC) // 03:00 EDT wall
	fallBack := time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)  // 01:00 EST wall
	w := time.Date(2026, 1, 1, 0, 0, 0, 0, ny)
	_, prevOff := w.Zone()
	var found []time.Time
	for i := 0; i < 366*24 && w.Year() == 2026; i++ {
		w = w.Add(time.Hour)
		_, off := w.Zone()
		if off != prevOff {
			found = append(found, w.UTC())
			prevOff = off
		}
	}
	if len(found) != 2 || !found[0].Equal(transition) || !found[1].Equal(fallBack) {
		t.Fatalf("2026 NY transitions derived from zone data = %v, want [%v %v]", found, transition, fallBack)
	}

	// The spring-forward gap resolution rule.
	gapEnd := time.Date(2026, 3, 8, 2, 30, 0, 0, ny) // nonexistent wall time
	if _, off := gapEnd.Zone(); off != -5*3600 {
		t.Fatalf("gap-resolved end offset = %d, want EST -18000 (post-gap interpretation lands pre-transition)", off)
	}
	if h, m := gapEnd.Hour(), gapEnd.Minute(); h*60+m != 90 {
		t.Fatalf("gap-resolved end reads %02d:%02d wall, want 01:30 (round trip 90 != 150 names the gap)", h, m)
	}

	// The fall-back repeat resolution rule.
	repeatEnd := time.Date(2026, 11, 1, 1, 30, 0, 0, ny) // ambiguous wall time
	if _, off := repeatEnd.Zone(); off != -4*3600 {
		t.Fatalf("ambiguous end offset = %d, want EDT -14400 (time.Date picks the FIRST occurrence)", off)
	}
}

// TestScheduleEndWrapMorningArmSpringForwardGap pins the wrap MORNING arm
// across the gap — the arm scan2_test.go does not cover (it pins the plain
// window and the wrap EVENING arm). now = 2026-03-08 00:30 EST is inside
// "22:00-02:30" via m < end, so the end timer is built from TODAY's end wall
// time — which does not exist (inside the gap). The correction must run on
// this arm exactly as on the other two: the window closes at the transition
// (wall jumps 01:59:59 -> 03:00 past the 02:30 end), NOT at the shifted
// pre-transition instant (01:30 EST wall) that an uncorrected endT would
// hand back — firing there while inSchedule still says "in window" is the
// d=0-spin pathology the correction exists to prevent.
func TestScheduleEndWrapMorningArmSpringForwardGap(t *testing.T) {
	ny := nyZone(t)
	transition := time.Date(2026, 3, 8, 3, 0, 0, 0, ny) // 07:00 UTC (pinned above)
	now := time.Date(2026, 3, 8, 0, 30, 0, 0, ny)       // 00:30 EST, m=30

	end, ok := scheduleEnd("22:00-02:30", now)
	if !ok {
		t.Fatal("00:30 is inside 22:00-02:30 (wrap: m < end)")
	}
	if end.Before(transition) || end.Sub(transition) > time.Second {
		t.Fatalf("wrap morning end = %v, want the transition %v (±1s search step), not the shifted instant", end, transition)
	}
	// The uncorrected endT is the shifted pre-transition instant (wall reads
	// 01:30 EST): assert the result is NOT that instant, so a bypass of the
	// correction on this arm dies on its own terms.
	shifted := time.Date(2026, 3, 8, 2, 30, 0, 0, ny)
	if end.Equal(shifted) {
		t.Fatal("end is the shifted pre-transition instant; the gap correction did not run on the morning arm")
	}
	// The flip law holds at the returned instant: 01:59:59 wall is inside,
	// 03:00 wall (post-jump) is past the 02:30 end.
	if !inSchedule("22:00-02:30", transition.Add(-time.Second)) ||
		inSchedule("22:00-02:30", transition) {
		t.Fatal("inSchedule must flip off at the transition")
	}
}

// TestScheduleEndGapStartBoundaryAndPostGapEnd pins the two edges AROUND the
// gap on the transition day:
//
// (a) end EXACTLY at the gap start ("01:00-02:00"): 02:00 does not exist
//
//	either — the window still closes at the transition itself (the wall
//	jumps 01:59:59 -> 03:00), so the end instant is the transition, not
//	the shifted 01:00 EST reading;
//
// (b) end AFTER the gap ("01:00-04:00"): 04:00 EDT exists on that day — the
//
//	plain wall-clock end is returned verbatim and the gap branch must NOT
//	misfire merely because now sits on a transition day.
func TestScheduleEndGapStartBoundaryAndPostGapEnd(t *testing.T) {
	ny := nyZone(t)
	transition := time.Date(2026, 3, 8, 3, 0, 0, 0, ny) // 07:00 UTC (pinned above)
	now := time.Date(2026, 3, 8, 1, 30, 0, 0, ny)       // 01:30 EST, inside both windows

	// (a) end == gap start.
	end, ok := scheduleEnd("01:00-02:00", now)
	if !ok {
		t.Fatal("01:30 is inside 01:00-02:00")
	}
	if end.Before(transition) || end.Sub(transition) > time.Second {
		t.Fatalf("end-at-gap-start = %v, want the transition %v (±1s search step)", end, transition)
	}
	if !inSchedule("01:00-02:00", transition.Add(-time.Second)) ||
		inSchedule("01:00-02:00", transition) {
		t.Fatal("a window ending exactly at the gap start must stay open until the jump, then flip off")
	}

	// (b) end after the gap: the plain path on the transition day.
	want := time.Date(2026, 3, 8, 4, 0, 0, 0, ny) // 04:00 EDT, 08:00 UTC
	end2, ok := scheduleEnd("01:00-04:00", now)
	if !ok {
		t.Fatal("01:30 is inside 01:00-04:00")
	}
	if !end2.Equal(want) {
		t.Fatalf("post-gap end = %v, want the verbatim wall-clock end %v (the gap branch must not misfire)", end2, want)
	}
	if !inSchedule("01:00-04:00", want.Add(-time.Second)) || inSchedule("01:00-04:00", want) {
		t.Fatal("inSchedule must flip off at the verbatim 04:00 EDT end")
	}
}

// TestScheduleEndFallBackEveningArmFirstPass pins the wrap EVENING arm whose
// tomorrow-end falls inside the fall-back REPEAT: now = 2026-10-31 23:30 EDT
// is inside "22:00-01:30" (m >= start), and tomorrowEnd = Nov 1 01:30 is
// ambiguous — time.Date resolves it to the FIRST (EDT) occurrence, which is
// still ahead of now, so it is handed back verbatim. The law documented
// here: the end timer fires at the FIRST wall-clock pass of 01:30, exactly
// where inSchedule flips off (m reaches end). scan2_test.go pins the
// same-day MORNING arm stepping to the second occurrence inside the repeat;
// this is the evening arm's complementary case, and the two together cover
// both resolveEnd repeat paths.
func TestScheduleEndFallBackEveningArmFirstPass(t *testing.T) {
	ny := nyZone(t)
	firstPass := time.Date(2026, 11, 1, 1, 30, 0, 0, ny) // 01:30 EDT, 05:30 UTC
	if _, off := firstPass.Zone(); off != -4*3600 {
		t.Fatal("expected the FIRST (EDT) occurrence for the ambiguous wall time")
	}
	now := time.Date(2026, 10, 31, 23, 30, 0, 0, ny) // 23:30 EDT

	end, ok := scheduleEnd("22:00-01:30", now)
	if !ok {
		t.Fatal("23:30 is inside 22:00-01:30")
	}
	if !end.Equal(firstPass) {
		t.Fatalf("wrap evening end = %v, want the first 01:30 EDT pass %v", end, firstPass)
	}
	if !inSchedule("22:00-01:30", firstPass.Add(-time.Second)) ||
		inSchedule("22:00-01:30", firstPass) {
		t.Fatal("inSchedule must flip off at the first 01:30 pass")
	}
}
