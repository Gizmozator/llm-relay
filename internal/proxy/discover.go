// Backend discovery: probe a backend's /health and /v1/models so the admin
// can pick which upstream models enter the catalog.
package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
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
type DiscoveredModel struct {
	ID               string
	ContextLength    int64
	MaxTokensCap     int64
	MaxTokensDefault int64
}

// ProbeResult is the outcome of one backend probe.
type ProbeResult struct {
	OK      bool
	Version string
	Models  []DiscoveredModel
	Error   string
}

// Probe checks reachability via /health (open even when a key is required)
// and lists model ids via /v1/models.
func Probe(ctx context.Context, baseURL, apiKey string) ProbeResult {
	// Redirects are refused, not followed: the probe carries the backend's
	// API key, and a redirect target is attacker- (or misconfiguration-)
	// chosen — following it would hand the key to an arbitrary host. The
	// 3xx surfaces as a plain "returned HTTP 30x" probe error instead.
	client := &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return ProbeWith(ctx, client, baseURL, apiKey)
}

// ProbeWith runs the same discovery over a caller-supplied client — the
// remote-backend probe passes one whose Transport tunnels frames to the
// connector instead of dialing HTTP.
func ProbeWith(ctx context.Context, client *http.Client, baseURL, apiKey string) ProbeResult {
	res := ProbeResult{Models: []DiscoveredModel{}}

	base := strings.TrimRight(baseURL, "/")

	// 1. /health — informational (version only), so it gets its own short
	// deadline and must never delay or fail the model list probe.
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil); err == nil {
		hctx, hcancel := context.WithTimeout(req.Context(), 3*time.Second)
		defer hcancel()
		if resp, err := client.Do(req.Clone(hctx)); err == nil {
			defer resp.Body.Close()
			// Only a successful answer is trusted: error pages can carry
			// arbitrary JSON bodies.
			if resp.StatusCode == http.StatusOK {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				res.Version = healthVersion(body)
			}
		}
	}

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
	var parsed struct {
		Data []struct {
			ID               string          `json:"id"`
			ContextLength    json.RawMessage `json:"context_length"`
			MaxTokensCap     json.RawMessage `json:"max_tokens_cap"`
			MaxTokensDefault json.RawMessage `json:"max_tokens_default"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		res.Error = "v1/models returned unexpected JSON"
		return res
	}
	for _, m := range parsed.Data {
		if m.ID != "" {
			res.Models = append(res.Models, DiscoveredModel{
				ID:               m.ID,
				ContextLength:    parseEngineMetaNum(m.ContextLength),
				MaxTokensCap:     parseEngineMetaNum(m.MaxTokensCap),
				MaxTokensDefault: parseEngineMetaNum(m.MaxTokensDefault),
			})
		}
	}
	res.OK = true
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
