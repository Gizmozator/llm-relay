// #255 message-hygiene cluster, C.135: every sibling error branch of the
// dashboard-chat handler logs before answering 500 (key ownership, key
// lookup, user lookup, model resolve, backend lookup); the forward-body
// marshal branch alone answered 500 in silence.
//
// Reachability adjudicated with a probe (ticket evidence 255-probe): Go
// 1.26's RawMessage.MarshalJSON DOES validate, so a corrupt RawMessage CAN
// fail the marshal — but the handler's own guard already forced in.Messages
// through json.Unmarshal into a non-empty []json.RawMessage (the same
// validation the marshal repeats), and invalid UTF-8 rides through both
// directions without error. No HTTP-reachable input fires the branch
// TODAY; the defect is the asymmetry itself — if the guard above ever
// loosens, the operator loses the trace on exactly the path that needs it.
// The pin therefore freezes the parity (source shape, fails CLOSED
// pre-fix); the unreachability analysis travels with report-255.md and the
// CHANGELOG line, honestly.
package api

import (
	"os"
	"strings"
	"testing"
)

func TestChatForwardMarshalFailureLogs(t *testing.T) {
	src, err := os.ReadFile("chat.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "fwd, err := json.Marshal(")
	if i < 0 {
		t.Fatal("marshal anchor gone from chat.go — re-pin the seam (#255)")
	}
	j := strings.Index(s[i:], "ServeDashboardChat")
	if j < 0 {
		t.Fatal("handler tail anchor gone from chat.go — re-pin (#255)")
	}
	seg := s[i : i+j]
	if !strings.Contains(seg, "StatusInternalServerError") {
		t.Error("the forward-marshal failure must still answer 500 (#255)")
	}
	if !strings.Contains(seg, "log.Printf") {
		t.Error("the forward-marshal 500 answers without a log line — every sibling branch in this handler logs (#255)")
	}
}
