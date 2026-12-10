// User model settings (ticket #36): the model-side companion of the #35
// self-service backends. Once a user can register their own backend, the
// models on it must be theirs to price, tune and share — otherwise every
// change needs an admin round-trip. The surface rides the SAME user_backends
// toggle (off = byte-identical to the routes not existing), the SAME
// anti-oracle discipline (the owner guard answers 404 BEFORE any
// FIELD-DEPENDENT validation, so a foreign row never answers a validation
// question), and the SAME audit idiom (the acting user is the actor). Scoped
// as in the #303 store header: the two doors ahead of the guard — a
// non-numeric id (400 "bad id") and an undecodable body (400 "invalid JSON")
// — are ownership-independent, firing without consulting any row, identically
// for foreign and owned ids, so neither leaks existence. That promise covers
// ROW-IDENTITY probes only — the alias arm's uniform 409 additionally
// discloses namespace OCCUPANCY, a string claimed by SOMEONE invisible to the
// caller: a documented residual risk accepted (#299), scoped in full in the
// #303 store-layer header and docs/api-contract.md (Self-service models),
// pointed at here rather than restated.
//
// Field set = the admin model PATCH minus the platform fields. Owners edit:
// prices, context_length, concurrency_limit, busy_threshold_pct, the output-
// token limits (#37), the fast-pass block (#33), enabled, visibility, the
// federation share pair (#21), and the alias (#52 — a local second name for
// a model on the owner's own backend; the owner guard keeps it off foreign
// and materialized rows).
// Admin-only and REFUSED with 400 when mentioned: name (catalog /
// routing identity), bench speeds (benchmark runs stay admin-only),
// backend_id (reassignment moves a row across ownership), and group (group
// membership spans backends — #1/#30). A client that believes it set one must
// hear "no", not watch the field silently dropped — same rule as #35 refusing
// owner_user_id/draining.
//
// Prices an owner sets are what consumers pay and what the owner earns: they
// feed billing and the fairness ledger exactly like admin-set prices (the
// proxy re-reads the model row per request — no cache — so an edit bites the
// very next request). visibility=public lists the model in the public catalog
// with the same semantics as admin-set; sharing to federation still needs
// fed_visibility + the allowlist (#21).
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"llm-relay/internal/admission"
	"llm-relay/internal/auth"
	"llm-relay/internal/store"
)

// UserListMyModels serves GET /api/models/mine: every catalog model whose
// backend the caller owns (full admin-shaped rows — these are the caller's
// own machines, wiring is not a secret from the owner). Other users' and
// admin-owned models never appear; materialized rows are excluded by the
// store guard.
func (s *Server) UserListMyModels(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	models, err := store.ListModelsByOwner(s.DB, c.UserID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// UserListUsers serves GET /api/users: the minimal identity list (id,
// username, display_name) the share / fast-pass allowlist pickers need —
// fed_user_ids and fastpass_user_ids name USERS (#21/#33), so an owner
// editing their own model must be able to name candidates. Nothing
// admin-only rides this shape (no role, no multiplier, no disabled flag);
// it is the same list the admin picker renders, minus the private columns.
// Gated on the same user_backends toggle as the rest of the surface.
func (s *Server) UserListUsers(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	users, err := store.ListUsers(s.DB)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	type userOption struct {
		ID          int64  `json:"id"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
	}
	out := make([]userOption, 0, len(users))
	for _, u := range users {
		out = append(out, userOption{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

// UserUpdateMyModel serves PATCH /api/models/{id} (own-backend models only).
// The order is load-bearing: id parse → decode → owner guard →
// platform-field refusal → field validation → guarded write, the first two
// steps being the ownership-independent doors (non-numeric id → 400 "bad id",
// undecodable body → 400 "invalid JSON") that read no row. A row the caller
// does not own answers 404 to every DECODABLE body past those doors, so
// ROW-IDENTITY probing stays blocked: nothing here confirms that an id exists
// or what its values would reject. The namespace OCCUPANCY axis is NOT part
// of that promise — the alias arm's uniform 409 discloses an accepted (#299)
// residual, scoped in the package header and the #303 store-layer twin.
func (s *Server) UserUpdateMyModel(w http.ResponseWriter, r *http.Request, c *auth.Claims) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad id")
		return
	}
	var in struct {
		Enabled         *bool   `json:"enabled"`
		Visibility      *string `json:"visibility"`
		PriceIn         *int64  `json:"price_in"`
		PriceOut        *int64  `json:"price_out"`
		PriceCacheRead  *int64  `json:"price_cache_read"`
		PriceCacheWrite *int64  `json:"price_cache_write"`
		// PriceImage (#118): micro-units PER IMAGE (not per 1M like the
		// token prices — the admin drawer spells the unit out). Rides the
		// owner's price set exactly like price_in.
		PriceImage       *int64 `json:"price_image"`
		ContextLength    *int64 `json:"context_length"`
		ConcurrencyLimit *int64 `json:"concurrency_limit"`
		BusyThresholdPct *int64 `json:"busy_threshold_pct"`
		// Output-token limits (#37): meta about the owner's own engine, in
		// the owner's field set exactly like context_length — the owner is
		// the one who knows what their engine advertises, and the values
		// are informational (the relay never clamps request max_tokens).
		MaxTokensCap     *int64 `json:"max_tokens_cap"`
		MaxTokensDefault *int64 `json:"max_tokens_default"`
		// Federation sharing (#21) and admission fast-pass (#33): same
		// pairing rules as the admin PATCH (the allowlists only ride their
		// mode).
		FedVisibility    *string  `json:"fed_visibility"`
		FedUserIDs       *[]int64 `json:"fed_user_ids"`
		FastpassMode     *string  `json:"fastpass_mode"`
		FastpassUserIDs  *[]int64 `json:"fastpass_user_ids"`
		FastpassSchedule *string  `json:"fastpass_schedule"`
		FastpassLimit    *int64   `json:"fastpass_limit"`
		FastpassSlots    *int64   `json:"fastpass_slots"`
		// Alias (#52): the owner's local second name — nil = leave alone,
		// "" = clear. Editable here because the owner guard below already
		// excludes foreign and materialized rows.
		Alias *string `json:"alias"`
		// Declared modalities (#119): the owner is the one who knows what
		// their engine eats and produces — these ride the owner's field
		// set exactly like context_length does. Setting either flips the
		// row's modalities_source to 'manual' (store rule).
		InputModalities  *[]string `json:"input_modalities"`
		OutputModalities *[]string `json:"output_modalities"`
		// Admin-only fields, detected by presence: a raw message is nil
		// exactly when the key is absent from the body.
		Name           json.RawMessage `json:"name"`
		BenchTokPerS   json.RawMessage `json:"bench_tok_per_s"`
		BenchPPTokPerS json.RawMessage `json:"bench_pp_tok_per_s"`
		BackendID      json.RawMessage `json:"backend_id"`
		Group          json.RawMessage `json:"group"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Guard FIRST among the row-touching gates (anti-oracle, #35 discipline):
	// another user's model, an admin-owned one, a materialized row, or a
	// missing id all answer the same 404 before any FIELD-DEPENDENT
	// validation noise. The two doors ahead of this point — a non-numeric id
	// (400 "bad id") and an undecodable body (400 "invalid JSON") — are
	// ownership-independent: neither consults the row, identically for foreign
	// and owned ids, so neither leaks existence (#303 scoping, as in the
	// store header). The row doubles as the current state for the
	// effective-value fast-pass checks below.
	cur, err := store.ModelOwnedBy(s.DB, id, c.UserID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "model not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if in.Name != nil || in.BenchTokPerS != nil ||
		in.BenchPPTokPerS != nil || in.BackendID != nil || in.Group != nil {
		writeErr(w, http.StatusBadRequest,
			"name, bench speeds, backend_id and group are admin-only model fields")
		return
	}
	// Alias (#52): same rules as the admin PATCH — trim, and an alias equal
	// to the row's own canonical name is refused with a precise message
	// (collisions with other rows answer 409 from the store guard below).
	// cur is the guard's own read of the row, so this costs no extra query.
	if in.Alias != nil {
		trimmed := strings.TrimSpace(*in.Alias)
		in.Alias = &trimmed
		if trimmed != "" && trimmed == cur.Name {
			writeErr(w, http.StatusBadRequest, "alias must differ from the model's own name")
			return
		}
	}
	// Declared modalities (#119): same closed-enum rule and message as the
	// admin PATCH; the store re-validates inside the guarded tx.
	if err := validateModalityFields(in.InputModalities, in.OutputModalities); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Field validation mirrors the admin PATCH exactly (validate-then-mutate;
	// the store re-validates the same rules inside the tx).
	for _, p := range []*int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite, in.PriceImage} {
		if p != nil && *p < 0 {
			writeErr(w, http.StatusBadRequest, "prices cannot be negative")
			return
		}
	}
	for _, v := range []*int64{in.ContextLength, in.ConcurrencyLimit, in.FastpassLimit,
		in.FastpassSlots, in.MaxTokensCap, in.MaxTokensDefault} {
		if v != nil && *v < 0 {
			writeErr(w, http.StatusBadRequest, "values cannot be negative")
			return
		}
	}
	if in.BusyThresholdPct != nil && (*in.BusyThresholdPct < 0 || *in.BusyThresholdPct > 10000) {
		writeErr(w, http.StatusBadRequest, "busy_threshold_pct must be 0-10000 (0 = default 80)")
		return
	}
	// Output-limit pair (#37 review): same effective-value rule as the
	// admin PATCH — a stated default may not exceed a stated cap; clearing
	// the cap keeps a stated default (0 = no ceiling to contradict).
	{
		capV, defV := cur.MaxTokensCap, cur.MaxTokensDefault
		if in.MaxTokensCap != nil {
			capV = *in.MaxTokensCap
		}
		if in.MaxTokensDefault != nil {
			defV = *in.MaxTokensDefault
		}
		if capV > 0 && defV > capV {
			writeErr(w, http.StatusBadRequest, "max_tokens_default must not exceed max_tokens_cap")
			return
		}
	}
	if in.Visibility != nil && *in.Visibility != "public" && *in.Visibility != "internal" {
		writeErr(w, http.StatusBadRequest, "visibility must be public or internal")
		return
	}
	fedVis := ""
	if in.FedVisibility != nil {
		fedVis = *in.FedVisibility
		if fedVis != store.FedVisOff && fedVis != store.FedVisAll &&
			fedVis != store.FedVisAllowlist && fedVis != store.FedVisOwner {
			writeErr(w, http.StatusBadRequest, "fed_visibility must be off, all, allowlist or owner")
			return
		}
	}
	if in.FedUserIDs != nil && fedVis != store.FedVisAllowlist {
		writeErr(w, http.StatusBadRequest, "fed_user_ids requires fed_visibility=allowlist")
		return
	}
	// Unknown user ids are a client mistake, not a 404 about the model (same
	// split as the admin handler): checked here so the store's ErrNotFound
	// stays model-only. The cap applies here too (#73) — this route takes the
	// same list shape and is not admin-gated, so leaving it uncapped would
	// leave the flood open one level down.
	if in.FedUserIDs != nil && !s.checkUserIDs(w, "fed_user_ids", *in.FedUserIDs) {
		return
	}
	if in.FastpassMode != nil {
		switch *in.FastpassMode {
		case admission.ModeOff, admission.ModeOwner, admission.ModeAllowlist:
		default:
			writeErr(w, http.StatusBadRequest, "fastpass_mode must be off, owner or allowlist")
			return
		}
	}
	if in.FastpassSchedule != nil && *in.FastpassSchedule != "" {
		if _, _, serr := admission.ParseSchedule(*in.FastpassSchedule); serr != nil {
			writeErr(w, http.StatusBadRequest, "fastpass_schedule must be HH:MM-HH:MM (end before start wraps past midnight)")
			return
		}
	}
	if in.FastpassUserIDs != nil {
		if in.FastpassMode == nil || *in.FastpassMode != admission.ModeAllowlist {
			writeErr(w, http.StatusBadRequest, "fastpass_user_ids requires fastpass_mode=allowlist")
			return
		}
		if !s.checkUserIDs(w, "fastpass_user_ids", *in.FastpassUserIDs) {
			return
		}
	}
	// Cross-field fast-pass invariants against the EFFECTIVE post-PATCH state
	// (current row + this body) — same rules and messages as the admin
	// handler; the store re-checks inside the tx.
	if in.FastpassMode != nil || in.FastpassLimit != nil || in.FastpassSlots != nil || in.ConcurrencyLimit != nil {
		conc, fpLimit, slots, mode := cur.ConcurrencyLimit, cur.FastpassLimit, cur.FastpassSlots, cur.FastpassMode
		if in.ConcurrencyLimit != nil {
			conc = *in.ConcurrencyLimit
		}
		if in.FastpassMode != nil {
			mode = *in.FastpassMode
		}
		if in.FastpassLimit != nil {
			fpLimit = *in.FastpassLimit
		}
		if in.FastpassSlots != nil {
			slots = *in.FastpassSlots
		}
		if mode != admission.ModeOff && conc <= 0 && fpLimit <= 0 {
			writeErr(w, http.StatusBadRequest, "fastpass needs a gate: set concurrency_limit or fastpass_limit above 0")
			return
		}
		if mode != admission.ModeOff {
			if conc > 0 && fpLimit > conc {
				writeErr(w, http.StatusBadRequest, "fastpass_limit must not exceed concurrency_limit")
				return
			}
			gate := conc
			if gate == 0 {
				gate = fpLimit
			}
			if slots != 0 && gate > 0 && slots > gate {
				writeErr(w, http.StatusBadRequest, "fastpass_slots must not exceed the model's limit")
				return
			}
		}
	}
	m, err := store.UpdateModelPatchOwned(s.DB, id, c.UserID, store.ModelPatch{
		Enabled:          in.Enabled,
		Alias:            in.Alias,
		Prices:           [4]*int64{in.PriceIn, in.PriceOut, in.PriceCacheRead, in.PriceCacheWrite},
		PriceImage:       in.PriceImage,
		Visibility:       in.Visibility,
		ContextLength:    in.ContextLength,
		ConcurrencyLimit: in.ConcurrencyLimit,
		BusyThresholdPct: in.BusyThresholdPct,
		MaxTokensCap:     in.MaxTokensCap,
		MaxTokensDefault: in.MaxTokensDefault,
		FedVisibility:    fedVis,
		FedUserIDs:       in.FedUserIDs,
		FastpassMode:     in.FastpassMode,
		FastpassUserIDs:  in.FastpassUserIDs,
		FastpassSchedule: in.FastpassSchedule,
		FastpassLimit:    in.FastpassLimit,
		FastpassSlots:    in.FastpassSlots,
		InputModalities:  in.InputModalities,
		OutputModalities: in.OutputModalities,
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		// Backstop: the row left the caller's reach between the guard and the
		// write (an admin moved the backend) — same uniform 404.
		writeErr(w, http.StatusNotFound, "model not found")
		return
	case errors.Is(err, store.ErrConflict):
		// #52: the alias guard answers ErrConflict too — name the field the
		// body actually carried (the owner route has no rename).
		if in.Alias != nil {
			writeErr(w, http.StatusConflict, "alias already in use")
		} else {
			writeErr(w, http.StatusConflict, "model name taken")
		}
		return
	case errors.Is(err, store.ErrFedConfig):
		writeErr(w, http.StatusBadRequest, "fed_visibility must be off, all, allowlist or owner")
		return
	case errors.Is(err, store.ErrInvalid):
		// Store-side re-validation backstop (visibility, fast-pass invariants):
		// the handler checked the same rules with precise messages first.
		writeErr(w, http.StatusBadRequest, "invalid model configuration")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "model update failed")
		return
	}
	s.catalogChanged()
	var changed []string
	if in.Enabled != nil {
		changed = append(changed, fmt.Sprintf("enabled=%v", *in.Enabled))
	}
	if in.Alias != nil {
		if *in.Alias == "" {
			changed = append(changed, "alias=(cleared)")
		} else {
			changed = append(changed, "alias="+*in.Alias)
		}
	}
	if in.Visibility != nil {
		changed = append(changed, "visibility="+*in.Visibility)
	}
	if in.FedVisibility != nil {
		changed = append(changed, "fed_visibility="+*in.FedVisibility)
	}
	if in.FedUserIDs != nil {
		// Count only: the ids are user references, the audit trail says how
		// the allowlist moved, not who is on it (same rule as the admin audit).
		changed = append(changed, fmt.Sprintf("fed_user_ids=%d", len(*in.FedUserIDs)))
	}
	if in.PriceIn != nil || in.PriceOut != nil || in.PriceCacheRead != nil || in.PriceCacheWrite != nil || in.PriceImage != nil {
		changed = append(changed, "prices")
	}
	if in.ContextLength != nil {
		changed = append(changed, fmt.Sprintf("context_length=%d", *in.ContextLength))
	}
	if in.ConcurrencyLimit != nil {
		changed = append(changed, fmt.Sprintf("concurrency_limit=%d", *in.ConcurrencyLimit))
	}
	if in.FastpassMode != nil {
		changed = append(changed, "fastpass_mode="+*in.FastpassMode)
	}
	if in.FastpassUserIDs != nil {
		changed = append(changed, fmt.Sprintf("fastpass_user_ids=%d", len(*in.FastpassUserIDs)))
	}
	if in.FastpassSchedule != nil {
		changed = append(changed, "fastpass_schedule="+*in.FastpassSchedule)
	}
	if in.FastpassLimit != nil {
		changed = append(changed, fmt.Sprintf("fastpass_limit=%d", *in.FastpassLimit))
	}
	if in.FastpassSlots != nil {
		changed = append(changed, fmt.Sprintf("fastpass_slots=%d", *in.FastpassSlots))
	}
	if in.BusyThresholdPct != nil {
		changed = append(changed, fmt.Sprintf("busy_threshold_pct=%d", *in.BusyThresholdPct))
	}
	if in.MaxTokensCap != nil {
		changed = append(changed, fmt.Sprintf("max_tokens_cap=%d", *in.MaxTokensCap))
	}
	if in.MaxTokensDefault != nil {
		changed = append(changed, fmt.Sprintf("max_tokens_default=%d", *in.MaxTokensDefault))
	}
	if in.InputModalities != nil {
		changed = append(changed, "input_modalities="+strings.Join(*in.InputModalities, ","))
	}
	if in.OutputModalities != nil {
		changed = append(changed, "output_modalities="+strings.Join(*in.OutputModalities, ","))
	}
	s.audit(c, "model.update", m.Name, strings.Join(changed, " "))
	writeJSON(w, http.StatusOK, m)
}
