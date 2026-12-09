// #255 message-hygiene cluster, C.160: validateNoticeText enforces the rune
// bounds from store.NoticeTitleMaxRunes / NoticeBodyMaxRunes, but baked
// "200"/"4000" into the rejection texts. Today the constants ARE those
// numbers, so the wire-visible delta is ZERO and the behavioural leg below
// passes pre-fix BY DESIGN (an honest boundary regression — runes, not
// bytes, and exactly-at-bound still passes); the RED rides the source-shape
// leg: no baked "(max N characters)" literal may remain and both texts must
// interpolate their constants. A future bound bump would otherwise leave the
// message silently lying — the same stale-number class api.go's var block
// exists to prevent.
package api

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"llm-relay/internal/store"
)

func TestNoticeTooLongTextTracksStoreBounds(t *testing.T) {
	title := strings.Repeat("a", store.NoticeTitleMaxRunes+1)
	err := validateNoticeText(&title, nil, nil)
	want := fmt.Sprintf("title too long (max %d characters)", store.NoticeTitleMaxRunes)
	if err == nil || err.Error() != want {
		t.Errorf("over-long title: err = %v, want %q", err, want)
	}
	body := strings.Repeat("b", store.NoticeBodyMaxRunes+1)
	err = validateNoticeText(nil, &body, nil)
	want = fmt.Sprintf("body too long (max %d characters)", store.NoticeBodyMaxRunes)
	if err == nil || err.Error() != want {
		t.Errorf("over-long body: err = %v, want %q", err, want)
	}
	// Exactly-at-bound passes, counted in RUNES: a multi-byte title at the
	// rune bound is legal (the checks are utf8.RuneCountInString, so
	// "characters" is the honest unit here).
	atTitle := strings.Repeat("á", store.NoticeTitleMaxRunes)
	if err := validateNoticeText(&atTitle, nil, nil); err != nil {
		t.Errorf("title at the rune bound must pass, got %v", err)
	}
}

func TestNoticeBoundsNotBakedIntoText(t *testing.T) {
	src, err := os.ReadFile("notices.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if m := regexp.MustCompile(`\(max \d+ characters\)`).FindString(s); m != "" {
		t.Errorf("notices.go bakes the bound into text (%s) — derive from store.Notice*MaxRunes (#255)", m)
	}
	if !regexp.MustCompile(`fmt\.Errorf\("title too long \(max %d characters\)",\s*store\.NoticeTitleMaxRunes\)`).MatchString(s) {
		t.Error("the title-too-long text does not interpolate store.NoticeTitleMaxRunes (#255)")
	}
	if !regexp.MustCompile(`fmt\.Errorf\("body too long \(max %d characters\)",\s*store\.NoticeBodyMaxRunes\)`).MatchString(s) {
		t.Error("the body-too-long text does not interpolate store.NoticeBodyMaxRunes (#255)")
	}
}
