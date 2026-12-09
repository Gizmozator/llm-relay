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
// and payloads that cannot carry a model field are not even parsed (the
// prefilter: modelKeyMarker plus #203's escaped-key probe). A payload whose
// model fields already spell the member
// name is not re-encoded at all: it is forwarded as it arrived (#183) — unless
// the payload spells "model" more often than the rewrite located fields, which
// means a duplicate key is in there and the re-encode runs instead (#183). That
// same duplicate check folds a nested duplicate away when some other field
// forces the re-encode, so a repeated key reaches the client on neither path (#183).
//
// THERE ARE TWO REWRITE PATHS (#198). The hot one is a byte splice: one
// structural scan finds the byte span of each model field and replaces exactly
// those bytes, so the upstream's key order, whitespace and escaping of everything
// else reach the client verbatim — no parse, no re-encode. The scan is
// FAIL-CLOSED: it refuses anything it cannot prove is exactly one JSON object,
// and it refuses every payload that repeats a stamped key. A refusal falls back
// to the map round-trip (rewriteRespModelMap), which is what guaranteed valid
// JSON out before #198 and still does for every payload the splice will not
// take. Spliced bytes are additionally checked with json.Valid before they are
// emitted: the splice's construction means the output differs from the input
// only inside the spans it rewrote, and json.Valid means those bytes are JSON,
// so no bug in the splice's own scanner can put a malformed chunk on the wire.
//
// THE REFUSAL BRANCH IS NOT BLIND (#224). The map fallback's duplicate guard is
// lexical — it counts the literal "model" marker — so on a payload the scan
// refused (past maxScanDepth, or malformed) an escaped duplicate could survive:
// encoding/json still decodes such a body and folds "mo\u0064el" into "model",
// last-wins, and when the folded value already equalled the stamp the raw bytes
// went out with BOTH keys — a first-wins client reading the attacker's earlier
// value. Since #224 the entry points re-check the escape probe on the refusal
// path and force the collapse when it fires, so at any depth a JSON parser can
// decode, a repeated stamped key reaches the client on neither path — past
// encoding/json's own nesting ceiling the raw body still forwards, invalid to
// any conformant parser and read by no one.
package proxy

import (
	"bytes"
	"encoding/json"
	"sync/atomic"
)

// attributionParses counts payloads the attribution rewrite looked inside
// (everything else short-circuits on the prefilter). Exported only to the
// package's own tests, which assert the fast path stays untouched.
var attributionParses atomic.Int64

// modelKeyMarker is the pre-filter's first half: every dialect shape that
// carries a model field — top-level "model", "message.model",
// "response.model" — spells the key somewhere in the payload, so a payload
// without it can be forwarded byte-identical without a parse (usage-only
// chunks, [DONE], binary audio/image bodies). Note embeddings DO carry
// "model" and are parsed and rewritten like any other JSON reply (#137
// comment fix).
var modelKeyMarker = []byte(`"model"`)

// escapedModelAttributeProbe is the pre-filter's second half (#203). The
// marker is lexical and blind to a key spelled with a unicode escape
// ("mo\u0064el"), which let a hostile or malformed upstream forward its own
// name un-stamped, duplicates included. Every letter of "model" is
// U+0064..U+006F, so an escaped spelling ALWAYS contains at least one \u006x
// escape (x in 4,5,c,d,f, either hex case) — \u006 is the shortest sound
// probe for that, and the widest band an escape must sit in to be part of a
// stamped key at all. Escapes anywhere else (\u00e9 in European text, \u4e2d
// in CJK) cannot decode to a stamped key and never trip it.
//
// The probe ESCALATES ONLY: an admitted body still has to prove itself to the
// structural scan, which decodes keys as text (keyIs, #198 — verified, the
// scanner needed no change), before a single byte moves. A body whose escape
// sits in a VALUE rather than a key scans clean and travels on byte-identical;
// one that is not exactly one JSON object at all falls through the map
// round-trip's decoder unchanged. And admitsScan's object-start half keeps the
// probe off binary bodies and sentinels entirely — they never reach either
// Contains.
var escapedModelAttributeProbe = []byte(`\u006`)

// hasEscapedModelAttributeProbe reports whether the payload carries the escape
// probe at all. It is the admission's second half asked SEPARATELY from
// admitsScan, because admitsScan must keep its marker-first short circuit on
// the hot path (#203): a payload the marker admits never pays for the probe
// there. The refusal branch of the rewrite is the one place that needs the
// answer without the short circuit — the structural scan has refused and the
// lexical duplicate count is the only guard left, and it is blind to escaped
// spellings (#224) — and that branch is already paying a decode and a
// re-encode, so the extra Contains is noise beside it.
func hasEscapedModelAttributeProbe(payload []byte) bool {
	return bytes.Contains(payload, escapedModelAttributeProbe)
}

// admitsScan is the prefilter (#31's gate, widened by #203): whether a payload
// can carry a field the rewrite stamps, and is therefore worth looking inside.
// Two cheap lexical halves decide admission; the structural scan decides what
// an admitted payload actually is.
//
//   - It must be able to BE the one JSON object the rewrite stamps. The scan
//     refuses anything whose first non-whitespace byte is not '{', and the map
//     round-trip's decoder cannot fold anything else into a map — so a payload
//     failing this O(1) check could not be rewritten on ANY path, before or
//     after #203, and skipping the scans for it is behaviour-preserving. That
//     is what keeps the widened admission off binary bodies (EpSpeech audio)
//     and sentinels ([DONE]) entirely: they pay one byte comparison, not two
//     full passes over the payload.
//   - It must spell a stamped key: the literal "model" marker, or an escape in
//     the band where every letter of "model" lives (escapedModelAttributeProbe).
//
// The marker half runs first and short-circuits, so every payload the old
// prefilter admitted is admitted by exactly the same code path as before; the
// probe half runs only for the payloads the marker missed. Callers that need
// to know whether escaped spellings may be present WITHOUT the short circuit
// (the rewrite's refusal branch, #224) ask hasEscapedModelAttributeProbe
// separately instead of widening this gate.
func admitsScan(payload []byte) bool {
	if i := skipWS(payload, 0); i >= len(payload) || payload[i] != '{' {
		return false
	}
	return bytes.Contains(payload, modelKeyMarker) ||
		bytes.Contains(payload, escapedModelAttributeProbe)
}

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
	if !admitsScan(body) {
		return body
	}
	attributionParses.Add(1)
	out, res := spliceModel(body, name)
	switch res {
	case spliceDone:
		if json.Valid(out) {
			return out
		}
		// Defence in depth, with no observable effect on a correct scanner: the
		// scan walks the whole document, so out is valid JSON whenever the scan is
		// right and this branch is never taken — which is also why no black-box test
		// can pin it. It exists to bound the blast radius of a future scanner bug:
		// a wrong span would then cost the slow path instead of putting malformed
		// bytes on the wire, so deleting this line has to be a deliberate act, not
		// a redundancy sweep. It is structural only: json.Valid does not reject
		// invalid UTF-8, and the map path it guards forwarded raw invalid bytes
		// identically, so nothing here catches an encoding problem either.
	case spliceUnchanged:
		return body
	case spliceDuplicate:
		return rewriteRespModelMapForce(body, name, true)
	}
	// spliceNo: the scan refused, so nothing has verified this payload
	// structurally. If the escape probe fired, an escaped spelling may hide a
	// duplicate the lexical marker count cannot see (#224: the scan refuses
	// past maxScanDepth while encoding/json still decodes and folds the body,
	// so the raw bytes would ride out with both keys and a first-wins client
	// would read the earlier one) — force the collapse. The probe is
	// deliberately BROAD: it is a bare \u006 Contains that fires on any
	// in-band escape anywhere in the body, string values included ("\u006e"
	// for 'n' is something upstream encoders do emit), so a clean deep body
	// whose only escapes sit in values pays the re-encode too — a deliberate
	// fail-safe on the refusal branch, not a claim that the probe sees
	// duplicates. Do NOT narrow the band to the letters of "model": smuggling
	// payloads escape arbitrary letters, and a narrower probe re-opens #224.
	// Marker-only refusals keep the lexical guard: for them it is exact, and
	// forcing there would re-encode payloads the defect never touched.
	return rewriteRespModelMapForce(body, name, hasEscapedModelAttributeProbe(body))
}

// rewriteRespModelMap is the map round-trip: parse the whole body into
// map[string]json.RawMessage, stamp the name, re-encode. It is the only path
// there was before #198; since #224 the production entry points call
// rewriteRespModelMapForce directly (the refusal branch's escape probe decides
// the flag), so this wrapper is no longer the production fallback — it remains
// the differential's and the tests' byte-exact reference to the plain
// round-trip (attribution_splice_test.go compares the splice against it). Its
// callers have always run the admission prefilter — admitsScan (#31's gate,
// widened by #203 to the escape probe), not the bare modelKeyMarker check it
// started as.
func rewriteRespModelMap(body []byte, name string) []byte {
	return rewriteRespModelMapForce(body, name, false)
}

// rewriteRespModelMapForce is the map round-trip with the duplicate flag forced
// on: the collapse must run whether or not the marker count noticed anything.
// Two callers force it. The splice's structural scan found a repeated stamped
// key that the lexical marker guard cannot see (an escaped key spelling, #183's
// documented gap). And (#224) the scan REFUSED the payload while the escape
// probe fired: nothing structural vouches for the body and the marker count is
// the only duplicate guard left, so its blindness to escaped spellings is not
// trusted there.
func rewriteRespModelMapForce(body []byte, name string, force bool) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body
	}
	changed, located := setModelFields(m, name)
	dup := force || hasUnlocatedModelKey(body, located)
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
	if !ok || !admitsScan(payload) {
		return line
	}
	attributionParses.Add(1)
	out, res := spliceModel(payload, name)
	switch res {
	case spliceDone:
		if json.Valid(out) {
			return append(append([]byte("data: "), out...), '\n')
		}
		// the same belt as in rewriteRespModel: deliberate, unobservable, keep it
	case spliceUnchanged:
		return line
	case spliceDuplicate:
		return rewriteSSEModelMapForce(line, name, true)
	}
	// spliceNo: the same #224 reconciliation as in rewriteRespModel — force
	// the collapse when the escape probe fired, keep the lexical guard for
	// marker-only refusals.
	return rewriteSSEModelMapForce(line, name, hasEscapedModelAttributeProbe(payload))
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
// canonical "data: " spacing. Since #224 the production entry point calls
// rewriteSSEModelMapForce directly, so this wrapper — like its buffered twin —
// is kept byte-exact as the differential's fixed target, not as a production
// fallback.
func rewriteSSEModelMap(line []byte, name string) []byte {
	return rewriteSSEModelMapForce(line, name, false)
}

// rewriteSSEModelMapForce is rewriteSSEModelMap with the duplicate flag forced on
// (see rewriteRespModelMapForce).
func rewriteSSEModelMapForce(line []byte, name string, force bool) []byte {
	payload, ok := ssePayload(line)
	// The same admission as the entry point, not just the marker: this gate is
	// also the forced-collapse path an escaped-key duplicate lands on, and a
	// marker-only recheck there would refuse the very payload the scan just
	// proved carries a duplicate (#203).
	if !ok || !admitsScan(payload) {
		return line
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(payload, &m) != nil || m == nil {
		return line
	}
	changed, located := setModelFields(m, name)
	dup := force || hasUnlocatedModelKey(payload, located)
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

// ---------------------------------------------------------------------------
// the byte splice (#198)
// ---------------------------------------------------------------------------

// spliceResult is what one splice attempt reports.
type spliceResult uint8

const (
	// spliceNo means the payload cannot be spliced — the scan could not prove it
	// is exactly one JSON object — so the caller must use the map round-trip.
	spliceNo spliceResult = iota
	// spliceUnchanged means every model field the scan located already holds
	// exactly the bytes the relay writes: forward the payload untouched (#183).
	spliceUnchanged
	// spliceDone means out holds the payload with the model values replaced.
	spliceDone
	// spliceDuplicate means the scan found a stamped key (model, message or
	// response) repeated inside its object. The map round-trip must run AND
	// collapse: the marker guard cannot always see such a duplicate (an escaped
	// key spelling is invisible to it, #183), and a first-wins reader of the
	// forwarded bytes would act on the upstream's earlier value.
	spliceDuplicate
)

// spliceModel rewrites the model fields of payload by replacing exactly the
// bytes of their values and copying every other byte verbatim, so the upstream's
// key order, whitespace and escaping survive (#198). It is fail-closed: unless
// the scan can prove the payload is exactly one JSON object, and prove that no
// stamped key repeats, it refuses and the caller takes the map path.
//
// The construction is the safety argument: the output is
// payload[:start] + quoted + payload[end:] for each stamped span, so bytes
// outside those spans are literally the input's bytes, and the only thing the
// scan has to get right is where those spans are. The callers still run
// json.Valid on the result.
func spliceModel(payload []byte, name string) ([]byte, spliceResult) {
	quoted, err := marshalNoEscape(name)
	if err != nil {
		return nil, spliceNo
	}
	s := scanModel(payload)
	if !s.ok {
		return nil, spliceNo
	}
	if s.dup {
		return nil, spliceDuplicate
	}
	out := make([]byte, 0, len(payload)+s.n*len(quoted))
	prev, written := 0, 0
	for _, slot := range s.order[:s.n] {
		if !s.isStr[slot] || bytes.Equal(payload[s.start[slot]:s.end[slot]], quoted) {
			continue
		}
		out = append(out, payload[prev:s.start[slot]]...)
		out = append(out, quoted...)
		prev = s.end[slot]
		written++
	}
	if written == 0 {
		return nil, spliceUnchanged
	}
	return append(out, payload[prev:]...), spliceDone
}

// The three positions the dialects put a model field at. A payload can carry any
// subset; a legitimate Anthropic or Responses chunk carries two by design.
const (
	slotTop = iota
	slotMessage
	slotResponse
	slotCount
)

// maxScanDepth bounds the nesting the splice walk follows. Past it the payload is
// not splicable and the map path takes it — the cap is what stops a hostile
// deeply-nested body from growing the goroutine stack, and the map path has its
// own (much larger) limit, so nothing is refused service.
const maxScanDepth = 200

// modelScan is one structural pass over a payload: the byte span of each model
// field the rewrite stamps, in document order, plus whether any stamped key was
// repeated. ok=false means the payload is not provably one JSON object.
type modelScan struct {
	ok  bool
	dup bool
	n   int
	// order lists the recorded slots in document order, which is not slot order:
	// {"message":{"model":…},"model":…} records the nested one first.
	order     [slotCount]int
	start     [slotCount]int
	end       [slotCount]int
	isStr     [slotCount]bool
	seenModel [slotCount]bool
	seenBox   [slotCount]bool
}

// scanModel walks payload and reports the model fields the rewrite stamps. Every
// byte of the payload is walked, so an ok result also means the payload is
// exactly one JSON object with nothing after it.
func scanModel(b []byte) modelScan {
	var s modelScan
	i := skipWS(b, 0)
	if i >= len(b) || b[i] != '{' {
		return s
	}
	end, ok := s.object(b, i, 0, slotTop, true)
	if !ok {
		return s
	}
	if skipWS(b, end) != len(b) {
		return s // trailing bytes: not exactly one JSON value
	}
	s.ok = true
	return s
}

// record notes a model key in the object that owns slot. A second one is a
// duplicate: the decoder folds it into the first, so the splice must not stamp
// both and the map path has to collapse them.
func (s *modelScan) record(slot, start, end int, isStr bool) {
	if s.seenModel[slot] {
		s.dup = true
		return
	}
	s.seenModel[slot] = true
	s.order[s.n] = slot
	s.n++
	s.start[slot], s.end[slot], s.isStr[slot] = start, end, isStr
}

// box handles a top-level message/response value. A repeated box key is as
// dangerous as a repeated model key (the decoder keeps the last one, so stamping
// both would be wrong), and an object box is walked for its own model key. A
// non-object box was already validated by the value walk and has nothing to stamp.
func (s *modelScan) box(b []byte, start, depth, slot int) bool {
	if s.seenBox[slot] {
		s.dup = true
		return true
	}
	s.seenBox[slot] = true
	if start >= len(b) || b[start] != '{' {
		return true
	}
	_, ok := s.object(b, start, depth, slot, false)
	return ok
}

// object walks the object at b[i] (b[i] == '{'), validating every member value.
// slot is the model slot a "model" key in this object records into (-1 for an
// object the rewrite does not stamp); top descends into message/response.
func (s *modelScan) object(b []byte, i, depth, slot int, top bool) (int, bool) {
	if depth > maxScanDepth {
		return 0, false
	}
	i++ // '{'
	i = skipWS(b, i)
	if i < len(b) && b[i] == '}' {
		return i + 1, true // empty object — the shape of a final chunk's "delta":{}
	}
	for {
		i = skipWS(b, i)
		if i >= len(b) || b[i] != '"' {
			return 0, false
		}
		keyStart := i
		keyEnd, ok := skipString(b, i)
		if !ok {
			return 0, false
		}
		key := b[keyStart:keyEnd]
		i = skipWS(b, keyEnd)
		if i >= len(b) || b[i] != ':' {
			return 0, false
		}
		i = skipWS(b, i+1)
		if i >= len(b) {
			return 0, false
		}
		valStart := i
		valEnd, ok := s.value(b, i, depth)
		if !ok {
			return 0, false
		}
		switch {
		case slot >= 0 && keyIs(key, "model"):
			s.record(slot, valStart, valEnd, b[valStart] == '"')
		case top && keyIs(key, "message"):
			if !s.box(b, valStart, depth+1, slotMessage) {
				return 0, false
			}
		case top && keyIs(key, "response"):
			if !s.box(b, valStart, depth+1, slotResponse) {
				return 0, false
			}
		}
		i = skipWS(b, valEnd)
		if i >= len(b) {
			return 0, false
		}
		switch b[i] {
		case ',':
			i++
		case '}':
			return i + 1, true
		default:
			return 0, false
		}
	}
}

// array walks the array at b[i] (b[i] == '['), validating every element.
func (s *modelScan) array(b []byte, i, depth int) (int, bool) {
	if depth > maxScanDepth {
		return 0, false
	}
	i++ // '['
	i = skipWS(b, i)
	if i < len(b) && b[i] == ']' {
		return i + 1, true
	}
	for {
		i = skipWS(b, i)
		e, ok := s.value(b, i, depth)
		if !ok {
			return 0, false
		}
		i = skipWS(b, e)
		if i >= len(b) {
			return 0, false
		}
		switch b[i] {
		case ',':
			i++
		case ']':
			return i + 1, true
		default:
			return 0, false
		}
	}
}

// value walks one JSON value and returns the index just past it.
func (s *modelScan) value(b []byte, i, depth int) (int, bool) {
	if i >= len(b) {
		return 0, false
	}
	switch c := b[i]; c {
	case '"':
		return skipString(b, i)
	case '{':
		return s.object(b, i, depth+1, -1, false)
	case '[':
		return s.array(b, i, depth+1)
	case 't':
		return skipLiteral(b, i, "true")
	case 'f':
		return skipLiteral(b, i, "false")
	case 'n':
		return skipLiteral(b, i, "null")
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return skipNumber(b, i)
	}
	return 0, false
}

// skipWS returns the index of the next byte that is not JSON whitespace.
func skipWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// skipString returns the index just past the closing quote of the string literal
// at b[i] (b[i] must be '"'). Honouring the backslash escapes is the whole reason
// a scan for the next '"' cannot find a model value: in "a\"b" the value ends
// three bytes past the quote that follows the backslash, and a splice that
// stopped there would write into the middle of someone else's string.
func skipString(b []byte, i int) (int, bool) {
	i++ // opening quote
	for i < len(b) {
		switch c := b[i]; c {
		case '"':
			return i + 1, true
		case '\\':
			i++
			if i >= len(b) {
				return 0, false
			}
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= len(b) || !isHex(b[i+1]) || !isHex(b[i+2]) || !isHex(b[i+3]) || !isHex(b[i+4]) {
					return 0, false
				}
				i += 5
			default:
				return 0, false // \q and friends: not JSON
			}
		default:
			if c < 0x20 {
				return 0, false // a raw control character is not allowed in a string
			}
			i++
		}
	}
	return 0, false
}

// skipNumber walks a JSON number with the grammar encoding/json accepts:
// -? (0 | [1-9][0-9]*) (.[0-9]+)? ([eE][+-]?[0-9]+)? — so 01, .5, 1. and 1e are
// refused here exactly as the decoder refuses them.
func skipNumber(b []byte, i int) (int, bool) {
	if i < len(b) && b[i] == '-' {
		i++
	}
	start := i
	for i < len(b) && isDigit(b[i]) {
		i++
	}
	if i == start || (b[start] == '0' && i-start > 1) {
		return 0, false
	}
	if i < len(b) && b[i] == '.' {
		i++
		start = i
		for i < len(b) && isDigit(b[i]) {
			i++
		}
		if i == start {
			return 0, false
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		start = i
		for i < len(b) && isDigit(b[i]) {
			i++
		}
		if i == start {
			return 0, false
		}
	}
	return i, true
}

func skipLiteral(b []byte, i int, lit string) (int, bool) {
	if i+len(lit) <= len(b) && string(b[i:i+len(lit)]) == lit {
		return i + len(lit), true
	}
	return 0, false
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHex(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// keyIs reports whether a raw key literal (quotes included) spells want. A key
// with no backslash is compared byte-for-byte; one with a backslash is decoded
// first, so "mo\u0064el" is seen as the model key it decodes to. The marker
// guard cannot see that spelling, which is how a duplicate written that way used
// to slip past it (#183), and stamping only one of two keys that decode to the
// same name would be wrong anyway.
func keyIs(raw []byte, want string) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	body := raw[1 : len(raw)-1]
	if string(body) == want {
		return true
	}
	for _, c := range body {
		if c == '\\' {
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return false
			}
			return s == want
		}
	}
	return false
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
// key spells "model" with a unicode escape inside the key is not caught here —
// the splice's structural scan is what sees that one (#198), and it forces this
// path to collapse through rewriteRespModelMapForce. A body the scan REFUSES
// while carrying the escape probe never leans on this count alone: the entry
// points force the collapse for it too (#224), because past maxScanDepth the
// scan cannot see the escaped spelling and this count cannot either. Pinned by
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
//
// This is the map path's duplicate detector. The splice path (#198) detects
// duplicates structurally instead, exactly and only where they matter, so on the
// splice path the false positives this count produces disappear.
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
// stored bytes are then exactly what the encoder produces. The splice compares
// the same encoded bytes against the same quoted value (#198).
func modelAlreadySet(raw, quoted []byte) bool {
	return bytes.Equal(bytes.TrimSpace(raw), quoted)
}

// isJSONString reports whether a raw JSON value is a string literal.
func isJSONString(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '"'
}
