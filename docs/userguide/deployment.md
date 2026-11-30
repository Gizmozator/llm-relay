# Deployment

`deploy/` ships a sample container-compose stack. Point it at your own registry and
data directory, set `JWT_SECRET` (+ optional bootstrap admin) in the stack `.env`,
and publish a new image version with `make docker-release` (Gitea registry;
the GitHub mirror additionally publishes the same release tags to
`ghcr.io/gizmozator/llm-relay` automatically on `v*` tags). That
target cross-builds a multi-arch manifest (`linux/amd64` + `linux/arm64` by
default, override with `PLATFORMS=…`), tags it with the git stamp (or your
`VERSION=…`) **and** `:latest`, and pushes both in one step via BuildKit —
the Go binary is a static cross-compile, so no emulation is needed. The
first run auto-creates a `docker-container` buildx builder (`BUILDER=…` to
name it). `make docker-build` remains the fast single-arch local build for
development.

Every binary carries its build version: `make build` stamps it with
`git describe --tags --always --dirty` (`-ldflags "-X main.version=…"`), and
`make docker-build` / `make docker-release` pass the same stamp (or the
release `VERSION=…`) into the image build via `--build-arg VERSION=…` — the
`.git` dir is not in the Docker build context, so the version cannot be
derived inside the image. **The image tag and the version the binary reports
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
of date*). Instances whose versions don't parse as semver (`dev`, bare
shas from untagged builds) are never compared or flagged. To cut a release:
`git tag v0.2.0 && git push origin v0.2.0 && make docker-release` — the
image lands as `:v0.2.0` and `:latest`, and every connected relay learns
the new stamp from the next handshake.

Every non-200 request is mirrored to stdout: a one-line summary (`relay: 499
…` with user, key, model, IP, duration and token counts) and, for streams, a
diagnostic of what the relay saw before the connection died — time to the
upstream's first line, lines/bytes forwarded, keepalives sent, context error.
That distinguishes "the client gave up during a long prefill" from "the
upstream broke mid-generation", and is the line to cross-reference against a
reverse proxy's access log when a 499 appears (the relay cannot see *which*
hop upstream hung up — an app, a tunnel and a proxy all look the same).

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
| publish container image | `make docker-release` (tags `:<git-stamp>` + `:latest`; `VERSION=x.y.z` to name it) |
| federation e2e (manual, localhost 18xxx) | `scripts/e2e-federation.sh` |

`make ci` runs `-race` on the packages whose tests exercise shared state
from goroutines (fed, admission, proxy, remote, store, ratelimit — fed
always alone first, see the Makefile note); every other package still runs
in full, just without instrumentation. That
plus a test-only bcrypt cost (production hashing is unchanged) cut a cold
run from ~8 min to a fraction of it. The complete sweep — every package
under `-race` — is `make ci-full-race`: run it nightly and before releases.
This repo has no CI workflow file, so the nightly is an operator habit (a
cron or systemd timer running `make ci-full-race`), not automation.
