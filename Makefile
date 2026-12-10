# llm-relay — every build/run/test entry point lives here.
# Recipe lines below use real tab characters; keep them that way.

# --- local, machine-specific overrides (gitignored) --------------------
# Create local.mk to point builds at a private registry / style host without
# committing the host (see local.mk.example). Committed defaults below are the
# public ghcr image; local.mk uses ?= so an explicit env var still wins.
-include local.mk

IMAGE    ?= ghcr.io/gizmozator/llm-relay:latest
NAME     ?= llm-relay
PORT     ?= 8080
ADMIN_PORT ?= 8081
BIN      ?= llm-relay
REGISTRY ?= ghcr.io/gizmozator/llm-relay
VERSION  ?= $(GIT_DESC)

# Build stamp for the binary (main.version, shown to federation peers on the
# Federation page): git describe when this is a git checkout, "dev" otherwise
# (tarball builds without history). The Dockerfile cannot derive it — .git is
# not in the build context — so the docker targets pass it as a build-arg.
GIT_DESC := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

# Export so child processes see these. Make variables are NOT exported by
# default, and `docker compose` is a child process rather than a sub-make:
# without this, `make docker-up PORT=9100` is silently ignored and the compose
# default is used instead. VERSION is exported so `make docker-up` stamps the
# composed image with the same build stamp as `make build` (the compose build
# block reads it via `args: VERSION:`).
export PORT
export ADMIN_PORT
export IMAGE
export VERSION

.DEFAULT_GOAL := help

# ------------------------------------------------------------------ local

help: ## list all targets
	@awk 'BEGIN{FS=":.*## "} /^[a-zA-Z0-9_.-]+:.*## /{printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## build the static binary -> $(BIN)
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(GIT_DESC)" -o $(BIN) ./cmd/$(BIN)

# Shared design system (base-styles repo). web/src/base.css is vendored and
# committed; refresh with `make css`. The Docker web stage copies it from the
# build context, so no network access to Gitea is needed there. The vendored
# copy is kept pristine — this project's own tweaks to it live in
# web/src/base-overrides.css, imported after it (see the css target below, #156).
BASE_STYLES_TAG ?= v1.0.0
BASE_STYLES_REPO ?= styles.example.com/base-styles
BASE_STYLES_URL := https://$(BASE_STYLES_REPO)/raw/tag/$(BASE_STYLES_TAG)
# sha256 of the upstream base.css at BASE_STYLES_TAG. The vendored CSS ships
# inside the dashboard bundle (web/dist + go:embed), so the fetch is https-only
# AND the payload must match this digest before anything is replaced — a
# network-position attacker or a redirecting style host cannot inject CSS that
# ships to every user. Set the pin in local.mk (or pass BASE_STYLES_SHA256=...);
# the recipe refuses to fetch without it and prints the observed digest on a
# mismatch, so a deliberate upstream bump is a one-line pin update.
BASE_STYLES_SHA256 ?=
# Bare home host (first path segment of the repo, minus a leading "gitea.") —
# used only by the css scrub gate below, so the real domain is never spelled here.
BASE_STYLES_HOME := $(word 1,$(subst /, ,$(BASE_STYLES_REPO:gitea.%=%)))

# Set CSS_ACCEPT_DIFF=1 to let `make css` land a deliberate upstream change
# (the guard below otherwise refuses any difference from the committed copy).
CSS_ACCEPT_DIFF ?=

# Public-repo rule (AGENTS.md): the upstream header names the bare home domain;
# re-apply the scrubbed provenance line after every fetch so a refresh never
# reintroduces it (matches the scrub in 3afb222). Fetch+verify+scrub+validate
# run on a temp file so a failed gate leaves the committed copy untouched, and
# every failure path removes the temp files (a leftover .tmp is the UNSCRUBBED
# upstream copy — it must never sit in the tree). Four gates: the fetched
# bytes must match BASE_STYLES_SHA256, the scrub must have matched, the
# fetched file must not name the bare home host (derived from BASE_STYLES_REPO
# — the bare form is never spelled in this file), and the result must equal the
# committed copy.
#
# The last gate is the #156 rule: web/src/base.css is vendored PRISTINE, so a
# fetched file that differs from it is a visible event, never a silent
# overwrite. Hand edits do not live in this file any more — the dashboard's own
# tweaks to the design-system core belong in web/src/base-overrides.css, which
# `make css` never touches and which main.tsx imports right after base.css (see
# docs/workflows/conventions.md → Vendored CSS). So a plain `make css` on an
# up-to-date tree is a no-op; a difference means either a hand edit crept into
# the vendored file (move it to base-overrides.css) or upstream really changed
# (review the printed diff, then re-run with CSS_ACCEPT_DIFF=1 and commit it).
css: ## Fetch shared base.css from base-styles (requires the BASE_STYLES_SHA256 pin)
	@[ -n '$(BASE_STYLES_SHA256)' ] || { echo 'css: BASE_STYLES_SHA256 is not set — pin the sha256 of the upstream base.css (in local.mk, or BASE_STYLES_SHA256=<hex> make css)'; exit 1; }
	@rm -f web/src/base.css.tmp web/src/base.css.new
	curl -fsSL --proto '=https' --tlsv1.2 $(BASE_STYLES_URL)/base.css -o web/src/base.css.tmp || { rm -f web/src/base.css.tmp web/src/base.css.new; exit 1; }
	@printf '%s  %s\n' '$(BASE_STYLES_SHA256)' web/src/base.css.tmp | sha256sum -c - >/dev/null || { echo "css: fetched base.css does not match BASE_STYLES_SHA256 (observed $$(sha256sum web/src/base.css.tmp | cut -d' ' -f1)) — update the pin only if the upstream change was deliberate"; rm -f web/src/base.css.tmp web/src/base.css.new; exit 1; }
	sed 's|^   Shared design-system core.*$$|   Shared design-system core, vendored from the base-styles repo.|' web/src/base.css.tmp > web/src/base.css.new
	@grep -q 'vendored from the base-styles repo' web/src/base.css.new || { rm -f web/src/base.css.tmp web/src/base.css.new; echo 'css: provenance scrub did not match the fetched header — update the sed rule'; exit 1; }
	@! grep -q '$(BASE_STYLES_HOME)' web/src/base.css.new || { rm -f web/src/base.css.tmp web/src/base.css.new; echo 'css: fetched file still names the home host — scrub missed'; exit 1; }
	@if cmp -s web/src/base.css web/src/base.css.new 2>/dev/null; then \
		rm -f web/src/base.css.tmp web/src/base.css.new; \
		echo 'css: web/src/base.css already matches upstream — nothing to write'; \
	elif [ ! -f web/src/base.css ] || { [ -n '$(CSS_ACCEPT_DIFF)' ] && [ '$(CSS_ACCEPT_DIFF)' != '0' ]; }; then \
		mv web/src/base.css.new web/src/base.css && rm -f web/src/base.css.tmp; \
		echo 'css: wrote web/src/base.css — review the diff and commit it (upstream content, not hand edits)'; \
	else \
		echo 'css: REFUSING to overwrite web/src/base.css — the fetched file differs from the committed copy.'; \
		echo '     base.css is vendored pristine (#156): local edits belong in web/src/base-overrides.css,'; \
		echo '     so this diff is either a hand edit to move out of it, or a deliberate upstream bump.'; \
		echo '     To land an upstream bump: review the diff, then re-run with CSS_ACCEPT_DIFF=1 and commit.'; \
		echo '     --- committed (<) vs fetched (>) ---'; \
		diff -u web/src/base.css web/src/base.css.new | head -60; \
		rm -f web/src/base.css.tmp web/src/base.css.new; exit 1; \
	fi

web: css ## build the web dashboard -> web/dist (Docker build does this automatically)
	cd web && npm ci && npm run build

# Ticket #32: internal/fed runs as its own step, alone, before the rest. Its
# convergence waits flake when every other package's tests share the box with
# it (CI: the suite stretched to 120-135 s under parallel load and waits blew
# at ~3 s while the identical tree passed standalone in 0.3 s). Running it
# first — with no other test binary competing — removes the contention at the
# source; the remaining packages then run concurrently as before, minus fed.
# Same -race, same package set, same `make ci` semantics; a fed failure stops
# the run before the rest (fail fast).
#
# The isolated package is named ONCE (FED_PKG) and the rest-list is derived
# from it, so the two cannot drift. The guard fails LOUD when the derivation
# yields an empty list: an unquoted empty list would degrade `go test -race`
# to the root package ("no test files", exit 0) — a green CI with zero tests.
FED_PKG := ./internal/fed

# Ticket #43 (+ review): selective -race. A cold `make ci` was ~8 min on a
# 32-core box; test-time bcrypt and -race instrumentation were the two
# multipliers. RACE_PKGS is every package whose tests exercise SHARED
# MUTABLE STATE from goroutines — tunnels and goroutine-per-connection hubs
# (fed), the admission queue, proxy streaming/utilization, the remote
# connector channels, the concurrent invite consume (store,
# TestInviteConcurrentDoubleUse) and the Shed in-flight counter
# (ratelimit, TestShed) — those keep -race on every commit. Everything else
# (api and the leaf packages) still RUNS in every `make ci`, just without
# instrumentation; a regression anywhere is caught raced at most one nightly
# later. The full sweep — every package under -race, fed still alone first —
# is `make test-full-race` / `make ci-full-race`: run nightly and before
# releases (see README; the only workflow file this repo carries is the
# ghcr image publish on v* tags — the -race sweep schedule stays an operator
# habit). RACE_PKGS references FED_PKG so the fed-alone rule
# cannot drift from the race list.
#
# #220 re-measured the "should internal/db join the raced set?" question with
# numbers instead of opinions: db under -race costs ~225 s per sweep (its two
# #207 pins own ~190 s of that even after they started sharing one 400k-row
# seed), against ~17 s unraced. Adding db to RACE_PKGS would tax EVERY commit
# ~208 s to move a guarantee the nightly sweep already gives within a day —
# and #221's two full-race-only reds in db are exactly the proof that the
# sweep catches what the selective set defers. Decision: db STAYS OUT.
# Revisit only with new numbers.
RACE_PKGS := $(FED_PKG) ./internal/admission ./internal/proxy ./internal/remote ./internal/store ./internal/ratelimit

# #220 review round 3 — scheduling fix for the post-merge writer-pin red.
# 461df9de's raced||plain overlap let internal/db's PLAIN phase run beside
# four race-instrumented binaries, and #221's writer pin
# (TestMigrate207IndexBuildSerializesWriters) went RED intermittently with
# contradictory diagnostics at once: a build+commit measuring 191 ms —
# versus the 7.4-7.7 s builds the BUSY arm was pinned on — and one write
# stamped both BEFORE and AFTER the commit. The pin's two-arm logic keys on
# wall-clock stamps milliseconds apart; in plain mode its whole body is
# ~200 ms (warm page cache over the shared 400k-row template), and CPU
# starvation skews each stamp independently. Standalone it is green on every
# tree tried (orchestrator experiments: 2/2 on the merged content, 2/2 on
# wt/220) — load-induced, not a merge regression. Fix: ISOLATED_PKGS runs
# ALONE between the fed phase and the overlap — the #32 pattern applied to
# db's timing-critical plain window (~17 s of critical path, accepted).
# db STAYS OUT of RACE_PKGS (the decision above stands); this isolates its
# SCHEDULING, not its instrumentation. Untaken seams: overlapping the raced
# set with itself (same contention, less gain); isolating every
# timing-sensitive package (the exposure audit found none other failing, and
# each serial phase taxes every commit); dropping the overlap entirely
# (regresses ci 144->164 s to solve one package's problem); pin-side
# hardening (#222/#266 track that, and the pin is not at fault — it is
# correctly strict; the scheduling was the defect). BOTH targets run this
# phase ONE binary at a time: a multi-entry list passed bare to `go test`
# would run its members concurrently via go's -p bound, silently breaking
# the ALONE contract (round 4, OCR [5]).
ISOLATED_PKGS := ./internal/db

# Shared package-set preamble for BOTH test targets — ONE normalization for
# one contract (review #43): go list prints MODULE paths
# (llm-relay/internal/…), so the ./-style FED_PKG/RACE_PKGS become module
# paths here and only here; both targets then exclude with the same
# grep -vFx "$$fed" exact-line match.
PKGSETS_SH := mod="$$(go list -m)"; fed="$$mod/$(patsubst ./%,%,$(FED_PKG))"; all="$$(go list ./...)"

# The #32 contract holds in BOTH test targets: fed runs alone, first, under
# -race; .NOTPARALLEL stays. The guards go beyond non-emptiness (review #43):
# every declared FED_PKG/ISOLATED_PKGS/RACE_PKGS entry must EXIST in the
# module (a renamed/mistyped path fails LOUD instead of silently shrinking a
# set), and fed+isolated+raced+plain must PARTITION the package list
# (nothing lost, nothing double-counted) — matching the guard's own message.
# #269 hardening — FAILURE paths only; the green run is byte-identical:
# the two mktemp calls are checked (under set -eu a failed command
# substitution used to kill the recipe SILENTLY, before the log trap even
# existed — and the second failure orphaned the first log file), and an
# overlap-phase failure now NAMES both sets' non-zero statuses before the
# combined exit (precedence unchanged, race-first — the note is what stops
# a plain-set regression from hiding behind the race-detector's status).
test: ## run unit tests (selective -race; test-full-race for the full sweep)
	set -eu; \
	$(PKGSETS_SH); \
	printf '%s\n' "$$all" | grep -qxF "$$fed" || { echo "make test: FED_PKG '$(FED_PKG)' is not a package of this module — fix the Makefile"; exit 1; }; \
	race_pkgs=""; for r in $(patsubst ./%,%,$(RACE_PKGS)); do race_pkgs="$$race_pkgs $$mod/$$r"; done; \
	for r in $$race_pkgs; do \
	  printf '%s\n' "$$all" | grep -qxF "$$r" || { echo "make test: RACE_PKGS entry '$$r' is not a package of this module — a renamed/mistyped path would silently shrink the raced set; fix the Makefile"; exit 1; }; \
	done; \
	iso_pkgs=""; for r in $(patsubst ./%,%,$(ISOLATED_PKGS)); do iso_pkgs="$$iso_pkgs $$mod/$$r"; done; \
	for r in $$iso_pkgs; do \
	  printf '%s\n' "$$all" | grep -qxF "$$r" || { echo "make test: ISOLATED_PKGS entry '$$r' is not a package of this module — fix the Makefile"; exit 1; }; \
	  case " $$race_pkgs " in *" $$r "*) echo "make test: '$$r' is declared both ISOLATED_PKGS and RACE_PKGS — ambiguous scheduling (alone vs overlapped); fix the Makefile"; exit 1;; esac; \
	done; \
	go test -race $$fed; \
	if [ -n "$$iso_pkgs" ]; then for p in $$iso_pkgs; do go test "$$p"; done; fi; \
	race_rest=""; plain=""; \
	for p in $$(printf '%s\n' "$$all" | grep -vFx "$$fed"); do \
	  case " $$iso_pkgs " in *" $$p "*) continue ;; esac; \
	  case " $$race_pkgs " in \
	    *" $$p "*) race_rest="$$race_rest $$p" ;; \
	    *) plain="$$plain $$p" ;; \
	  esac; \
	done; \
	[ -n "$$race_rest" ] || { echo "make test: RACE_PKGS derivation left NO race packages — refusing to pass CI with zero raced tests"; exit 1; }; \
	[ -n "$$plain" ] || { echo "make test: plain derivation left NO packages — refusing to pass CI with zero tests"; exit 1; }; \
	n_all=$$(printf '%s\n' "$$all" | wc -l); \
	set -- $$race_rest; n_race=$$#; \
	set -- $$plain; n_plain=$$#; \
	set -- $$iso_pkgs; n_iso=$$#; \
	set -- $$race_pkgs; n_declared=$$#; \
	[ $$((n_race + n_plain + n_iso + 1)) -eq $$n_all ] || { echo "make test: fed+isolated+raced+plain do not partition the package list (all=$$n_all fed=1 isolated=$$n_iso raced=$$n_race plain=$$n_plain) — a package was lost or double-counted; refusing a partial run"; exit 1; }; \
	[ $$n_race -eq $$((n_declared - 1)) ] || { echo "make test: raced set lost a declared package (declared=$$n_declared incl. fed, found=$$n_race besides fed)"; exit 1; }; \
	race_log=$$(mktemp) || { echo "make test: mktemp failed for the raced-set log — cannot proceed"; exit 1; }; \
	plain_log=$$(mktemp) || { rm -f "$$race_log"; echo "make test: mktemp failed for the plain-set log — cannot proceed"; exit 1; }; \
	trap "rm -f $$race_log $$plain_log" EXIT; \
	go test -race $$race_rest >"$$race_log" 2>&1 & race_pid=$$!; \
	go test $$plain >"$$plain_log" 2>&1 & plain_pid=$$!; \
	st_race=0; st_plain=0; \
	wait "$$race_pid" || st_race=$$?; \
	wait "$$plain_pid" || st_plain=$$?; \
	echo "--- raced set ($$race_rest) ---"; cat "$$race_log"; \
	echo "--- plain set ($$plain) ---"; cat "$$plain_log"; \
	if [ "$$st_race" -ne 0 ] || [ "$$st_plain" -ne 0 ]; then \
	  if [ "$$st_race" -ne 0 ]; then echo "make test: raced set exited non-zero (status $$st_race)"; fi; \
	  if [ "$$st_plain" -ne 0 ]; then echo "make test: plain set exited non-zero (status $$st_plain)"; fi; \
	fi; \
	[ "$$st_race" -eq 0 ] || exit "$$st_race"; \
	exit "$$st_plain"

# #220: THREE ordered phases, quiet-then-overlapped: (1) fed alone under
# -race (#32); (2) ISOLATED_PKGS alone, plain (review round 3: db's #207
# writer pin runs on a ~200 ms plain-mode body whose millisecond-apart
# stamps skew under CPU contention — it gets fed's treatment); (3) the raced
# and plain sets — DISJOINT package lists — concurrently, each buffered to
# its own log and printed in order (raced first) so a failure dump stays
# readable, failing the target if either fails. Nothing timing-critical ever
# overlaps anything; the overlap is strictly between phase-3's two sets. The
# headroom claim is CALIBRATED, not absolute: measured on the 32-core dev box
# both phases fit side by side with room to spare; a smaller runner may slow
# the overlap's wall-clock but never its correctness — the timing-critical
# packages are isolated by design, so contention can cost speed, never flip a
# pin. (.NOTPARALLEL below keeps `make -j ci` from stepping on all three.)

# test-full-race — every package under -race in the SAME quiet-then-rest order
# as `test`: both targets honour ISOLATED_PKGS (round 4 closed the gap — the
# nightly used to run db's timing-critical writer pin beside every raced
# binary, while the RACE_PKGS record cites "#221's two full-race-only reds in
# db" as its rationale). Phases: fed alone → each ISOLATED pkg alone,
# sequentially (one binary at a time) → the rest concurrently under go's own
# -p bound, with the rest EXCLUDING the isolated entries so nothing runs
# twice. Nightly gate. Cost: db's raced window (~219 s) becomes serial
# instead of hiding inside the pool — nightly 330 s -> 403 s (+73 s,
# measured round 4); accepted.
# #269 hardening — FAILURE paths only; the green run is byte-identical:
# the two rest-exclusion substitutions tolerate grep's select-nothing exit
# (that status used to propagate out of the assignment and kill the recipe
# SILENTLY under set -eu, before the friendly guard could speak), and the
# guard now names BOTH exclusions — blaming only fed was wrong whenever the
# isolated set did the emptying. An ISOLATED_PKGS entry equal to FED_PKG is
# refused outright: symmetry with the test target's ambiguity checks — the
# fed phase already runs it alone, and the exclusions below would otherwise
# HIDE the double-scheduling instead of reporting the misconfiguration.
test-full-race: ## run ALL unit tests with -race (nightly / pre-release sweep)
	set -eu; \
	$(PKGSETS_SH); \
	printf '%s\n' "$$all" | grep -qxF "$$fed" || { echo "make test-full-race: FED_PKG '$(FED_PKG)' is not a package of this module — fix the Makefile"; exit 1; }; \
	iso_pkgs=""; for r in $(patsubst ./%,%,$(ISOLATED_PKGS)); do iso_pkgs="$$iso_pkgs $$mod/$$r"; done; \
	for r in $$iso_pkgs; do \
	  printf '%s\n' "$$all" | grep -qxF "$$r" || { echo "make test-full-race: ISOLATED_PKGS entry '$$r' is not a package of this module — fix the Makefile"; exit 1; }; \
	  [ "$$r" != "$$fed" ] || { echo "make test-full-race: '$$r' is declared both ISOLATED_PKGS and FED_PKG — ambiguous scheduling (fed-alone vs isolated-alone, the same binary would run twice nightly); fix the Makefile"; exit 1; }; \
	done; \
	rest="$$all"; \
	for r in $$iso_pkgs; do rest=$$(printf '%s\n' "$$rest" | grep -vFx "$$r") || true; done; \
	rest="$$(printf '%s\n' "$$rest" | grep -vFx "$$fed")" || true; \
	[ -n "$$rest" ] || { echo "make test-full-race: excluding $$fed and the isolated set left NO packages — refusing to pass CI with zero tests"; exit 1; }; \
	go test -race $$fed; \
	if [ -n "$$iso_pkgs" ]; then for p in $$iso_pkgs; do go test -race "$$p"; done; fi; \
	go test -race $$rest

# Ticket #32 review: `make -j ci` must not overlap steps — vet compiling the
# whole tree (or the second test step) next to the isolated fed run
# reintroduces exactly the CPU starvation this split exists to remove.
.NOTPARALLEL:

test-js: ## run web unit tests (node --test on *.test.ts)
	@find web/src -name '*.test.ts' | grep -q . || { echo "test-js: no web tests"; exit 0; }
	cd web && node --test "src/**/*.test.ts"

# scan2 #1 + ocr round: web/dist is COMMITTED (go:embed needs it on a fresh
# clone), so a dashboard change that skips `make web` ships a stale bundle
# silently — the binary embeds the old UI and nothing goes red. The gate
# triggers when the working tree touches web BUILD inputs (web/src/**,
# web/public/** — vite copies publicDir verbatim into dist — the html shell,
# the npm manifests, the vite/ts config) and VERIFIES by content: it rebuilds
# into a temp dir and diffs against the committed web/dist. Content (not
# "dist changed") is the honest check both ways: a legitimate source change
# that rebuilds a byte-identical bundle passes (vite output is content-
# hashed), and a touched-but-not-rebuilt dist does not. web/src/**/*.test.ts
# are NOT build inputs (node --test only) and are excluded — a test-only
# commit must not trip the gate. The trigger ALSO covers HEAD against its
# first parent (#142): a commit that changes web sources but ships a stale
# web/dist leaves a clean working tree, so the working-tree diff alone never
# fires and the stale bundle passes ci — exactly how #140's round-1 commit
# slipped through. On a merge the first parent is the branch that was merged
# INTO, so the diff is the incoming change set. When npm or the installed
# deps are missing the build cannot run, so the check says so and skips
# rather than blocking on an unverifiable tree. A tree with no git checkout
# (tarball build) or no commits yet has nothing to compare — it passes.
web-fresh: ## fail if the committed web/dist does not match a fresh build of the changed web sources
	@set -eu; \
	git rev-parse --git-dir >/dev/null 2>&1 || exit 0; \
	git rev-parse HEAD >/dev/null 2>&1 || exit 0; \
	changed=$$( { git diff --name-only HEAD^ HEAD 2>/dev/null || true; git diff --name-only HEAD; git ls-files --others --exclude-standard; } | sort -u); \
	src=$$(printf '%s\n' "$$changed" | grep -E '^web/(src/|public/|index\.html|package[^/]*\.json|vite\.config\.|tsconfig)' | grep -vE '\.test\.tsx?$$' || true); \
	[ -n "$$src" ] || exit 0; \
	command -v npm >/dev/null 2>&1 || { echo "web-fresh: web sources changed but npm is unavailable — cannot verify the bundle, skipping"; exit 0; }; \
	[ -d web/node_modules ] || { echo "web-fresh: web sources changed but web/node_modules is missing (cd web && npm ci) — cannot verify the bundle, skipping"; exit 0; }; \
	echo "web-fresh: web sources changed — rebuilding the bundle to verify web/dist (slow)..."; \
	out=$$(mktemp -d); trap 'rm -rf "$$out"' EXIT; \
	( cd web && npm run build -- --outDir "$$out" --emptyOutDir ) || { echo "web-fresh: the web build itself failed — fix that first"; exit 1; }; \
	if diff -r web/dist "$$out" >/dev/null 2>&1; then exit 0; fi; \
	echo "web-fresh: web sources changed and web/dist does not match a fresh build — run 'make web' and commit the bundle:"; \
	printf '%s\n' "$$src" | sed 's/^/  /'; exit 1

vet: ## go vet
	go vet ./...

fmt: ## format the tree
	gofmt -w .

fmt-check: ## fail if anything is unformatted
	@test -z "$$(gofmt -l .)" || { echo "unformatted files:"; gofmt -l .; exit 1; }

lint: vet fmt-check ## static checks (vet + format)

run: build ## run locally: relay on :$(PORT), dashboard on :$(ADMIN_PORT)
	PORT=$(PORT) ADMIN_PORT=$(ADMIN_PORT) ./$(BIN)

watch: build ## rebuild+restart on change (needs air: go install github.com/air-verse/air@latest)
	air

ci: fmt-check vet web-fresh test test-js ## everything a commit must pass (selective -race)
ci-full-race: fmt-check vet web-fresh test-full-race test-js ## full -race sweep of every package (nightly / pre-release)

clean: ## remove build artifacts
	rm -f $(BIN)
	go clean -testcache

# ------------------------------------------------------------------ docker

docker-build: ## build the container image locally for the host arch ($(IMAGE))
	docker build -t $(IMAGE) --build-arg VERSION=$(VERSION) .

# Multi-arch release needs a container-driver builder (the default `docker`
# driver cannot emit a multi-platform manifest). PLATFORMS is the common
# server/SBC set; override with `make docker-release PLATFORMS=linux/amd64`.
PLATFORMS ?= linux/amd64,linux/arm64
BUILDER   ?= llm-relay-xbuild

dockerx-setup: ## create the multi-arch buildx builder once (docker-container driver)
	docker buildx inspect $(BUILDER) >/dev/null 2>&1 \
	  || docker buildx create --name $(BUILDER) --driver docker-container --bootstrap
	# Existence is not enough: a builder left over with the default `docker`
	# driver cannot emit multi-platform manifests, and the release build would
	# fail late with a confusing error. Fail fast with the fix instead.
	@docker buildx inspect $(BUILDER) 2>/dev/null | grep -Eq '^Driver:[[:space:]]*docker-container$$' \
	  || { echo "dockerx-setup: builder '$(BUILDER)' exists but is not a docker-container driver — run 'docker buildx rm $(BUILDER)' and re-run"; exit 1; }

docker-release: dockerx-setup ## cross-build $(PLATFORMS) + push :$(VERSION) and :latest (refuses dev/-dirty/empty VERSION; FORCE=1 to override)
	# Publishing is irreversible, so a default stamp is not enough: `dev`
	# (no git checkout), a `-dirty` stamp (uncommitted work) or an empty
	# VERSION would push unreviewed code to :latest. Require an explicit
	# clean tag (VERSION=vX.Y.Z) or an explicit FORCE=1 to override.
	@case "$(VERSION)" in \
	  ""|dev|*-dirty) \
	    if [ -z '$(FORCE)' ]; then \
	      echo "docker-release: refusing to publish VERSION='$(VERSION)' — pass an explicit clean tag (VERSION=vX.Y.Z) or FORCE=1 to override"; \
	      exit 1; \
	    fi ;; \
	esac
	docker buildx build --builder $(BUILDER) --platform $(PLATFORMS) \
	  -t $(REGISTRY):$(VERSION) -t $(REGISTRY):latest \
	  --build-arg VERSION=$(VERSION) --push .

docker-up: ## start the stack detached
	docker compose up -d --build

docker-down: ## stop the stack
	docker compose down

docker-logs: ## follow logs
	docker compose logs -f

docker-shell: ## shell in the running container (NOT available: the runtime image is scratch)
	@echo "docker-shell: the runtime image is 'scratch' — it contains no sh/bash, so this can never work."
	@echo "Switch the runtime stage to gcr.io/distroless/base if you need a shell."
	@exit 1

docker-clean: ## stop and remove containers, network, volumes
	docker compose down -v --remove-orphans
