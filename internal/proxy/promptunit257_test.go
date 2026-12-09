// #257 B.44: the prompt-estimate fallbacks passed int64(len(body)) — BYTES
// of the whole request JSON — into EstimateTokens, whose contract takes
// CHARACTERS: every text-measuring helper in this package counts runes
// (utf8.RuneCountInString — moderationsInputChars, completionTextStats,
// flattenContent; EstimateTokens' own parameter is promptChars). For UTF-8
// multibyte payloads (CJK) the byte path inflates Prompt up to ~3×. The fix
// aligns the UNIT at all three fallback call sites (chat/responses
// non-stream, chat/responses stream, and the delta-only Anthropic arm);
// the whole-body coarseness (JSON envelope included) is the fallback's
// designed bluntness and is unchanged — an ASCII body meters identically
// before and after (bytes == runes there).
//
// Arms 1-3 are behavioral, through the real handler and the real recorder
// (the harness idiom TestProxyEstimationFallbackStream established): a
// multibyte body whose byte length and rune length diverge, an upstream that
// reports NO usage, and the verdict read off the recorded row as a measured
// quantity. Arm 4 is the structural complement: the delta-only Anthropic
// arm (proxy.go's `!acc.anthInF` branch) is not cheaply drivable end-to-end
// through the SSE harness, so a source-shape pin refuses ANY remaining
// `EstimateTokens(int64(len(body))` in proxy.go — it kills a
// single-site revert at all three call sites, the coverage the behavioral
// arms cannot reach. Old API only → RED on pristine main by assertion.
package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// cjk257 is U+6A21: one rune, three UTF-8 bytes. 40 of them make the byte
// length exceed the rune length by 80 — the two /4 estimates differ by 20,
// so a byte-counting prompt can never coincidentally match the rune verdict.
const cjk257 = "模"

// promptUnitFixture builds the body + the two candidate verdicts and fails
// loudly if the fixture stopped discriminating (it must never pass vacuously).
func promptUnitFixture(t *testing.T, body string) (want, bytePath int64) {
	t.Helper()
	runes := int64(utf8.RuneCountInString(body))
	bytesLen := int64(len(body))
	if bytesLen == runes {
		t.Fatal("fixture broken: the body must be multibyte for this pin to mean anything")
	}
	if want = runes / 4; want == bytesLen/4 {
		t.Fatal("fixture broken: rune/4 and byte/4 verdicts coincide — widen the multibyte run")
	}
	return want, bytesLen / 4
}

func TestChatPromptEstimateCountsRunesNotBytes(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// No usage block: the fallback estimator is what gets metered.
		w.Write([]byte(`{"id":"c1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer up.Close()
	h := newHarnessWithURL(t, up)
	body := `{"model":"pub-model","messages":[{"role":"user","content":"` + strings.Repeat(cjk257, 40) + `"}]}`
	want, bytePath := promptUnitFixture(t, body)
	resp := h.post(t, "/v1/chat/completions", body, nil)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if !row.Estimated {
		t.Error("row should be marked estimated")
	}
	if row.Prompt != want {
		t.Errorf("chat non-stream prompt = %d, want %d (rune-counted body chars / 4; the byte path bills %d — #257 B.44)", row.Prompt, want, bytePath)
	}
}

func TestResponsesPromptEstimateCountsRunesNotBytes(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// No usage block: same fallback discipline as the chat arm.
		w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","output":[]}`))
	}))
	defer up.Close()
	h := newHarnessWithURL(t, up)
	body := `{"model":"pub-model","input":"` + strings.Repeat(cjk257, 40) + `"}`
	want, bytePath := promptUnitFixture(t, body)
	resp := h.post(t, "/v1/responses", body, nil)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != want {
		t.Errorf("responses non-stream prompt = %d, want %d (rune-counted body chars / 4; the byte path bills %d — #257 B.44)", row.Prompt, want, bytePath)
	}
}

func TestStreamPromptEstimateCountsRunesNotBytes(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Deltas with NO usage chunk anywhere: the stream-side fallback runs.
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer up.Close()
	h := newHarnessWithURL(t, up)
	body := `{"model":"pub-model","stream":true,"messages":[{"role":"user","content":"` + strings.Repeat(cjk257, 40) + `"}]}`
	want, bytePath := promptUnitFixture(t, body)
	resp := h.post(t, "/v1/chat/completions", body, nil)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	row := h.usageRow(t)
	if row.Prompt != want {
		t.Errorf("chat stream prompt = %d, want %d (rune-counted body chars / 4; the byte path bills %d — #257 B.44)", row.Prompt, want, bytePath)
	}
}

// TestNoByteLenPromptFallbacksRemain is the structural arm: after the fix no
// EstimateTokens call in proxy.go may take a raw byte length. It covers the
// delta-only Anthropic arm the behavioral arms do not drive, and any FUTURE
// fallback that reintroduces the unit mismatch.
func TestNoByteLenPromptFallbacksRemain(t *testing.T) {
	src, err := os.ReadFile("proxy.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`EstimateTokens\(\s*int64\(len\(body\)\)`)
	if n := len(re.FindAllIndex(src, -1)); n > 0 {
		t.Errorf("proxy.go passes a BYTE length into EstimateTokens at %d site(s) — the prompt estimate must count runes, the unit every text helper in this package uses (#257 B.44)", n)
	}
}
