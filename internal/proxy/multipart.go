// Multipart plumbing for the audio endpoints (#120). The model-resolution
// peek must read the `model` FORM FIELD (a multipart body never parses as
// JSON), and the audio file must reach the engine as the exact bytes the
// client sent — so forwarding is a surgical byte splice of ONLY the model
// field value (Decision 1), never a re-encode (#31 lesson: never re-encode
// what you forward). Anything ambiguous about the structure means the
// original bytes ride untouched: the engine gets exactly what the client
// sent, which is honest even when the model name stays the public one.
package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"unicode/utf8"

	"llm-relay/internal/pricing"
)

// maxModelField bounds the peeked/spliced model field (256 B). A model
// name longer than this is not in any catalog; refusing it at the peek is
// cheaper than resolving garbage.
const maxModelField = 256

// multipartBoundary reports whether a request Content-Type names
// multipart/form-data and carries a usable boundary. The check is
// endpoint-independent on purpose: multipart is a property of the request,
// and the two STT endpoints are simply the only ones that realistically
// send it. An unparseable header or a missing boundary is NOT multipart —
// the caller then falls into the JSON peek, which answers the same 400
// envelope the plan pins for malformed multipart.
func multipartBoundary(contentType string) (string, bool) {
	if !strings.HasPrefix(strings.ToLower(contentType), "multipart/form-data") {
		return "", false
	}
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", false
	}
	b := params["boundary"]
	if b == "" {
		return "", false
	}
	return b, true
}

// peekMultipartModel reads ONLY the non-file field named `model` from an
// already-buffered multipart body (bounded read). File parts are skipped
// without being buffered (NextPart drains them). No model field → "" (the
// caller answers 400); a structurally broken body → error (same 400).
// Several model fields: the FIRST one decides the route — the splice then
// calls the structure ambiguous and forwards the original bytes, so the
// engine still sees what the client sent.
func peekMultipartModel(body []byte, boundary string) (string, error) {
	return peekMultipartField(body, boundary, "model", maxModelField)
}

// peekMultipartField is the shared bounded form-field reader behind
// peekMultipartModel (#120) and the multipart `n` fallback (#121): it reads
// ONLY the non-file field named `name` from an already-buffered multipart
// body, consuming at most maxLen+1 bytes of that field (file parts are
// skipped without being buffered — NextPart drains them). No such field →
// ("", nil); a value longer than maxLen or a structurally broken body →
// error. The FIRST matching field decides, same rule as the model peek.
func peekMultipartField(body []byte, boundary, name string, maxLen int) (string, error) {
	if boundary == "" {
		return "", errors.New("multipart: missing boundary")
	}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if p.FormName() != name || p.FileName() != "" {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(p, int64(maxLen)+1))
		if err != nil {
			return "", err
		}
		if len(b) > maxLen {
			return "", errors.New("multipart: " + name + " field too long")
		}
		return string(b), nil
	}
}

// spliceMultipartModel returns the body with the value bytes of the single
// non-file `model` form field replaced by upstreamName. Every other byte —
// boundaries, part headers, file content — is byte-identical to the input.
// Any ambiguity returns the ORIGINAL bytes untouched: no usable boundary,
// zero or 2+ model fields, malformed part headers, no header/body
// separator. The delimiter scan only accepts a boundary occurrence that is
// a real delimiter line (start of body or preceded by LF, followed by CRLF,
// LF, or the closing "--"), so a boundary string appearing inside file
// content cannot fake a part out.
func spliceMultipartModel(body []byte, boundary, upstreamName string) []byte {
	if boundary == "" || upstreamName == "" || len(upstreamName) > maxModelField {
		return body
	}
	delim := []byte("--" + boundary)
	// Locate every real delimiter line; the closing "--boundary--" ends the
	// walk (nothing after it is a part). A body that never reaches a closing
	// delimiter is malformed → original bytes.
	var delims []int
	closed := false
	for i := 0; !closed; {
		j := bytes.Index(body[i:], delim)
		if j < 0 {
			return body
		}
		pos := i + j
		after := pos + len(delim)
		i = after
		if pos != 0 && body[pos-1] != '\n' {
			continue // boundary text inside content, not a delimiter line
		}
		switch {
		case after+1 < len(body) && body[after] == '\r' && body[after+1] == '\n':
			delims = append(delims, pos)
		case after < len(body) && body[after] == '\n':
			delims = append(delims, pos)
		case after+1 < len(body) && body[after] == '-' && body[after+1] == '-':
			delims = append(delims, pos)
			closed = true
		default:
			// boundary text inside content (not followed by a line break or
			// the closing "--"): keep scanning.
		}
	}
	if len(delims) < 2 {
		return body // no complete part at all
	}
	valueStart, valueEnd := -1, -1
	for k := 0; k+1 < len(delims); k++ {
		d1, d2 := delims[k], delims[k+1]
		// Part content region: after the delimiter line's line break, up to
		// the line break that precedes the next delimiter.
		cs := d1 + len(delim)
		if cs+1 < len(body) && body[cs] == '\r' && body[cs+1] == '\n' {
			cs += 2
		} else if cs < len(body) && body[cs] == '\n' {
			cs++
		} else {
			return body
		}
		ce := d2
		if ce-1 > cs && body[ce-1] == '\n' {
			if ce-2 > cs && body[ce-2] == '\r' {
				ce -= 2 // CRLF precedes the next delimiter
			} else {
				ce-- // bare LF
			}
		}
		if ce <= cs {
			return body
		}
		// Header block ends at the first blank line (CRLF or bare LF).
		region := body[cs:ce]
		sep := -1
		sepLen := 0
		if i := bytes.Index(region, []byte("\r\n\r\n")); i >= 0 {
			sep, sepLen = i, 4
		}
		if i := bytes.Index(region, []byte("\n\n")); i >= 0 && (sep < 0 || i < sep) {
			sep, sepLen = i, 2
		}
		if sep < 0 {
			return body // malformed part: no header/body separator
		}
		isModel, err := partIsModelField(region[:sep])
		if err != nil {
			return body // malformed Content-Disposition: honest fallback
		}
		if !isModel {
			continue
		}
		if valueStart >= 0 {
			return body // 2+ model fields: ambiguous
		}
		valueStart = cs + sep + sepLen
		valueEnd = ce
	}
	if valueStart < 0 {
		return body // zero model fields: ambiguous
	}
	out := make([]byte, 0, len(body)-(valueEnd-valueStart)+len(upstreamName))
	out = append(out, body[:valueStart]...)
	out = append(out, upstreamName...)
	out = append(out, body[valueEnd:]...)
	return out
}

// partIsModelField reports whether a part header block (without the blank
// line) is a form field named "model" and NOT a file part. A missing
// Content-Disposition is simply not a model field; a malformed one is an
// error (the caller forwards the original bytes).
func partIsModelField(headerBlock []byte) (bool, error) {
	for _, line := range bytes.Split(headerBlock, []byte("\n")) {
		line = bytes.TrimSpace(line)
		colon := bytes.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(string(line[:colon])), "content-disposition") {
			continue
		}
		_, params, err := mime.ParseMediaType(strings.TrimSpace(string(line[colon+1:])))
		if err != nil {
			return false, err
		}
		_, isFile := params["filename"]
		return params["name"] == "model" && !isFile, nil
	}
	return false, nil
}

// speechInputChars returns the rune count of a speech request's `input`
// field — the text the engine was given (Decision 2: the input IS text, so
// chars/4 over it is honest; over the whole body or the binary reply it is
// a lie). A body without a string input yields 0.
func speechInputChars(body []byte) int64 {
	var v struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &v) != nil {
		return 0
	}
	var s string
	if json.Unmarshal(v.Input, &s) != nil {
		return 0
	}
	return int64(utf8.RuneCountInString(s))
}

// audioFallbackTokens is the per-endpoint metering rule for audio replies
// WITHOUT an engine usage block (Decisions 2-4), used on BOTH the buffered
// and the stream path (mirrors the #118 no-estimate discipline):
//   - speech: Prompt = chars/4 of the request's input text, Completion = 0
//     (the binary reply has no token truth and never reaches the text
//     estimator).
//   - transcriptions/translations: Completion = estimate of the reply's
//     text field, Prompt = 0 (audio duration is not measured — not
//     guessed). respBody is nil on the stream path (an upstream that
//     streams at an audio request is broken or hostile): nothing is
//     knowable, so nothing is invented — 0 tokens.
//
// The caller flags the row estimated.
func audioFallbackTokens(endpoint string, reqBody, respBody []byte) pricing.Tokens {
	switch endpoint {
	case EpSpeech:
		return pricing.Tokens{Prompt: speechInputChars(reqBody) / 4}
	case EpTranscriptions, EpTranslations:
		chars, words := completionTextStats(endpoint, respBody)
		return EstimateTokens(0, chars, words)
	}
	return pricing.Tokens{}
}
