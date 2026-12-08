// Response attribution for provider pools (ticket #31).
//
// The relay forwards upstream bodies untouched: the "model" field of a
// reply is whatever the engine echoed — its own upstream id, or for a
// federated member the SERVING relay's local name. Neither tells the
// client which pool member answered, which is exactly what it needs to
// audit the price it is billed at (billing follows the responding member).
//
// For groups with expose_members (provider pools — every member is a
// public, priced name) the proxy rewrites the response's model field to
// the relay name of the member that actually served. Hidden-member groups
// keep the historical pass-through byte-for-byte: their members are not
// public names, and rewriting them would churn every existing group's
// responses for no consumer.
//
// The rewrite is DECORATION OF THE FORWARDED BYTES ONLY: metering and
// usage extraction always read the original upstream bytes (see proxy.go),
// and the rewrite alters as little of the content as JSON re-encoding
// allows — no HTML escaping (marshalNoEscape keeps <, > and & verbatim),
// and payloads that cannot carry a model field are not even parsed
// (modelKeyMarker). A payload whose model fields already spell the member
// name is not re-encoded at all: it is forwarded as it arrived (#183) — unless
// the payload spells "model" more often than the rewrite located fields, which
// means a duplicate key is in there and the re-encode runs instead (#183). That
// same duplicate check folds a nested duplicate away when some other field
// forces the re-encode, so a repeated key reaches the client on neither path (#183).
package proxy

import (
	"bytes"
	"encoding/json"
	"sync/atomic"
)

// attributionParses counts payloads the attribution rewrite actually
// parsed (everything else short-circuits on modelKeyMarker). Exported only
// to the package's own tests, which assert the fast path stays unparsed.
var attributionParses atomic.Int64

// modelKeyMarker is the pre-filter: every dialect shape that carries a
// model field — top-level "model", "message.model", "response.model" —
// spells the key somewhere in the payload, so a payload without it can be
// forwarded byte-identical without a parse (usage-only chunks, [DONE],
// binary audio/image bodies). Note embeddings DO carry "model" and are
// parsed and rewritten like any other JSON reply (#137 comment fix).
var modelKeyMarker = []byte(`"model"`)

// modelDataPrefix is the SSE data-line prefix ssePayload splits on. copyStream
// recognises the same prefix before it calls the rewriter; the rewriter checks it
// again so it can never slice a non-data line out of range.
var modelDataPrefix = []byte("data:")

// marshalNoEscape re-encodes without the default HTML escaping: json.Marshal
// turns <, > and & into \u003c, \u003e and \u0026 — inside re-emitted
// RawMessage values that would corrupt completion content that merely
// contains those characters. An Encoder with SetEscapeHTML(false) keeps the
// content bytes verbatim.
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// rewriteRespModel replaces the model field(s) of a buffered JSON response
// body. Bodies without a string model field (error shapes, non-JSON) are
// returned unchanged: the rewrite is best-effort decoration and must never
// be a reason to fail a served response. Embeddings replies carry a
// top-level "model" and ARE rewritten — they attribute like any other
// reply (#137 comment fix).
func rewriteRespModel(body []byte, name string) []byte {
	if !bytes.Contains(body, modelKeyMarker) {
		return body
	}
	attributionParses.Add(1)
	return rewriteRespModelMap(body, name)
}

// rewriteRespModelMap is the map round-trip: parse the whole body into
// map[string]json.RawMessage, stamp the name, re-encode. It is the only path
// there was before #198 and it stays as the fallback the splice drops to for any
// payload it cannot prove safe to splice, so it is kept byte-exact (the
// differential in attribution_splice_test.go compares against it). The caller
// has already run the modelKeyMarker prefilter.
func rewriteRespModelMap(body []byte, name string) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body
	}
	changed, located := setModelFields(m, name)
	dup := hasUnlocatedModelKey(body, located)
	if !changed && !dup {
		return body
	}
	if dup {
		collapseNestedModelKeys(m)
	}
	out, err := marshalNoEscape(m)
	if err != nil {
		return body
	}
	return out
}

// rewriteSSEModel rewrites the model field inside one SSE `data:` line
// (the line keeps its trailing newline, as copyStream writes it). Payloads
// that are not a JSON object ([DONE], malformed) pass through untouched.
// The rebuilt line uses the canonical "data: " spacing — SSE treats the
// single leading space as part of the framing, so consumers see no
// difference.
func rewriteSSEModel(line []byte, name string) []byte {
	payload, ok := ssePayload(line)
	if !ok || !bytes.Contains(payload, modelKeyMarker) {
		return line
	}
	attributionParses.Add(1)
	return rewriteSSEModelMap(line, name)
}

// ssePayload splits one SSE line into the JSON payload behind its `data:`
// prefix, with the framing whitespace trimmed (the line keeps its trailing
// newline, as copyStream writes it). ok=false for anything that is not a data
// line: copyStream only calls the rewriter on lines it has already recognised,
// and a line that is too short to carry the prefix is forwarded untouched rather
// than sliced out of range.
func ssePayload(line []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) < len("data:") || !bytes.HasPrefix(trimmed, modelDataPrefix) {
		return nil, false
	}
	return bytes.TrimSpace(trimmed[len("data:"):]), true
}

// rewriteSSEModelMap is the map round-trip for one SSE data line (see
// rewriteRespModelMap): it re-encodes the payload and rebuilds the line with the
// canonical "data: " spacing. Kept byte-exact as the splice's fallback and as the
// differential's fixed target.
func rewriteSSEModelMap(line []byte, name string) []byte {
	payload, ok := ssePayload(line)
	if !ok || !bytes.Contains(payload, modelKeyMarker) {
		return line
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(payload, &m) != nil || m == nil {
		return line
	}
	changed, located := setModelFields(m, name)
	dup := hasUnlocatedModelKey(payload, located)
	if !changed && !dup {
		return line
	}
	if dup {
		collapseNestedModelKeys(m)
	}
	out, err := marshalNoEscape(m)
	if err != nil {
		return line
	}
	return append(append([]byte("data: "), out...), '\n')
}

// setModelFields stamps name onto the model fields the three dialects use:
// top-level "model" (chat / completions bodies, chat stream chunks),
// "message.model" (Anthropic message body and message_start event) and
// "response.model" (OpenAI Responses API body and stream events). Only
// existing STRING fields are replaced — a body that does not carry one
// gains nothing (no fabrication), and a "message"/"response" that is null,
// a string or any other non-object falls through unchanged. A field that
// already holds the name is left alone and does not count as a change, so a
// chunk that needs no rewriting is reported unchanged and the caller forwards
// the upstream bytes untouched (#183). Returns whether anything changed and
// how many model fields the parse located — a "model" key at the top level or
// inside message/response, whatever its value — which is what lets the caller
// spot a duplicate "model" key without a second parse.
//
// Because a skipped field leaves the UPSTREAM bytes in the map, a payload that
// repeats the "model" key inside the SAME object would deliver BOTH copies:
// the map round-trip collapses {"model":"evil","model":"member-x"} to the last
// value alone, but skipped bytes are never touched, and a first-wins reader
// would act on the upstream's earlier value. That leak is not limited to the
// no-op branch: a nested duplicate whose resolved value already equals the name
// is skipped here even when another field forces the re-encode, and the
// top-level marshal then embeds those raw bytes verbatim. So the caller computes
// the duplicate flag ONCE per payload — does the payload spell "model" more
// often than this function located a field (hasUnlocatedModelKey) — and lets it
// drive collapseNestedModelKeys on BOTH branches: the skip is refused when it
// is set, and a re-encode that happens anyway collapses the duplicate to the
// value the decoder resolved. The comparison MUST stay against
// the located count, never a fixed threshold: a legitimate Anthropic or
// Responses chunk carries two model fields BY DESIGN (top-level plus
// message.model / response.model), so "> 1" would disable the fast path for
// exactly the shapes this skip exists to speed up. A false positive (a model
// key in a position the relay does not stamp) costs the slower correct path,
// never a wrong attribution. The check is lexical, so a duplicate whose earlier
// key spells "model" with a unicode escape inside the key is not caught;
// closing that would need a token-level scan of the payload. Pinned by
// TestRewriteDuplicateModelKeyIsCollapsed, TestRewriteNestedDuplicateOnRewriteBranchIsCollapsed
// and TestRewriteSSENestedDuplicateOnRewriteBranchIsCollapsed.
func setModelFields(m map[string]json.RawMessage, name string) (changed bool, located int) {
	quoted, err := marshalNoEscape(name)
	if err != nil {
		return false, 0
	}
	if raw, ok := m["model"]; ok {
		located++
		if isJSONString(raw) && !modelAlreadySet(raw, quoted) {
			m["model"] = json.RawMessage(quoted)
			changed = true
		}
	}
	for _, key := range []string{"message", "response"} {
		raw, ok := m[key]
		if !ok {
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(raw, &sub) != nil || sub == nil {
			continue
		}
		mr, ok := sub["model"]
		if !ok {
			continue
		}
		located++
		if !isJSONString(mr) || modelAlreadySet(mr, quoted) {
			continue
		}
		sub["model"] = json.RawMessage(quoted)
		if out, err := marshalNoEscape(sub); err == nil {
			m[key] = out
			changed = true
		}
	}
	return changed, located
}

// hasUnlocatedModelKey reports whether a payload spells the "model" key more
// often than setModelFields located a model field, which is the signature of a
// duplicate "model" key inside one object: the decoder folds the duplicates
// into a single map entry, so the located count cannot see past the last one.
// Callers consult it on BOTH branches: on the no-op branch true means "do not
// skip", on the rewrite branch it means "collapse the nested objects as well",
// because a field setModelFields skipped is raw upstream bytes no matter which
// field forced the re-encode. Either way the re-encode collapses the duplicate
// to the value the decoder resolved (last-wins, like every mainstream parser)
// instead of forwarding both keys.
//
// The count is deliberately generous rather than exact: it matches the marker
// anywhere in the payload, so a "model" key in a position the relay does not
// stamp (inside a choices entry, say) also refuses the skip. That costs the
// slower correct path, never correctness — the attribution it produces is the
// same one the skip would have asserted. Content trips it in exactly one case: a
// string whose WHOLE value is the word model encodes as exactly the marker, so
// {"delta":{"content":"model"}} counts one key that no parse located. That is
// the same cost as above — the slower path, never a wrong attribution — pinned
// by TestGuardFalsePositiveOnModelValuedContentCostsOnlyTheSlowPath. Text that
// merely SPELLS a model field stays safe: its inner quotes are escaped as
// \"model\" and never match the marker.
func hasUnlocatedModelKey(payload []byte, located int) bool {
	return bytes.Count(payload, modelKeyMarker) > located
}

// collapseNestedModelKeys folds the "message" and "response" objects back
// through the decoder so a duplicate "model" key inside one of them collapses
// to the resolved value. setModelFields only re-encodes those objects when it
// changes a field, so on EITHER branch an untouched one is still the raw bytes
// upstream sent, duplicates included: re-encoding the top-level map alone fixes
// a top-level duplicate and leaves a nested one exactly as it arrived. This is
// what the always-re-encode code did before #183, and it runs only where
// hasUnlocatedModelKey found a duplicate — on the no-op branch that is the
// refused skip, on the rewrite branch it rides along with a re-encode that was
// happening anyway — so the fast path pays nothing.
func collapseNestedModelKeys(m map[string]json.RawMessage) {
	for _, key := range []string{"message", "response"} {
		raw, ok := m[key]
		if !ok {
			continue
		}
		var sub map[string]json.RawMessage
		if json.Unmarshal(raw, &sub) != nil || sub == nil {
			continue
		}
		if out, err := marshalNoEscape(sub); err == nil {
			m[key] = out
		}
	}
}

// modelAlreadySet reports whether a raw model value is ALREADY the bytes the
// rewriter would write, so the field (and, if it is the only one, the whole
// chunk) skips the re-encode (#183). The comparison is on the ENCODED bytes,
// never on the decoded string: a stored "m\u00f6del" or "a\/b" decodes to the
// same name the encoder would emit for "mödel" or "a/b", but the old
// behaviour re-emitted the encoder's spelling, and a decoded compare would
// silently keep the escaped form. Comparing bytes keeps the two cases apart —
// and keeps the encoder's own escapes (U+2028) in the no-op set, because the
// stored bytes are then exactly what the encoder produces.
func modelAlreadySet(raw, quoted []byte) bool {
	return bytes.Equal(bytes.TrimSpace(raw), quoted)
}

// isJSONString reports whether a raw JSON value is a string literal.
func isJSONString(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '"'
}
