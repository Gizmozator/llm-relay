// #255 message-hygiene cluster, C.197: the tool-result MarshalIndent
// discard. Probe-adjudicated (ticket evidence 255-probe): a NaN-carrying
// payload takes exactly this path — MarshalIndent refuses ("unsupported
// value: NaN"), and because the SAME payload rides structuredContent,
// writeJSON's Encode refuses too and swallows (it marshals BEFORE writing,
// and the error is dropped): the wire today is a 200 with an EMPTY body —
// WriteHeader already ran — never the isError:false envelope the ticket
// text imagines. Mechanism corrected, defect stands. No HTTP-reachable
// payload can carry a NaN today (every division in Utilization is floored),
// so the pin freezes the CHECK's presence around the seam: pre-fix the
// discard form exists and no error arm follows — every needle fails loudly.
package proxy_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestMCPResultEncodeFailureIsHandled(t *testing.T) {
	src, err := os.ReadFile("mcp.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if strings.Contains(s, "text, _ := json.MarshalIndent(payload") {
		t.Error("the result encode error is discarded — a failing marshal would answer success (#255)")
	}
	i := strings.Index(s, "json.MarshalIndent(payload")
	if i < 0 {
		t.Fatal("encode anchor gone from mcp.go — re-pin the seam (#255)")
	}
	end := i + 900
	if end > len(s) {
		end = len(s)
	}
	seg := s[i:end]
	if !regexp.MustCompile(`if err != nil`).MatchString(seg) {
		t.Error("no error arm after the result encode (#255)")
	}
	if !strings.Contains(seg, "log.") {
		t.Error("the encode-failure arm must log the cause server-side (#255)")
	}
	if !regexp.MustCompile(`isError"\s*:\s*true`).MatchString(seg) {
		t.Error("the encode-failure arm must answer isError:true in-band — the agent needs to SEE the failure, not an empty body (#255)")
	}
}
