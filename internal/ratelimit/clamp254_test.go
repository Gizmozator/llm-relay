package ratelimit

// #254 overflow-clamp pins for the abuse-tier numeric surfaces:
//   • C.76 Store.Allow's wait derivation (float→Duration conversion of an
//     operator-scaled number with no upper bound),
//   • C.77 FailureTracker.Record's escalation arithmetic (dur *= 2 wrap),
//   • C.78 retryAfter's header render (negative / unbounded inputs).
//
// Fail-first discipline: every boundary is constructed deterministically
// from arithmetic (injected clocks, exact float powers), and the ceiling
// is duplicated here as clamp254Ceiling so these pins COMPILE AND RUN on
// the pristine tree before the production code shares the constant.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// clamp254Ceiling duplicates the house "effectively never expires"
// horizon — NewStore's maxTTL, 1<<62 ns ≈ 146 y — as a test-local const.
const clamp254Ceiling = time.Duration(1) << 62

// clamp254DrainedStore returns a store whose burst-1 bucket is consumed
// at a fixed instant, so a subsequent Allow denies and derives its wait
// purely from the (extreme) rate. No wall clock, no sleeps.
func clamp254DrainedStore(t *testing.T, rate float64, when time.Time) *Store {
	t.Helper()
	s := NewStore(Rate{Rate: rate, Burst: 1}, 100)
	first := time.Unix(1700000000, 0)
	if ok, _ := s.Allow("k", first); !ok {
		// NewStore clamps its refill window but a burst-1 tier must grant
		// the first credit; if this ever fails the fixture is wrong.
		t.Fatal("fixture: fresh burst-1 key denied")
	}
	if ok, _ := s.Allow("k", when); ok {
		t.Fatal("fixture: drained key allowed")
	}
	return s
}

// C.76 sane path: the clamp must be INERT for honest rates — a drained
// burst-10 bucket at 0.2/s waits exactly the full-refill-per-credit 5 s.
// Also kills any "clamp always fires" mutation.
func TestClamp254AllowWaitSaneUnclamped(t *testing.T) {
	now := time.Unix(1700000000, 0)
	s := NewStore(Rate{Rate: 0.2, Burst: 10}, 100)
	for i := 0; i < 10; i++ {
		if ok, _ := s.Allow("k", now); !ok {
			t.Fatalf("burst credit %d refused", i+1)
		}
	}
	ok, wait := s.Allow("k", now)
	if ok {
		t.Fatal("denial expected past burst")
	}
	if wait != 5*time.Second {
		t.Errorf("sane wait = %v, want exactly 5s (clamp must not fire below the ceiling)", wait)
	}

	// Near-ceiling but under: rate 2^-32 (exact in float64) drains to a
	// raw wait of 2^32·1e9 ns ≈ 4.295e18, just below the 2^62 ceiling.
	// The value must pass through untouched (computed independently in the
	// test with the same float ops), and stay strictly under the ceiling.
	r := math.Ldexp(1, -32)
	s2 := clamp254DrainedStore(t, r, now)
	_, wait2 := s2.Allow("k", now)
	want := time.Duration(1 / r * float64(time.Second))
	if wait2 != want {
		t.Errorf("near-ceiling wait = %v, want untouched %v", wait2, want)
	}
	if wait2 <= 0 || wait2 >= clamp254Ceiling {
		t.Errorf("near-ceiling wait = %v, want 0 < w < ceiling %v", wait2, clamp254Ceiling)
	}
}

// C.76 extreme path: operator-set rates that drive the raw wait past what
// int64 nanoseconds can hold must saturate EXACTLY at the ceiling, never
// wrap to an implementation-defined negative (the pre-#254 behaviour on
// amd64) and never exceed the house horizon.
func TestClamp254AllowWaitExtremeSaturates(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for _, tc := range []struct {
		name string
		rate float64
	}{
		{"1e-18 env-reachable typo", 1e-18},                // raw ≈ 1e27 ns > MaxInt64
		{"1e-300 product overflows float", 1e-300},         // raw seconds·1e9 → +Inf
		{"smallest denormal", math.SmallestNonzeroFloat64}, // 1/rate → +Inf
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := clamp254DrainedStore(t, tc.rate, now)
			ok, wait := s.Allow("k", now.Add(time.Millisecond))
			if ok {
				t.Fatal("denial expected at extreme rate")
			}
			if wait != clamp254Ceiling {
				t.Errorf("wait = %v (%d ns), want exactly the ceiling %v — "+
					"unclamped float→Duration conversion wrapped/overflowed", wait, int64(wait), clamp254Ceiling)
			}
		})
	}
}

// C.76/C.78 end-to-end: a denial under an extreme rate must render a
// parseable, non-negative Retry-After within the house horizon. The old
// pipeline could ship a negative (or saturating garbage) header here.
func TestClamp254MiddlewareRetryAfterHeader(t *testing.T) {
	s := clamp254DrainedStore(t, 1e-18, time.Unix(1700000000, 0))
	mw := Middleware(s, func(*http.Request) string { return "k" }, "slow down")
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	got := rec.Header().Get("Retry-After")
	n, err := strconv.Atoi(got)
	if err != nil {
		t.Fatalf("Retry-After %q does not parse as an integer: %v", got, err)
	}
	if n < 0 {
		t.Errorf("Retry-After = %d, negative header must never ship", n)
	}
	maxHeader := int(math.Ceil(clamp254Ceiling.Seconds()))
	if n > maxHeader {
		t.Errorf("Retry-After = %d, want <= %d (house horizon in whole seconds)", n, maxHeader)
	}
	// Exact value: at an extreme rate the wait saturates to the ceiling, so
	// the door must render the horizon itself. This is the leg that kills
	// an Allow-clamp removal end-to-end — a dropped clamp wraps the wait
	// negative and the retryAfter floor would quietly render "0" (the
	// range checks above cannot see that), so equality is the teeth.
	if want := strconv.Itoa(maxHeader); got != want {
		t.Errorf("Retry-After = %q, want %q (the saturated horizon rendering)", got, want)
	}
}

// C.77 escalation arithmetic: a programmatic Lockout whose Max sits above
// MaxInt64/2 (the #60/#61 exported-struct hazard class) must saturate the
// doubling at Max, never wrap negative. Pre-fix the second Record wraps
// dur to a negative → the lockout silently dies (Locked reports false).
func TestClamp254RecordEscalationSaturates(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := Lockout{
		Threshold:  1,
		Base:       time.Duration(math.MaxInt64/2 + 10),
		Max:        time.Duration(math.MaxInt64),
		IdleTTL:    time.Hour,
		MaxEntries: 100,
	}
	f := NewFailureTracker(cfg)
	d1 := f.Record("pair", now)
	if d1 <= 0 || d1 > cfg.Max {
		t.Fatalf("first lockout = %v, want 0 < d <= Max", d1)
	}
	d2 := f.Record("pair", now.Add(time.Second))
	if d2 <= 0 {
		t.Errorf("second lockout = %v, want positive (the doubling wrapped negative pre-#254)", d2)
	}
	if d2 > cfg.Max {
		t.Errorf("second lockout = %v, want <= Max %v", d2, cfg.Max)
	}
	// The behavioural consequence: the pair must actually BE locked.
	locked, remaining := f.Locked("pair", now.Add(2*time.Second))
	if !locked {
		t.Error("Locked = false after escalation, want true — negative lockout killed the tier")
	}
	if locked && remaining <= 0 {
		t.Errorf("remaining = %v, want > 0", remaining)
	}

	// Regression leg: the shipped shape (Base=1 s, Max=4 s) escalates
	// 1s→2s→4s→4s exactly as before — the saturation guard must not
	// alter any reachable terminal state.
	g := NewFailureTracker(Lockout{Threshold: 1, Base: time.Second, Max: 4 * time.Second, IdleTTL: time.Hour, MaxEntries: 100})
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second, 4 * time.Second} {
		got := g.Record("p", now.Add(time.Duration(i)*time.Minute))
		if got != want {
			t.Errorf("failure %d: lockout = %v, want %v (escalation shape changed)", i+1, got, want)
		}
	}
}

// C.78 render totality: every Duration — negative, zero, the ceiling, the
// full int64 range — must render a parseable non-negative integer no
// larger than the horizon in whole seconds. Pre-fix negatives rendered
// with a minus sign and above-horizon inputs rendered unsaturated values.
func TestClamp254RetryAfterTotal(t *testing.T) {
	maxHeader := int(math.Ceil(clamp254Ceiling.Seconds()))
	cases := []struct {
		wait time.Duration
		want string
	}{
		{-time.Second, "0"}, // pre-fix: "-1" — an invalid, client-hostile header
		{0, "0"},
		{time.Nanosecond, "1"},
		{5 * time.Second, "5"},
		{clamp254Ceiling, "4611686019"},
		{time.Duration(math.MaxInt64), "4611686019"}, // saturates to the ceiling
	}
	for _, tc := range cases {
		got := retryAfter(tc.wait)
		if got != tc.want {
			t.Errorf("retryAfter(%v) = %q, want %q", tc.wait, got, tc.want)
		}
		if n, err := strconv.Atoi(got); err != nil || n < 0 || n > maxHeader {
			t.Errorf("retryAfter(%v) = %q: not a non-negative int <= %d", tc.wait, got, maxHeader)
		}
	}
	// Sweep every power-of-two Duration (both signs, incl. the int64
	// extremes): the render must stay total.
	for k := 0; k < 63; k++ {
		for _, d := range []time.Duration{time.Duration(1) << k, -(time.Duration(1) << k)} {
			got := retryAfter(d)
			if n, err := strconv.Atoi(got); err != nil || n < 0 || n > maxHeader {
				t.Errorf("retryAfter(%v) = %q: totality broken (parse=%v n=%d)", d, got, err, n)
			}
		}
	}
}

// C.78 render WIDTH (#254 fix-forward): maxTTL is 1<<62 ns ≈ 4.61e9 whole
// seconds — PAST MaxInt32 (2.147e9). strconv.Itoa(int(math.Ceil(...))) is
// therefore correct only on 64-bit targets: on a 32-bit GOARCH the
// float64→int step is out-of-range (implementation-defined truncation),
// reopening the negative/garbage-header class the clamp exists to kill.
// No shipped target is 32-bit (release.yml builds linux/amd64 + linux/arm64
// only), so the width law is UNOBSERVABLE at runtime on this box and every
// 64-bit leg above stays byte-identical across both forms — the pin is
// source-shape by necessity: parse ratelimit.go and assert retryAfter's
// return is strconv.FormatInt(int64(math.Ceil(...)), 10). The #294 tie-leg
// idiom (structural needle where behaviour cannot discriminate), applied
// to a width law. Kills the Itoa/int revert and any narrower conversion or
// wrong-base variant.
func TestClamp254RetryAfterRendersAtInt64Width(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "ratelimit.go", nil, 0)
	if err != nil {
		t.Fatalf("parse ratelimit.go: %v", err)
	}
	var ret ast.Expr
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "retryAfter" || fn.Body == nil {
			return true
		}
		ast.Inspect(fn.Body, func(n2 ast.Node) bool {
			if rs, ok := n2.(*ast.ReturnStmt); ok && len(rs.Results) == 1 {
				ret = rs.Results[0]
				return false
			}
			return true
		})
		return false
	})
	if ret == nil {
		t.Fatal("retryAfter has no single-result return statement")
	}
	call, ok := ret.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		t.Fatalf("retryAfter must return one call expression, got %T", ret)
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		t.Fatalf("retryAfter must render via a package-qualified function, got %T", call.Fun)
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "strconv" || sel.Sel.Name != "FormatInt" {
		t.Fatalf("retryAfter must render via strconv.FormatInt (int64 width — maxTTL ≈ 4.61e9 s is past MaxInt32, so an int-width render is arch-dependent), got %s.%s", pkgName(sel.X), sel.Sel.Name)
	}
	if len(call.Args) != 2 {
		t.Fatalf("strconv.FormatInt takes (value, base), got %d args", len(call.Args))
	}
	conv, ok := call.Args[0].(*ast.CallExpr)
	if !ok || len(conv.Args) != 1 {
		t.Fatalf("FormatInt's value must be a single-call conversion, got %T", call.Args[0])
	}
	if id, ok := conv.Fun.(*ast.Ident); !ok || id.Name != "int64" {
		t.Fatalf("FormatInt's value must convert through int64 (width law), got %v", conv.Fun)
	}
	inner, ok := conv.Args[0].(*ast.CallExpr)
	if !ok {
		t.Fatalf("int64() must wrap math.Ceil of whole seconds, got %T", conv.Args[0])
	}
	isel, ok := inner.Fun.(*ast.SelectorExpr)
	if !ok {
		t.Fatalf("math.Ceil expected, got %T", inner.Fun)
	}
	ipkg, ok := isel.X.(*ast.Ident)
	if !ok || ipkg.Name != "math" || isel.Sel.Name != "Ceil" {
		t.Fatalf("the seconds must come from math.Ceil (round-up law), got %s.%s", pkgName(isel.X), isel.Sel.Name)
	}
	if len(inner.Args) != 1 {
		t.Fatalf("math.Ceil takes one argument, got %d", len(inner.Args))
	}
	lit, ok := call.Args[1].(*ast.BasicLit)
	if !ok || lit.Kind != token.INT || lit.Value != "10" {
		t.Fatalf("FormatInt's base must be the literal 10, got %v", call.Args[1])
	}
}

// pkgName renders the receiver of a selector for the failure messages above.
func pkgName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return "?"
}
