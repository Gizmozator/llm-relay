# Deployment

`deploy/` ships a sample container-compose stack. Point it at your own registry and
data directory, set `JWT_SECRET` (+ optional bootstrap admin) in the stack `.env`,
and publish a new image version with `make docker-release` (Gitea registry;
the GitHub mirror additionally publishes the same release tags to
`ghcr.io/gizmozator/llm-relay` automatically on `v*` tags). That
target cross-builds a multi-arch manifest (`linux/amd64` + `linux/arm64` by
default, override with `PLATFORMS=…`), tags it with your `VERSION=…` **and**
`:latest`, and pushes both in one step via BuildKit — the Go binary is a
static cross-compile, so no emulation is needed. Because publishing is
irreversible, the target refuses a `dev`, `-dirty` or empty `VERSION`
(the stamps a dirty or tag-less tree produces): pass an explicit clean tag
(`make docker-release VERSION=v0.2.0`) or `FORCE=1` to override. The first
run auto-creates a `docker-container` buildx builder (`BUILDER=…` to name
it); a pre-existing builder with a different driver fails fast.
`make docker-build` remains the fast single-arch local build for
development.

Every binary carries its build version: `make build` stamps it with
`git describe --tags --always --dirty` (`-ldflags "-X main.version=…"`), and
`make docker-build` / `make docker-release` pass the same stamp (or the
release `VERSION=…`) into the image build via `--build-arg VERSION=…`;
`make docker-up` passes it through the compose `build.args` (the Makefile
exports `VERSION`) — the `.git` dir is not in the Docker build context, so
the version cannot be derived inside the image. **The image tag and the version the binary reports
are the same string**: `docker-release` tags the image `:<stamp>` and stamps
the binary with it. An unstamped build falls back to the Go build-info
module version, then to `dev`. The relay reports this version in the
federation handshake (hello/hello_ack), so the admin Federation page's peer
**Version** column and the spoke's **Hub version** card show the version each
side actually runs, and the dashboard topbar shows the relay's own.

**Version awareness.** When a connected instance (spoke, hub or remote
backend) reports a *different* semver version at handshake, the relay logs
one line about it and annotates the Federation page. If a connected
instance runs **newer** than this server — this relay is the outdated one —
the log line is a `VERSION WARNING` and every user sees a red banner under
the topbar until an admin mutes it (Settings → *Warn when this relay is out
of date*). When the update check (below) also knows a newer GitHub release,
that release rides the same red banner as its releases link — the two
version notices escalate into one banner and never stack (#99). Instances
whose versions don't parse as semver (`dev`, bare
shas from untagged builds) are never compared or flagged. Each peer the banner
names carries its **kind** (`hub`/`spoke`/`remote`) beside its name, so a
machine name reads as a machine, not a version hash (#123). That name is
`INSTANCE_NAME` when set; otherwise the hostname, and a Docker short container
ID (a bare 12-hex hostname) falls back to `llm-relay` rather than the
meaningless hex — set `INSTANCE_NAME` on a containerised relay so its peers
show a real name. To cut a release:
`git tag v0.2.0 && git push origin v0.2.0 && make docker-release` — the
Gitea-registry image lands as `:v0.2.0` and `:latest`, and every connected
relay learns the new stamp from the next handshake. Pushing the same tag to
the GitHub mirror fires `.github/workflows/release.yml`: it publishes the
multi-arch image to `ghcr.io/gizmozator/llm-relay` and creates the GitHub
Release the update check (below) discovers. The workflow fires on `v*` tags
and manual dispatch only — ordinary branch pushes never trigger it.

**Update check.** Independently of the federation comparison above, the relay
can tell you when a *newer release of llm-relay itself* is published. Every
`UPDATE_CHECK_INTERVAL` (default 12 h, and once ~30 s after boot) it sends one
anonymous `GET` to GitHub's public "latest release" endpoint for this repo and,
if the release tag is newer than this build's stamp, every user sees a calm
"A new version is available: vX.Y.Z" banner under the topbar (dismissible per
release, so it nags once, not on every page load). If this relay is *also*
outdated versus a connected peer, the notice rides the red outdated banner
instead of stacking a second one — the red alert itself is not user-dismissible
(an admin mutes it in Settings), but a release you dismissed stays hidden even
inside the red banner (#99). Turn it off with
`UPDATE_CHECK=0`. **Privacy:** the check is a single outbound request to
`api.github.com` on that schedule and carries **no instance data** — a generic
`User-Agent`, no version, no identifiers — so it cannot fingerprint your hub;
the answer is held in memory only, never stored, and a failed check is silent
(kept quiet at debug level, never surfaced to users). A `dev`/git-describe/dirty
build never runs the check. For a release to be discoverable it must exist as a
GitHub *Release* — the mirror's `release.yml` creates one per `v*` tag
alongside the image push.

Every non-200 request is mirrored to stdout: a one-line summary (`relay: 499
…` with user, key, model, IP, duration and token counts) and, for streams, a
diagnostic of what the relay saw before the connection died — time to the
upstream's first line, lines/bytes forwarded, keepalives sent, context error.
That distinguishes "the client gave up during a long prefill" from "the
upstream broke mid-generation", and is the line to cross-reference against a
reverse proxy's access log when a 499 appears (the relay cannot see *which*
hop upstream hung up — an app, a tunnel and a proxy all look the same).

## Startup and migrations

The relay applies pending SQL migrations at startup, in filename order, one
transaction each, and only then opens its listeners — so a migration that
rewrites or indexes a large table is a **startup lock**, not a background job.
`usage_log` is the table that grows with traffic (retention caps it), so the size of
your ledger is what a schema change there costs: migration 0047's two partial
federation indexes built in 41 + 47 ms at 300 000 rows and 144 + 169 ms at
1 000 000, adding 1.1 MiB and 3.7 MiB (an un-partialled pair would have added
~17 MiB and ~57 MiB and paid on every insert). Migration 0048's fed-perf overlay
index built in 70 ms at 135 000 rows and 762 ms at 1 500 000 (about 0.5 us per
row), adding ~12 % to the file. Startup logs one line per
migration applied (`migration applied: 0047_fed_usage_indexes.sql`); the cost
scales with the rows you keep, so a box with ten times that history should
expect a second or two of extra startup before its listeners open. A second
process may boot against the same file and waits its turn behind that lock,
but its patience is bounded by the DSN's `busy_timeout(5000)`
(`internal/db/db.go`): a migration that holds the write lock past five seconds
makes the other process's writes fail with `SQLITE_BUSY` rather than merely
wait. At the measured build rate that ceiling is around 10 million `usage_log`
rows — a box with years of history and retention off does reach it, and there a
restart racing your own boot is refused rather than queued. If that is your box,
stop the old process before starting the new one. `audit_log` is the other table
that never shrinks — it is
append-only by design, the tamper-evidence trail
([audit-log.md](../workflows/audit-log.md)) — but it records one row per state
change, not one per request, so it never dominates a migration.

## SQLite durability

The relay opens its database with `PRAGMA synchronous=NORMAL` (the DSN in
`internal/db/db.go`). SQLite's own default is `FULL`, which flushes the WAL to
the storage device at **every commit that wrote anything**. Until #193 the relay
committed at least twice per proxied request — the usage row, then the key's
last-used touch — and every guard-checked write transaction pays it too, so on
storage where a flush costs anything that fsync was the ceiling on the usage
recorder's drain rate, and a recorder that falls behind fills its buffer and
starts dropping usage rows. The recorder now batches up to 64 events into one
commit, so what this pragma skips is one flush per batch instead of two per
request. `NORMAL` keeps the same WAL and flushes only when SQLite checkpoints
it (every 1000 WAL pages ≈ 4 MiB by default, and once when the last connection
closes). On the maintainer's NVMe box that moved the usage write path from
~1 000 to ~11 000 requests/s and a fresh 47-migration startup from 84 ms to
35 ms; on a tmpfs scratch directory the difference was zero, because an fsync
there costs nothing. **How much this buys you is a property of your storage, not
of this change** — slow or non-battery-backed storage gains the most, a
battery-backed array close to nothing.

**What the trade-off is.** A process crash, a `SIGKILL`, an OOM kill, a
container restart or a clean shutdown loses **nothing**: the bytes are already
handed to the operating system, which writes them to the device regardless of
`synchronous`. The database also cannot corrupt — WAL's crash safety does not
depend on `FULL`. What can be lost is the set of transactions written **since
the last WAL checkpoint**, and only if the **machine itself** goes down: an OS
crash, a power cut, a hard reset, a hypervisor losing the VM. On this relay
those transactions are billing and fairness records — the usage rows that fit
in the last ~4 MiB of WAL, and the `last_used` stamps alongside them. That is
**on the order of a few hundred requests**, not a few thousand, because WAL
frames are page-granular rather than row-granular: a commit rewrites every dirty
page it touched instead of appending the row's own bytes, so a one-row commit
costs far more WAL than the row is worth. Measured on the schema this relay
migrates to, one request's two commits grow the WAL by ~26 KiB, so a ~4 MiB
checkpoint interval holds roughly 150–200 requests. (The ~4 MiB assumes
checkpoints actually run: a long-lived read snapshot — a large usage export —
pins the WAL's read mark, so WAL and loss window can both grow past the
threshold while such a reader is open.) What is lost is bounded and clean: those
rows are gone, not wrong — no row is half-written, no ledger is left
inconsistent, and everything checkpointed before the event is intact.

**How to check the value.** `synchronous` is PER-CONNECTION state: it lives in
the connection handle, not in the database file. So the obvious command —
`sqlite3 relay.db 'PRAGMA synchronous'` from a shell — prints `2` (FULL) and
tells you nothing about the relay: that is the CLI's own connection reporting
its own default, and an operator who trusts it will conclude the DSN did nothing.
(`journal_mode` is the opposite case — WAL is recorded in the file, so the CLI
does report `wal`.) The relay's value is observable only from inside the relay's
own connection, which is what `internal/db/pragma_test.go` does: it reads
`PRAGMA synchronous` back off every pooled connection the pool hands out, so a
future DSN edit cannot silently change it.

**Getting `FULL` back.** This is a deliberate choice, not an oversight, and it is
WAL's standard pairing — but it is not irreversible. The supported way to restore
per-commit durability is to edit the DSN in `internal/db/db.go`,
`_pragma=synchronous(NORMAL)` → `_pragma=synchronous(FULL)`, and rebuild: the
value is fixed there and has no configuration flag, so it takes a new binary (and
the test pin above asserts `NORMAL`, so a private rebuild that flips it updates
the pin too). The no-rebuild route is storage: a device or array with a
persistent, battery-backed write cache makes the fsync cheap and gives the same
guarantee from the other side, which is the better answer for a deployment that
needs per-commit durability at full write throughput.

## Common tasks

| task | command |
|---|---|
| list all targets | `make` |
| build binary / web dashboard | `make build` / `make web` |
| full check (fmt + vet + tests) | `make ci` (selective `-race`, see note below) |
| full `-race` sweep (nightly / pre-release) | `make ci-full-race` |
| run locally | `make run` (relay `:PORT`, dashboard `:ADMIN_PORT`) |
| build container | `make docker-build` |
| start / stop local stack | `make docker-up` / `make docker-down` |
| publish container image | `make docker-release VERSION=vX.Y.Z` (tags `:vX.Y.Z` + `:latest`; a `dev`/`-dirty`/empty stamp is refused unless `FORCE=1`) |
| refresh the vendored dashboard stylesheet | `make css` (no-op unless upstream changed — see note below) |
| federation e2e (manual, localhost 18xxx) | `scripts/e2e-federation.sh` |

`make web` starts by running `make css`, which refreshes the vendored
design-system file `web/src/base.css` from the style host (https-only, pinned by
sha256). That committed copy is kept **pristine**: this project's own tweaks to
the design system live in `web/src/base-overrides.css`, imported after it, so a
rebuild can never lose them (#156). A plain `make css` on an up-to-date tree
writes nothing; if the fetched file differs from the committed one the target
refuses and prints the diff instead of overwriting — land a deliberate upstream
change with `make css CSS_ACCEPT_DIFF=1`. Details:
`docs/workflows/conventions.md` → Vendored CSS.

`make ci` runs `-race` on the packages whose tests exercise shared state
from goroutines (fed, admission, proxy, remote, store, ratelimit — fed
always alone first, see the Makefile note); every other package still runs
in full, just without instrumentation. That
plus a test-only bcrypt cost (production hashing is unchanged) cut a cold
run from ~8 min to a fraction of it. The complete sweep — every package
under `-race` — is `make ci-full-race`: run it nightly and before releases.
The only workflow file in the repo (`.github/workflows/release.yml`) publishes
release images on `v*` tags — it runs no tests — so the nightly full-race
sweep stays an operator habit (a cron or systemd timer running
`make ci-full-race`), not automation.
