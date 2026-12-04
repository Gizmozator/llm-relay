// Backend discovery: probe a backend's /health and /v1/models so the admin
// can pick which upstream models enter the catalog.
package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"llm-relay/internal/store"
)

// DiscoveredModel is one engine-advertised model id plus the optional meta
// the engine advertises beside it. Halogen-style engines carry
// context_length, max_tokens_cap (hard per-request output ceiling) and
// max_tokens_default (used when the client omits max_tokens) on the same
// /v1/models entry; the relay keeps the engine's field names so what it
// proposes reads like what the engine said. 0 = not advertised (or
// garbage — see parseEngineMetaNum): a probe only ever PROPOSES these,
// nothing is written, so admin-set catalog values can never be overwritten
// by a later probe.
//
// InputModalities/OutputModalities (#119) are the DETECTED modality pair
// for this id, read from the WHOLE entry by the embedded detection table
// (#129): engine-declared lists wherever the engine puts them, then keyword
// rules over the entry, then the pinned name heuristics, then the text/text
// default. Always non-empty; a proposal only, seeded onto rows at creation.
//
// RawEntry (#132) is the entry's own JSON verbatim — the exact bytes the
// detection above crawled. It is carried so the handler that owns the
// catalog rows can persist it as diagnostic evidence ("what did the engine
// actually say?"); the probe itself still writes no catalog value, and the
// bound on the stored copy is the store's (store.MaxRawEntryBytes).
type DiscoveredModel struct {
	ID               string
	ContextLength    int64
	MaxTokensCap     int64
	MaxTokensDefault int64
	InputModalities  []string
	OutputModalities []string
	RawEntry         json.RawMessage
}

// ProbeResult is the outcome of one backend probe.
type ProbeResult struct {
	OK      bool
	Version string
	Models  []DiscoveredModel
	Error   string
}

// probeTransport is the discovery probe's network policy, shared so a test
// can assert it structurally (same idiom as healthClient): no Proxy field,
// so HTTP(S)_PROXY can never reroute a probe or carry a backend's
// Authorization to a host the operator never configured.
var probeTransport = &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout: 10 * time.Second,
	MaxIdleConnsPerHost: 2,
}

// Probe checks reachability via /health (open even when a key is required)
// and lists model ids via /v1/models.
func Probe(ctx context.Context, baseURL, apiKey string) ProbeResult {
	// Redirects are refused, not followed: the probe carries the backend's
	// API key, and a redirect target is attacker- (or misconfiguration-)
	// chosen — following it would hand the key to an arbitrary host. The
	// 3xx surfaces as a plain "returned HTTP 30x" probe error instead.
	// An explicit Transport, not nil (scan2 #48): a nil Transport means
	// http.DefaultTransport, whose ProxyFromEnvironment would carry the
	// backend's Authorization through HTTP(S)_PROXY for http:// targets —
	// the forwarding transport sets no Proxy, so discovery must not diverge
	// from it (same policy as healthClient, #40): a probe verdict reached
	// via the env proxy would call "up" a backend forwarding cannot reach.
	client := &http.Client{
		Transport: probeTransport,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return ProbeWith(ctx, client, baseURL, apiKey)
}

// ProbeWith runs the same discovery over a caller-supplied client — the
// remote-backend probe passes one whose Transport tunnels frames to the
// connector instead of dialing HTTP.
//
// SECURITY CONTRACT (#137): apiKey is attached here, so the caller's
// client MUST refuse redirects (CheckRedirect returning
// http.ErrUseLastResponse) and MUST NOT route via ProxyFromEnvironment —
// a following or proxying client can hand the backend key to a host the
// operator never configured, the exact leak Probe's transport policy
// exists to prevent. A default http.Client satisfies neither: it follows
// up to 10 redirects and dials through the env proxies. probeRemote is
// exempt only because it passes an empty key.
func ProbeWith(ctx context.Context, client *http.Client, baseURL, apiKey string) ProbeResult {
	res := ProbeResult{Models: []DiscoveredModel{}}

	base := strings.TrimRight(baseURL, "/")

	// 1. /health — informational (version only), so it gets its own short
	// deadline and must never delay or fail the model list probe. Run
	// CONCURRENTLY with the models leg (scan2 #49): the sequential form let
	// a wedged /health eat 3 s of the tunneled 10 s remote probe budget,
	// leaving /v1/models ~7 s of its 8 s ask and surfacing a misleading
	// "v1/models unreachable" on slow connectors. The deadline is derived
	// HERE (before the models leg reassigns ctx below — the goroutine would
	// otherwise race that write). The result rides a buffered channel: the
	// goroutine always terminates within its own 3 s deadline, and error
	// paths simply never collect it.
	hctx, hcancel := context.WithTimeout(ctx, 3*time.Second)
	verCh := make(chan string, 1)
	go func() {
		defer hcancel()
		// Exactly ONE value must land on verCh: the success path's
		// `<-verCh` has no deadline of its own (ocr round). A panic here —
		// client.Do runs arbitrary RoundTrippers, notably the tunneled
		// remote.Registry.RoundTrip — would otherwise escape this
		// goroutine (net/http only recovers on the handler's own
		// goroutine) and kill the process, and no send would ever land,
		// wedging the collector. Same containment as the healthcache
		// fan-out (#51): degrade to "no version", log the panic.
		sent := false
		send := func(v string) {
			if !sent {
				sent = true
				verCh <- v
			}
		}
		defer func() {
			if r := recover(); r != nil {
				log.Printf("discover: /health probe panicked for %s: %v", base, r)
				send("")
			}
		}()
		req, err := http.NewRequestWithContext(hctx, http.MethodGet, base+"/health", nil)
		if err != nil {
			send("")
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			send("")
			return
		}
		defer resp.Body.Close()
		// Only a successful answer is trusted: error pages can carry
		// arbitrary JSON bodies.
		if resp.StatusCode != http.StatusOK {
			send("")
			return
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		send(healthVersion(body))
	}()

	// 2. /v1/models — the actual model list, with its own full deadline.
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		res.Error = "v1/models unreachable: " + err.Error()
		return res
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		res.Error = "v1/models read failed: " + err.Error()
		return res
	}
	if resp.StatusCode != http.StatusOK {
		res.Error = fmt.Sprintf("v1/models returned HTTP %d", resp.StatusCode)
		return res
	}
	// The meta fields are parsed as raw JSON: an engine that puts garbage
	// there (a string, an object, a negative) must not fail the whole
	// probe — the entry keeps its id and the garbage reads as unset.
	//
	// #129: the entries themselves stay RAW. Modality detection is
	// data-driven over the whole entry (path + keyword rules), so it needs
	// the JSON the engine actually sent, not three fields the relay
	// anticipated. A bad entry is skipped, not fatal: the decode below is
	// per entry, so one malformed object cannot take the list down.
	var parsed struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		res.Error = "v1/models returned unexpected JSON"
		return res
	}
	skipped := 0
	for _, raw := range parsed.Data {
		var m struct {
			ID               string          `json:"id"`
			ContextLength    json.RawMessage `json:"context_length"`
			MaxTokensCap     json.RawMessage `json:"max_tokens_cap"`
			MaxTokensDefault json.RawMessage `json:"max_tokens_default"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			skipped++
			continue
		}
		if m.ID == "" {
			skipped++
			continue
		}
		// Modality detection (#119, data-driven table #129): the store
		// reads the engine-declared lists wherever this engine puts them
		// (top level, architecture.*, …), then keyword rules over the
		// entry's labels/recipe/checkpoints, then the pinned name
		// heuristics, then text/text. Every modality it finds lands on a
		// named direction; nothing here can fail the probe.
		in, out, degrade := store.DetectEntryModalities(m.ID, raw)
		if degrade != "" {
			// The tiers were given nothing to read (an entry that could not be
			// decoded) or the crawler panicked. The proposal still stands — a
			// heuristics guess beats a hole in the catalog — but the operator
			// must be able to see WHY the catalog says text/text: a silent
			// degradation is a wrong catalog with no trail (#129 ocr 3,
			// ocr2 1+3). The reason names the cause, panic value included.
			log.Printf("discover: modality detection degraded for %q at %s: %s", m.ID, base, degrade)
		}
		res.Models = append(res.Models, DiscoveredModel{
			ID:               m.ID,
			ContextLength:    parseEngineMetaNum(m.ContextLength),
			MaxTokensCap:     parseEngineMetaNum(m.MaxTokensCap),
			MaxTokensDefault: parseEngineMetaNum(m.MaxTokensDefault),
			InputModalities:  in,
			OutputModalities: out,
			// The bytes the tiers just read, verbatim (#132). Copied, not
			// aliased: `raw` is a slice of the response body and a stored
			// entry must not keep a 4 MiB body alive.
			RawEntry: json.RawMessage(append([]byte(nil), raw...)),
		})
	}
	// #129 ocr 2: per-entry tolerance is right, but an engine whose entries are
	// ALL unreadable — {"data":["gpt-4","gpt-3.5"]} is a shape real
	// OpenAI-compatible stubs return — would otherwise report a clean probe with
	// zero models, indistinguishable from an engine that advertises nothing (and
	// RecordProbe books it as a good probe). The verdict stays OK: the engine
	// DID answer, and "no models" is the honest reading of the body. What the
	// operator gets instead of silence is the reason and the count.
	if len(parsed.Data) > 0 && len(res.Models) == 0 {
		log.Printf("discover: %s listed %d /v1/models entries and none could be read (%d skipped) — reporting no models",
			base, len(parsed.Data), skipped)
	}
	res.OK = true
	// The health leg is bounded by its own 3 s deadline, so this wait can
	// never exceed it — and the models leg already succeeded, so the probe
	// outcome no longer depends on it.
	res.Version = <-verCh
	return res
}

// parseEngineMetaNum reads one optional numeric meta field off an engine
// /v1/models entry: absent, null, non-numeric, or negative all read as 0
// (unset). Integers and float spellings of whole numbers (8192.0) both
// parse; anything else is the engine's problem, not the probe's. A float
// beyond int64 range ("9.3e18", "1e999" → +Inf) is garbage too: it reads
// as 0, never as a wrapped or INT64_MIN value — a positive spelling must
// never produce a negative.
func parseEngineMetaNum(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		if n < 0 {
			return 0
		}
		return n
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	// >= (not >): float64(math.MaxInt64) rounds UP to 2^63, so an f that
	// already equals 2^63 would still overflow the cast below. A genuine
	// int64 max never reaches here (ParseInt takes it first).
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f >= float64(math.MaxInt64) {
		return 0
	}
	return int64(f)
}

// healthVersion pulls a server version out of a backend /health body.
// Real servers disagree on the shape: some report a plain string
// ("version": "1.2.3"), others an object (halogen-style
// {"api": "0.20.7", "engine": "0.20.7", "match": true}). Accept both —
// for an object prefer api, then engine. Anything else (missing field,
// wrong type, non-JSON body) yields "": the version is informational
// only and must never change the probe outcome.
func healthVersion(body []byte) string {
	var v struct {
		Version json.RawMessage `json:"version"`
	}
	if json.Unmarshal(body, &v) != nil || len(v.Version) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Version, &s) == nil {
		return s
	}
	// Not a string: try the object shape. Errors are ignored on purpose —
	// a half-matching object (e.g. a non-string api beside a usable
	// engine) still yields whatever parsed cleanly.
	var o struct {
		API    string `json:"api"`
		Engine string `json:"engine"`
	}
	_ = json.Unmarshal(v.Version, &o)
	if o.API != "" {
		return o.API
	}
	return o.Engine
}
