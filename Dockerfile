# llm-relay — multi-stage build: static Go binary on a minimal runtime.
# No `# syntax=` directive on purpose: it forces a network fetch of the BuildKit
# frontend image and breaks offline builds. The built-in frontend is enough.

# ---------- web dashboard ----------
# Pinned to $BUILDPLATFORM: the SPA output is architecture-independent static
# files, so this stage always runs on the native build arch (fast, no QEMU)
# regardless of the target image platform.
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
# The connect-your-server page imports the deploy/ spoke + server templates with
# Vite ?raw (web/src/pages/SetupGuide.tsx reaches ../../../deploy/...), so the
# whole deploy/ tree must be present at that path for the build to resolve them
# — web/ alone is not enough. Copying the dir (not one subdir) keeps new
# templates working without touching the Dockerfile again.
COPY deploy/ /deploy/
RUN npm run build

# ---------- go binary ----------
# Also native ($BUILDPLATFORM): with CGO off, Go cross-compiles to any GOARCH
# from one host, so no target-arch emulation is needed. TARGETOS/TARGETARCH are
# supplied automatically by BuildKit from `docker buildx build --platform=…`;
# a plain single-platform `docker build` leaves them at the host arch.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
ARG TARGETOS
ARG TARGETARCH

# Dependency layer first so code edits do not invalidate the module cache.
# go.sum is copied explicitly (not globbed): the module has required
# dependencies and go.sum is committed, so a missing go.sum must fail the COPY
# loudly — a glob would let the build proceed and `go mod download` record
# unverified hashes instead of checking them.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Fresh SPA build from the web stage wins over whatever dist was committed.
COPY --from=web /web/dist ./web/dist

# CGO off => fully static binary => tiny final image. GOOS/GOARCH follow the
# requested target so one `buildx --platform=linux/amd64,linux/arm64` run
# emits both from a single host.
#
# VERSION is the build stamp the relay reports to federation peers
# (main.version). The .git dir is not in the build context (.dockerignore),
# so it cannot be derived here: `make docker-build` passes git describe and
# `make docker-release` passes the release VERSION. Unstamped builds report
# "dev".
ARG VERSION=dev
ENV CGO_ENABLED=0
RUN GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/llm-relay ./cmd/llm-relay

# ---------- runtime ----------
FROM scratch

COPY --from=build /out/llm-relay /llm-relay

# CA certs: needed for any outbound TLS the service makes.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

# Timezone database. `scratch` ships none, so TZ=Europe/Helsinki from
# docker-compose silently falls back to UTC and every timestamp the service
# writes is wrong, with no error raised. Leaner alternative once Go code exists:
# `import _ "time/tzdata"` in main (~450 KB instead of ~4 MB) — then delete
# this line.
COPY --from=build /usr/share/zoneinfo /usr/share/zoneinfo

EXPOSE 8080
EXPOSE 8081
# Machine channels (federation + remote backends) over TLS. The listener is on
# by default (TLS_PORT=8443); TLS_PORT=0 disables it for reverse-proxy setups.
EXPOSE 8443

# NOTE: `scratch` has no /bin/sh and no /bin/bash, so `make docker-shell` cannot
# work against this image. If you need an exec shell or a container HEALTHCHECK,
# switch the runtime stage to gcr.io/distroless/base (~2 MB) — that resolves both.
ENTRYPOINT ["/llm-relay"]
