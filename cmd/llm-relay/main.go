// llm-relay — OpenAI-compatible relay with per-key token metering, pricing
// and a cost dashboard. Single binary: proxy + JSON API + embedded SPA.
package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"

	assets "llm-relay"
	"llm-relay/internal/admission"
	"llm-relay/internal/api"
	"llm-relay/internal/auth"
	"llm-relay/internal/config"
	"llm-relay/internal/db"
	"llm-relay/internal/fed"
	"llm-relay/internal/hoststats"
	"llm-relay/internal/proxy"
	"llm-relay/internal/ratelimit"
	"llm-relay/internal/remote"
	"llm-relay/internal/store"
	"llm-relay/internal/updatecheck"
	"llm-relay/internal/usage"
)

// version is the build stamp, injected at link time with
// -ldflags "-X main.version=…" (make build, and the Dockerfile build stage
// via --build-arg VERSION=…). Empty in unstamped builds.
var version = ""

// buildVersion reports this build's version: the ldflags stamp if present,
// else the module version from the Go build info (set for
// `go install module@version` builds), else "dev". It is what the
// federation hello/hello_ack carries, so peers show what this relay runs.
func buildVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

// fedOptions builds the federation manager options. The version is the
// only field derived from the build; PeerInflight and InstanceName come from
// the env (RELAY_PEER_MAX_INFLIGHT, ticket #46; INSTANCE_NAME, ticket #123);
// everything else takes the production defaults. An empty InstanceName lets
// fed.NewManager fall back to the hostname (container-ID-safe).
func fedOptions(cfg *config.Config) *fed.Options {
	return &fed.Options{Version: buildVersion(), PeerInflight: cfg.PeerMaxInflight,
		InstanceName: cfg.InstanceName}
}

// assertProductionBcryptCost returns an error unless auth.BcryptCost is the
// production default (ticket #43 review). The pin test in internal/auth
// guards the DECLARED default in its own binary; this guards every RUNTIME
// path that could mutate the var — the runtime enforcement the exported var
// otherwise lacks. main fatals on it before any hashing happens.
func assertProductionBcryptCost() error {
	if auth.BcryptCost != bcrypt.DefaultCost {
		return fmt.Errorf("auth.BcryptCost = %d, want bcrypt.DefaultCost (%d): refusing to start with weakened password hashing",
			auth.BcryptCost, bcrypt.DefaultCost)
	}
	return nil
}

// main is the exit-code wrapper: run() does the work and returns its fatal
// error, and the process exits non-zero only AFTER run's deferred teardown
// has finished (ticket #39). The old trailing os.Exit(1) inside main skipped
// every defer — the fed manager, the remote registry and the DB were never
// closed on a server-failure shutdown, so dialers kept redialing against
// dead listeners and the audit/usage writes raced process teardown.
func main() {
	if err := run(); err != nil {
		os.Exit(1)
	}
}

// startupFail logs a fatal startup error and returns it (ticket #39 review):
// the old log.Fatalf on these paths skipped the very teardown the run()/main
// split guarantees (d.Close, fedMgr.Close, remoteReg.CloseAll). Same loud
// log, same exit code — main still exits 1 — but the deferred teardown runs
// first. Only paths reached AFTER the first defer may use this; earlier
// failures (nothing open yet) keep log.Fatalf.
func startupFail(err error) error {
	log.Print(err)
	return err
}

func run() error {
	log.SetFlags(log.LstdFlags | log.LUTC)
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("startup: %v", err)
	}
	// Ticket #43 review: refuse to boot if the bcrypt work factor is not the
	// production default. auth.BcryptCost is a var so test binaries can lower
	// it (only _test.go inits assign it today), but a future config option or
	// handler that ever assigns it would silently weaken every password this
	// server stores. Checked AFTER config.Load so a config-driven assignment
	// is caught, and before any hashing, in every mode.
	if err := assertProductionBcryptCost(); err != nil {
		log.Fatalf("startup: %v", err)
	}

	// Headless connector mode (plan 2026-11-24-remote-backend-v1): the box
	// binds nothing and owns no state — its one job is the outbound channel
	// that exposes ENGINE_URL to a relay as a remote backend. No DB, no
	// listeners, no federation manager.
	if cfg.Headless {
		runHeadless(cfg)
		return nil
	}

	// OpenAndMigrate owns the whole ritual (Open → Migrate → ChmodSidecars):
	// Migrate's first write creates the WAL sidecars after Open's chmod,
	// inheriting the umask — the package re-applies the owner-only mode
	// itself so no entrypoint can forget the step and ship a world-readable
	// -wal.
	d, err := db.OpenAndMigrate(cfg.DBPath)
	if err != nil {
		return startupFail(fmt.Errorf("startup: %w", err))
	}
	defer d.Close()
	if err := bootstrapAdmin(d, cfg); err != nil {
		return startupFail(err)
	}

	rec := usage.NewRecorder(d)
	rec.Start()
	// Close on EVERY exit path, not just the happy one (scan2 #2): the fs.Sub
	// startupFail below returns with the recorder still running, and the
	// deferred d.Close would then race the writer goroutine. Close is
	// idempotent, and the LIFO order (registered after d.Close, before the
	// fed/remote defers) keeps the teardown sequence right: channels close,
	// the recorder drains, the DB closes last.
	defer rec.Close(5 * time.Second)

	// Federation channel singleton (plan 2026-11-22-relay-federation):
	// owns the hub registry + spoke dialer; Reload applies the stored
	// role. Deferred below, AFTER AttachServe: a dialer started here could
	// receive catalog frames whose tunnel would hit a mux with no frame
	// server mounted yet. fedOptions() stamps the build version into the
	// hello/hello_ack exchange so peers report real versions (#16).
	fedMgr := fed.NewManager(d, fedOptions(cfg))
	defer fedMgr.Close()

	// Remote-backend registry (plan 2026-11-24-remote-backend-v1): live
	// WebSocket channels for remote:// backends, accepted on any role.
	// The proxy tunnels remote:// traffic through it, the health cache
	// answers "online = live channel" from it, and the admin API mints
	// its connect tokens. The name is the same INSTANCE_NAME the federation
	// uses (#123); empty lets NewRegistry fall back to the hostname
	// (container-ID-safe).
	remoteReg := remote.NewRegistry(d, nil, cfg.InstanceName, buildVersion())
	defer remoteReg.CloseAll("shutdown")

	apiSrv := &api.Server{DB: d, JWTSecret: cfg.JWTSecret, JWTTTL: 12 * time.Hour,
		JWTTTLRemember: cfg.JWTTTLRemember,
		RelayURL:       cfg.PublicRelayURL, DashboardURL: cfg.PublicDashboardURL,
		Version:    buildVersion(),
		TrustProxy: cfg.TrustProxyHeaders, SelfTLS: cfg.TLSPort != "0",
		UserBackendsMax: cfg.UserBackendsMax}
	// Abuse-protection tiers (ticket #18), resolved from env with safe
	// non-zero defaults (0 per tier = that tier off). The api-side tiers
	// (login per-IP, login failure lockout, admin per-user) live behind
	// the Server's lazy limiters.
	lim := cfg.RateLimits()
	apiSrv.Limits = &lim
	apiSrv.Fed = fedMgr
	apiSrv.Remote = remoteReg
	// Physical headroom sampler (#54): own cgroup v2 CPU/RAM once a minute,
	// feeding the perf page's headroom graphs. Degrades to a caption when
	// the cgroup is unreadable (bare metal, cgroup v1) — never an error.
	apiSrv.HostStats = hoststats.FromEnv()
	// Update check (#86): CONSTRUCTED here, with every other apiSrv field —
	// the listeners start serving further down, and ServeVersion reads
	// apiSrv.Update on every /api/version request, so the write must happen
	// before any handler can run (a later assignment would be a data race).
	// The poll itself starts only after the shutdown ctx exists.
	var upChk *updatecheck.Checker
	if cfg.UpdateCheck {
		upChk = updatecheck.New(buildVersion(), cfg.UpdateCheckInterval)
		apiSrv.Update = upChk
	}
	ph := proxy.New(d, rec, cfg.TrustProxyHeaders)
	// Per-model admission gate (ticket #33): rows with a concurrency limit
	// queue the excess instead of piling onto the engine; the queue state is
	// in-memory (a restart clears it, like InFlight).
	ph.Admission = admission.New(cfg.AdmissionKnobs())
	// Pre-routing request-body idle bound (#275): the SAME knob that bounds
	// the edge pump's inter-byte silence (#79) now also bounds the relay's
	// own request-body reads — one dial, both sides; the docs say so.
	// 0 disables it (pre-#275 behavior).
	ph.BodyIdle = time.Duration(cfg.ProxyBodyIdleTimeoutSec) * time.Second
	// Hub transit frames bypass the proxy pipeline but are consumption for
	// the origin peer's hub-side owner (ticket #26): the manager consults
	// the proxy's cached red verdict before forwarding them.
	fedMgr.SetRedGate(ph.RedCheckUser)
	// Transit metering hands its double-entry pair to the same recorder the
	// proxy uses (#194), so the transit pump never blocks on the write lock
	// to write the pair. The recorder drains after fedMgr.Close (defer order
	// below), so a pair submitted during shutdown is still drained.
	fedMgr.SetMeter(rec)
	apiSrv.Flight = ph.Flight
	// Admission queue view for the live dashboard (ticket #33). The Manager
	// methods are nil-safe, so a nil gate wires through as "nothing queues".
	apiSrv.Queue = ph.Admission
	ph.RelayURL = cfg.PublicRelayURL
	ph.DashboardURL = cfg.PublicDashboardURL
	// Tier 3b: per-identity bucket inside the proxy, after auth and before
	// any upstream work. The hook reuses the identity the metering path
	// already resolved (no second hash/lookup); bad keys never reach it —
	// they are bounded per source by the mux-level tier below. The proxy
	// hands over the finished bucket key: k:<keyID> for local traffic,
	// p:<peerID>/c:<connID> for tunneled federation traffic (ticket #34),
	// so one loud tenant cannot drain another's allowance.
	v1KeyStore := ratelimit.NewStore(lim.V1Key, ratelimit.StoreMax)
	ph.KeyLimit = func(bucket string) (time.Duration, bool) {
		ok, wait := v1KeyStore.Allow(bucket, time.Now())
		return wait, ok
	}
	// Federation seams on the proxy: the scheme-dispatching transport asks
	// the Manager to tunnel peer://hub:// backends, the health cache asks
	// it whether a synthetic backend's channel is up, and the Manager runs
	// tunneled requests back through this mux (its frame server refuses
	// any path outside /v1/).
	ph.Fed = fedMgr
	ph.Health.Synthetic = fedMgr.SyntheticOnline
	ph.Remote = remoteReg
	ph.Health.Remote = remoteReg.BackendOnline
	// #113: the reverse federation seam. A real backend's health flip
	// re-pushes the catalog, and every frame entry carries the provider's
	// own probe verdict for its backend (offline engines' models stay
	// VISIBLE, flagged offline on the consumer). The publish stamp reads
	// the same cached verdicts the proxy routes on — never a fresh probe.
	// The api shares this one cache so the dashboard's probes (the
	// steadiest prober on a quiet box) drive the same verdict set.
	ph.Health.Changed = fedMgr.BackendHealthChanged
	fedMgr.SetBackendHealthy(ph.Health.CachedOnline)
	if !apiSrv.SetHealth(ph.Health) {
		log.Print("WARN: health cache injected after the api had already built its own — dashboard probes and the publish gate may disagree")
	}
	// Dashboard chat dispatch (#87): the admin listener's chat endpoint
	// runs requests through this same pipeline in-process with a
	// pre-resolved key identity — no token minting, no loopback. CHAT_PAGE
	// off answers 404 at the gate before any of this is reached.
	apiSrv.Chat = ph
	apiSrv.ChatPage = cfg.ChatPage
	// The feature enum (#122): /api/info advertises what THIS relay serves,
	// derived from the proxy's own mux table — registered ⇒ advertised, one
	// source, nothing to keep in sync by hand.
	apiSrv.Features = ph.Features()

	healthz := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}

	// Public relay port: sk-key authenticated OpenAI/Anthropic endpoints.
	relayMux := http.NewServeMux()
	relayMux.HandleFunc("GET /healthz", healthz)
	// EVERY generation route comes from the proxy's one table (#126) — the
	// same source the headless listener mounts and Features() advertises.
	// Hand-writing POST /v1/... lines here is exactly how images and audio
	// shipped unreachable on the full server (404) while headless served
	// them; the pin TestMainGoRegistersFromTheTable forbids it.
	for _, rt := range ph.GenerationRoutes() {
		relayMux.HandleFunc(rt.Pattern, rt.Handler)
	}
	relayMux.HandleFunc("GET /v1/models", ph.Models)
	relayMux.HandleFunc("GET /v1/models/{rest...}", ph.ModelInfo)
	// Active admin notices for harnesses/agents (ticket #51): sk-key auth,
	// same set the dashboard banner stack shows.
	relayMux.HandleFunc("GET /v1/notices", ph.Notices)
	relayMux.HandleFunc("GET /v1/agent-guide", ph.AgentGuide)
	relayMux.HandleFunc("GET /v1/utilization", ph.UtilizationREST)
	// Federation channel (plan 2026-11-22-relay-federation): server-token
	// (fed-) endpoints, machine-to-machine, on the public port beside the
	// sk-key surface — the spoke admin points hub_url at the hub's relay
	// URL. connect is the WS channel (task 2): PeerAuth verifies the
	// token on the upgrade request, the Manager role-gates (404 unless
	// hub) and runs the handshake. ping stays as the token-path probe.
	// Both are gated to TLS (plan 2026-11-24-remote-tls-v1): the fed-
	// token must never cross a network in the clear.
	relayMux.Handle("GET /federation/v1/ping", apiSrv.RequireTLS(apiSrv.PeerAuth(apiSrv.FederationPing)))
	relayMux.Handle("GET /federation/v1/connect", apiSrv.RequireTLS(apiSrv.PeerAuth(apiSrv.FederationConnect)))
	// Peering (ticket #46): the listener endpoint a PARTNER hub dials. No
	// token on the upgrade request — the mutual HMAC proof-of-possession
	// inside the first frame is the authentication, so there is no
	// PeerAuth-style gate to wrap; the handler role-gates and verifies.
	relayMux.Handle("GET /federation/v1/peer-connect",
		apiSrv.RequireTLS(apiSrv.PeerConnectLimit(http.HandlerFunc(fedMgr.ServePeerLink))))
	// Remote backends (plan 2026-11-24-remote-backend-v1): the connect
	// channel a headless box dials in on (rb- token). Not role-gated — a
	// remote backend is a backend, any relay can host one. TLS-gated for
	// the same reason as the fed endpoints.
	relayMux.Handle("GET /remote/v1/connect", apiSrv.RequireTLS(apiSrv.RemoteAuth(apiSrv.RemoteConnect)))
	relayMux.HandleFunc("POST /mcp", ph.MCP)
	// Tunneled (federation) requests are served from this same mux; the
	// fed frame server restricts them to /v1/* paths (see serve.go).
	fedMgr.AttachServe(relayMux)
	// Remote-backend edge proxy (ticket #17): client requests forwarded
	// over a backend's channel run through this same mux — the client's
	// sk- key is authenticated here like any other request, and usage
	// lands on the real key/user. Tier 5 (the per-channel bucket) keys on
	// the remote-backend id, never the socket IP: one box shares one
	// source for all its users.
	remoteReg.AttachServe(relayMux, ratelimit.NewStore(lim.RemoteChannel, ratelimit.StoreMax))
	// Start federation only now that the tunnel's target mux is complete:
	// the stored role comes alive (spoke dialer starts, hub purges stale
	// materialized rows) with every route in place. A failed reconcile
	// (settings read or purge) is logged, not fatal: the relay serves
	// local traffic regardless, and the next settings PUT retries.
	if err := fedMgr.Reload(); err != nil {
		log.Printf("federation startup: %v", err)
	}

	// Dashboard port: JWT API + embedded SPA. This is the port to put
	// behind the reverse proxy.
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /healthz", healthz)
	adminMux.Handle("POST /api/auth/login", apiSrv.RateLimitLogin(apiSrv.Login))
	adminMux.Handle("GET /api/me", apiSrv.Auth(apiSrv.Me))
	adminMux.Handle("PATCH /api/me", apiSrv.Auth(apiSrv.UpdateMe))
	adminMux.Handle("POST /api/auth/change_password", apiSrv.Auth(apiSrv.ChangePassword))
	adminMux.Handle("GET /api/info", apiSrv.Auth(apiSrv.Info))
	adminMux.Handle("GET /api/models", apiSrv.Auth(apiSrv.PublicModels))
	adminMux.Handle("GET /api/keys", apiSrv.Auth(apiSrv.ListKeys))
	adminMux.Handle("POST /api/keys", apiSrv.Auth(apiSrv.CreateKey))
	adminMux.Handle("DELETE /api/keys/{id}", apiSrv.Auth(apiSrv.RevokeKey))
	// #148: the hard delete of a key row. Its own path because DELETE above is
	// the soft revoke (published contract, and revoking is what 99 % of
	// "delete this key" means); the store refuses a key usage_log still names.
	adminMux.Handle("DELETE /api/keys/{id}/purge", apiSrv.Auth(apiSrv.PurgeKey))
	adminMux.Handle("GET /api/usage/summary", apiSrv.Auth(apiSrv.UsageSummary))
	adminMux.Handle("GET /api/usage/detail", apiSrv.Auth(apiSrv.UsageDetail))
	adminMux.Handle("GET /api/usage/requests", apiSrv.Auth(apiSrv.UsageRequests))
	adminMux.Handle("GET /api/usage/requests/export", apiSrv.Auth(apiSrv.UsageRequestsExport))
	adminMux.Handle("GET /api/live", apiSrv.Auth(apiSrv.Live))
	// Notices (ticket #51): the merged active set for the banner stack
	// (any user) and the admin CRUD for this server's own notices.
	adminMux.Handle("GET /api/notices", apiSrv.Auth(apiSrv.ListNotices))
	adminMux.Handle("GET /api/admin/notices", apiSrv.Admin(apiSrv.AdminListNotices))
	adminMux.Handle("POST /api/admin/notices", apiSrv.Admin(apiSrv.AdminCreateNotice))
	adminMux.Handle("PATCH /api/admin/notices/{id}", apiSrv.Admin(apiSrv.AdminUpdateNotice))
	adminMux.Handle("DELETE /api/admin/notices/{id}", apiSrv.Admin(apiSrv.AdminDeleteNotice))

	// Self-service backends (ticket #35): user-owned registration behind
	// the user_backends admin setting. Registered always, gated per request
	// BEFORE auth: off, every route answers exactly like it does not exist
	// (the SPA fallback's plain 404), so a disabled feature is byte-identical
	// to the feature not existing. On: JWT user auth, own rows only (the
	// store guards enforce ownership in SQL).
	adminMux.Handle("GET /api/backends", apiSrv.UserBackends(apiSrv.UserListBackends))
	adminMux.Handle("POST /api/backends", apiSrv.UserBackends(apiSrv.UserCreateBackend))
	adminMux.Handle("GET /api/backends/{id}", apiSrv.UserBackends(apiSrv.UserGetBackend))
	adminMux.Handle("PATCH /api/backends/{id}", apiSrv.UserBackends(apiSrv.UserUpdateBackend))
	adminMux.Handle("DELETE /api/backends/{id}", apiSrv.UserBackends(apiSrv.UserDeleteBackend))
	adminMux.Handle("POST /api/backends/{id}/probe", apiSrv.UserBackends(apiSrv.UserProbeBackend))
	adminMux.Handle("POST /api/backends/{id}/models", apiSrv.UserBackends(apiSrv.UserAddBackendModels))
	// User model settings (ticket #36): models on the caller's own backends —
	// same toggle, same gate-before-auth shape as the backend surface.
	adminMux.Handle("GET /api/models/mine", apiSrv.UserBackends(apiSrv.UserListMyModels))
	adminMux.Handle("PATCH /api/models/{id}", apiSrv.UserBackends(apiSrv.UserUpdateMyModel))
	// Dashboard chat page (ticket #87): session-authed chat dispatched
	// in-process into the proxy pipeline (usage lands on the selected key,
	// endpoint=chat). CHAT_PAGE off = 404 like these routes never existed.
	adminMux.Handle("POST /api/chat/completions", apiSrv.ChatGate(apiSrv.ChatCompletions))
	adminMux.Handle("GET /api/chat/backends", apiSrv.ChatGate(apiSrv.ChatBackends))
	// Minimal identity list for the share / fast-pass allowlist pickers.
	adminMux.Handle("GET /api/users", apiSrv.UserBackends(apiSrv.UserListUsers))

	adminMux.Handle("GET /api/admin/users", apiSrv.Admin(apiSrv.AdminListUsers))
	adminMux.Handle("POST /api/admin/users", apiSrv.Admin(apiSrv.AdminCreateUser))
	adminMux.Handle("PATCH /api/admin/users/{id}", apiSrv.Admin(apiSrv.AdminUpdateUser))
	adminMux.Handle("POST /api/admin/users/{id}/sign-out-all", apiSrv.Admin(apiSrv.AdminSignOutAll))
	adminMux.Handle("DELETE /api/admin/users/{id}", apiSrv.Admin(apiSrv.AdminDeleteUser))
	// Invite-only signup (ticket #25): admins mint one-time codes here...
	adminMux.Handle("GET /api/admin/invites", apiSrv.Admin(apiSrv.AdminListInvites))
	adminMux.Handle("POST /api/admin/invites", apiSrv.Admin(apiSrv.AdminCreateInvite))
	adminMux.Handle("POST /api/admin/invites/{id}/revoke", apiSrv.Admin(apiSrv.AdminRevokeInvite))
	// ...and the public form redeems one. Rides the tier-1 login limiter:
	// code guessing costs the same per-IP budget as password guessing.
	adminMux.Handle("POST /api/signup", apiSrv.RateLimitLogin(apiSrv.Signup))
	adminMux.Handle("GET /api/admin/backends", apiSrv.Admin(apiSrv.AdminListBackends))
	adminMux.Handle("POST /api/admin/backends", apiSrv.Admin(apiSrv.AdminCreateBackend))
	adminMux.Handle("POST /api/admin/backends/remote", apiSrv.Admin(apiSrv.AdminCreateRemoteBackend))
	adminMux.Handle("POST /api/admin/backends/{id}/remote/rotate", apiSrv.Admin(apiSrv.AdminRotateRemoteToken))
	adminMux.Handle("PATCH /api/admin/backends/{id}", apiSrv.Admin(apiSrv.AdminUpdateBackend))
	adminMux.Handle("DELETE /api/admin/backends/{id}", apiSrv.Admin(apiSrv.AdminDeleteBackend))
	adminMux.Handle("POST /api/admin/backends/{id}/probe", apiSrv.Admin(apiSrv.AdminProbeBackend))
	adminMux.Handle("POST /api/admin/backends/{id}/models", apiSrv.Admin(apiSrv.AdminAddBackendModels))
	adminMux.Handle("GET /api/admin/models", apiSrv.Admin(apiSrv.AdminListModels))
	adminMux.Handle("PATCH /api/admin/models/{id}", apiSrv.Admin(apiSrv.AdminUpdateModel))
	adminMux.Handle("POST /api/admin/models/{id}/price/accept", apiSrv.Admin(apiSrv.AdminAcceptModelPrice))
	adminMux.Handle("POST /api/admin/models/{id}/benchmark", apiSrv.Admin(apiSrv.AdminBenchmarkModel))
	adminMux.Handle("POST /api/admin/models/{id}/redetect", apiSrv.Admin(apiSrv.AdminRedetectModel))
	adminMux.Handle("GET /api/admin/models/{id}/raw-entry", apiSrv.Admin(apiSrv.AdminModelRawEntry))
	adminMux.Handle("DELETE /api/admin/models/{id}", apiSrv.Admin(apiSrv.AdminDeleteModel))
	adminMux.Handle("GET /api/admin/groups", apiSrv.Admin(apiSrv.AdminListGroups))
	adminMux.Handle("POST /api/admin/groups", apiSrv.Admin(apiSrv.AdminCreateGroup))
	adminMux.Handle("GET /api/admin/groups/{id}", apiSrv.Admin(apiSrv.AdminGetGroup))
	adminMux.Handle("PATCH /api/admin/groups/{id}", apiSrv.Admin(apiSrv.AdminUpdateGroup))
	adminMux.Handle("DELETE /api/admin/groups/{id}", apiSrv.Admin(apiSrv.AdminDeleteGroup))
	adminMux.Handle("GET /api/admin/settings", apiSrv.Admin(apiSrv.AdminGetSettings))
	adminMux.Handle("PUT /api/admin/settings", apiSrv.Admin(apiSrv.AdminPutSettings))
	// Federation (plan 2026-11-22-relay-federation): self-service server
	// tokens (any user, My Keys page) + admin Servers-page management +
	// the instance role pair.
	adminMux.Handle("GET /api/peers", apiSrv.Auth(apiSrv.ListPeers))
	adminMux.Handle("POST /api/peers", apiSrv.Auth(apiSrv.CreatePeer))
	adminMux.Handle("POST /api/peers/{id}/rotate", apiSrv.Auth(apiSrv.RotateMyPeer))
	adminMux.Handle("DELETE /api/peers/{id}", apiSrv.Auth(apiSrv.DeleteMyPeer))
	adminMux.Handle("GET /api/admin/peers", apiSrv.Admin(apiSrv.AdminListPeers))
	adminMux.Handle("POST /api/admin/peers/{id}/rotate", apiSrv.Admin(apiSrv.AdminRotatePeer))
	adminMux.Handle("PATCH /api/admin/peers/{id}", apiSrv.Admin(apiSrv.AdminUpdatePeer))
	adminMux.Handle("DELETE /api/admin/peers/{id}", apiSrv.Admin(apiSrv.AdminDeletePeer))
	adminMux.Handle("GET /api/admin/federation", apiSrv.Admin(apiSrv.AdminGetFederation))
	adminMux.Handle("PUT /api/admin/federation", apiSrv.Admin(apiSrv.AdminPutFederation))
	// Hub connections (ticket #24): the spoke's LIST of hubs it dials. The
	// fed- token is returned once, on create, and audited without it.
	adminMux.Handle("GET /api/admin/federation/connections", apiSrv.Admin(apiSrv.AdminListHubConnections))
	adminMux.Handle("POST /api/admin/federation/connections", apiSrv.Admin(apiSrv.AdminCreateHubConnection))
	adminMux.Handle("PATCH /api/admin/federation/connections/{id}", apiSrv.Admin(apiSrv.AdminUpdateHubConnection))
	adminMux.Handle("DELETE /api/admin/federation/connections/{id}", apiSrv.Admin(apiSrv.AdminDeleteHubConnection))
	adminMux.Handle("GET /api/admin/federation/stats", apiSrv.Admin(apiSrv.AdminFedStats))
	// Federation performance (ticket #45): routing headroom + latency, hub-side.
	adminMux.Handle("GET /api/admin/federation/perf", apiSrv.Admin(apiSrv.AdminFedPerf))
	// Fairness red limit (ticket #26): the global limit + unit + reset
	// window block the proxy gates /v1 consumption on.
	adminMux.Handle("GET /api/admin/federation/redlimit", apiSrv.Admin(apiSrv.AdminGetFedRedLimit))
	adminMux.Handle("PUT /api/admin/federation/redlimit", apiSrv.Admin(apiSrv.AdminPutFedRedLimit))
	// Hub↔hub peering (ticket #46): org-to-org links — CRUD, live status,
	// mint-once tokens, and the share-list editor.
	adminMux.Handle("GET /api/admin/peering/links", apiSrv.Admin(apiSrv.AdminListPeerLinks))
	adminMux.Handle("POST /api/admin/peering/links", apiSrv.Admin(apiSrv.AdminCreatePeerLink))
	adminMux.Handle("PATCH /api/admin/peering/links/{id}", apiSrv.Admin(apiSrv.AdminUpdatePeerLink))
	adminMux.Handle("DELETE /api/admin/peering/links/{id}", apiSrv.Admin(apiSrv.AdminDeletePeerLink))
	adminMux.Handle("POST /api/admin/peering/links/{id}/rotate", apiSrv.Admin(apiSrv.AdminRotatePeerLinkToken))
	adminMux.Handle("POST /api/admin/peering/links/{id}/kick", apiSrv.Admin(apiSrv.AdminKickPeerLink))
	adminMux.Handle("GET /api/admin/peering/links/{id}/status", apiSrv.Admin(apiSrv.AdminPeerLinkStatus))
	adminMux.Handle("GET /api/admin/peering/links/{id}/share", apiSrv.Admin(apiSrv.AdminGetPeerLinkShare))
	adminMux.Handle("PUT /api/admin/peering/links/{id}/share", apiSrv.Admin(apiSrv.AdminSetPeerLinkShare))
	// Instance TLS certificate (plan 2026-11-24-remote-tls-v1): generate /
	// view / delete the self-signed cert the TLS listener serves and peers
	// pin.
	adminMux.Handle("GET /api/admin/tls", apiSrv.Admin(apiSrv.AdminGetTLS))
	adminMux.Handle("POST /api/admin/tls", apiSrv.Admin(apiSrv.AdminGenerateTLS))
	adminMux.Handle("DELETE /api/admin/tls", apiSrv.Admin(apiSrv.AdminDeleteTLS))
	adminMux.Handle("GET /api/federation/stats", apiSrv.Auth(apiSrv.FedStats))
	adminMux.Handle("GET /api/federation/role", apiSrv.Auth(apiSrv.FedRole))
	adminMux.Handle("GET /api/version", apiSrv.Auth(apiSrv.ServeVersion))
	adminMux.Handle("GET /api/admin/audit", apiSrv.Admin(apiSrv.AdminGetAudit))
	adminMux.Handle("GET /api/admin/keys", apiSrv.Admin(apiSrv.AdminListUserKeys))
	adminMux.Handle("GET /api/admin/usage/summary", apiSrv.Admin(apiSrv.UsageSummary))
	adminMux.Handle("GET /api/admin/usage/detail", apiSrv.Admin(apiSrv.UsageDetail))
	adminMux.Handle("GET /api/admin/usage/requests", apiSrv.Admin(apiSrv.UsageRequests))
	adminMux.Handle("GET /api/admin/usage/requests/export", apiSrv.Admin(apiSrv.UsageRequestsExport))
	adminMux.Handle("GET /api/admin/live", apiSrv.Admin(apiSrv.Live))

	// Embedded SPA with index.html fallback for client-side routes.
	spa, err := fs.Sub(assets.Web, "web/dist")
	if err != nil {
		return startupFail(fmt.Errorf("startup: embedded web assets missing: %w", err))
	}
	adminMux.Handle("/", spaHandler(spa))

	// Abuse-protection wrapping (ticket #18), applied in every mode —
	// standalone, hub and spoke all serve these muxes:
	//
	//   • Tier 3a: per-source-IP bucket on the public /v1 surface AND the
	//     MCP endpoint (both pre-auth), so a bad-key flood (each attempt
	//     costs a hash + DB lookup before the 401) is bounded per client —
	//     /mcp's authKey pays the same hash + KeyByHash lookup per request
	//     and must not sit outside the tier (#40). Path-scoped so /healthz
	//     stays free and the machine channels keep their own
	//     stricter buckets; tunneled federation traffic is served through
	//     relayMux directly (the frame server calls the mux, not this
	//     wrapper), so it skips the per-IP tier and hits tier 3b on the
	//     synthetic key id (0) — ONE shared bucket for all tunneled traffic
	//     on this relay, not a per-peer one. Per-peer channel limits are
	//     tier 5, reserved for #17.
	//   • Tier 6: ONE server-wide in-flight shed shared by every listener
	//     (relay, admin, TLS): at saturation new requests get 503 +
	//     Retry-After instead of queueing onto a melting box. Long streams
	//     and live WS channels legitimately hold a slot for their whole
	//     duration — the cap sits far above normal concurrency (see
	//     ratelimit.Config). No blanket Read/WriteTimeout anywhere: SSE
	//     streaming must survive; per-handler deadlines bound the work.
	v1IPMW := ratelimit.Middleware(ratelimit.NewStore(lim.V1IP, ratelimit.StoreMax),
		func(r *http.Request) string { return ratelimit.SourceIP(r, cfg.TrustProxyHeaders) },
		"too many requests from this client, slow down")
	relayHandler := ratelimit.PathPrefix([]string{"/v1/", "/mcp"}, v1IPMW)(relayMux)
	shed := ratelimit.NewShed(lim.GlobalMax)
	relayHandler = shed.Middleware(relayHandler)
	adminHandler := shed.Middleware(adminMux)

	relaySrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           relayHandler,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	adminSrv := &http.Server{
		Addr:              cfg.AdminListenAddr,
		Handler:           adminHandler,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	servers := []*http.Server{relaySrv}
	// Bind failures go to main (log.Fatalf here would skip the deferred
	// recorder/DB cleanup and leave the other port half-alive).
	srvErr := make(chan error, 3)
	go func() {
		log.Printf("relay API listening on %s", cfg.ListenAddr)
		if err := relaySrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			srvErr <- fmt.Errorf("relay listen: %w", err)
		}
	}()
	servers = append(servers, adminSrv)
	go func() {
		log.Printf("dashboard + admin API listening on %s", cfg.AdminListenAddr)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			srvErr <- fmt.Errorf("admin listen: %w", err)
		}
	}()

	// TLS listener for machine channels (plan 2026-11-24-remote-tls-v1):
	// the same relay mux over TLS with the dashboard-generated cert.
	// GetCertificate serves the row through a short-TTL cache — generate,
	// rotate or delete apply within the TTL without a restart, and a
	// missing row fails handshakes (deliberately: no silent fallback).
	// TLS_PORT=0 skips the listener entirely (the reverse-proxy
	// deployment).
	if cfg.TLSPort != "0" {
		tlsSrv := &http.Server{
			Addr:              cfg.TLSListenAddr,
			Handler:           relayHandler,
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       120 * time.Second,
			TLSConfig: &tls.Config{
				MinVersion:     tls.VersionTLS12,
				GetCertificate: (&certCache{db: d}).get,
			},
		}
		servers = append(servers, tlsSrv)
		go func() {
			log.Printf("relay API (TLS) listening on %s", cfg.TLSListenAddr)
			if err := tlsSrv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				srvErr <- fmt.Errorf("tls listen: %w", err)
			}
		}()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Headroom sampling loop (#54): primes one sample now, then every minute
	// until shutdown.
	apiSrv.HostStats.Start(ctx)

	// Update-check poll (#86): the checker was constructed with the other
	// apiSrv fields BEFORE the listeners started (no handler can observe a
	// concurrent write); only the timer starts here, once the shutdown ctx
	// exists. Skipped when UPDATE_CHECK=0 (upChk nil → /api/version reports no
	// update) or for a dev/describe build (Start is a no-op: a moving target
	// has no meaningful "newer"). The request carries no instance data.
	if upChk != nil {
		upChk.Start(ctx)
	}

	// Usage retention (plan 2026-11-25-usage-retention-v1): one purge pass
	// at startup, then daily. The setting is re-read every pass, so changes
	// take effect without a restart (a lowering is also applied immediately
	// by the settings PUT itself).
	var loops sync.WaitGroup
	loops.Add(2)
	go func() { defer loops.Done(); retentionLoop(ctx, d) }()

	// Notice expiry sweep (ticket #51): expired rows are never SERVED (the
	// read filter does that lazily, on every box including stale spoke
	// caches); this loop deletes them for hygiene and — on a hub — fires the
	// set re-push, so an expiring notice disappears from spoke users'
	// banners within one sweep interval without waiting for an unrelated
	// admin edit.
	go func() { defer loops.Done(); noticesSweepLoop(ctx, d, fedMgr) }()
	// Runs before the earlier-registered fedMgr.Close / rec.Close / d.Close
	// (LIFO): cancel the loops and wait for their last pass to finish, so no
	// purge or sweep ever touches a closing DB or a closed manager.
	defer func() { stop(); loops.Wait() }()

	var fatal error
	select {
	case <-ctx.Done():
		log.Println("shutting down…")
	case fatal = <-srvErr:
		log.Printf("server failed: %v — shutting down", fatal)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		// DeadlineExceeded is normal when long LLM streams outlive the
		// grace period; the recorder tolerates their late submits.
		if err := s.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}
	log.Println("bye")
	return fatal
}

// certCache serves the TLS listener's certificate (#40). The old closure
// ran the context-free cert read (RemoteTLSGet, since removed — #274) — a
// DB read on the 4-conn SQLite pool — on EVERY TLS handshake: a connection
// storm (each new client TCP connection handshakes)
// turned into a DB stampede, and a stalled pool stalled every handshake on
// it. One row is read per certCacheTTL and shared; failures are cached too
// (a missing or broken row must not re-hit the DB per handshake either).
// Generate/rotate/delete on the Settings page therefore apply within the
// TTL — 5 s is invisible to machine channels and keeps the old no-restart
// behavior.
type certCache struct {
	db   *sql.DB
	mu   sync.Mutex
	cert *tls.Certificate
	err  error
	at   time.Time
	have bool
	// loading is non-nil while a store read is in flight (single-flight):
	// concurrent TTL expiries share ONE load instead of stampeding the
	// pool, and the load runs OUTSIDE mu (#40 ocr round) so a stalled
	// read parks the waiters on the channel instead of behind a mutex
	// held across an unbounded DB call.
	loading chan struct{}
}

// certCacheTTL bounds how stale a served (or failed) lookup may get. A var
// so tests can shrink it.
var certCacheTTL = 5 * time.Second

// certLoadProbe, when set (tests only), runs inside the leader of each
// real store load — call-counting / stall / panic injection.
var certLoadProbe func()

// certLoadWait bounds both sides of the single-flight load (scan2 #3, ocr
// round): how long a waiter parks on the in-flight leader, and — since the
// leader's store read runs under this deadline (RemoteTLSGetContext) — how
// long that read may take at all. The busy timeout bounds write contention
// only, not conn acquisition, so the bound must be explicit: a wedged pool
// releases both the queued handshakes and the leader (slot cleared) with an
// honest error instead of parking them forever. A var so tests can shrink
// it.
var certLoadWait = 10 * time.Second

func (c *certCache) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	if c.have && time.Since(c.at) < certCacheTTL {
		cert, err := c.cert, c.err
		c.mu.Unlock()
		return cert, err
	}
	if c.loading != nil {
		ch := c.loading
		c.mu.Unlock()
		select {
		case <-ch:
		case <-time.After(certLoadWait):
			return nil, fmt.Errorf("TLS certificate load still in progress after %v (store stalled?)", certLoadWait)
		}
		c.mu.Lock()
		cert, err := c.cert, c.err
		c.mu.Unlock()
		return cert, err
	}
	ch := make(chan struct{})
	c.loading = ch
	c.mu.Unlock()

	// The defer is the invariant (same wedge class as the redlimit gate):
	// whatever happens to the load, the slot clears and the waiters are
	// released — never a mutex or slot left held. If the load never
	// published (a panic), waiters get an honest error instead of a
	// (nil, nil) handshake, and have stays false so the next call retries.
	published := false
	defer func() {
		c.mu.Lock()
		if !published {
			c.err = errors.New("TLS certificate load aborted before completion")
		}
		c.loading = nil
		close(ch)
		c.mu.Unlock()
	}()
	if certLoadProbe != nil {
		certLoadProbe()
	}
	// The leader's own read runs under the same deadline (ocr round on #3):
	// the SQLite busy timeout bounds write contention only, NOT conn
	// acquisition — under pool exhaustion an unbounded QueryRow parks the
	// leader forever and c.loading is never cleared, so every later
	// handshake burns the full certLoadWait and fails with no self-healing.
	// Bounded, the single-flight slot always clears (the defer above).
	lctx, lcancel := context.WithTimeout(context.Background(), certLoadWait)
	cert, err := loadStoredCert(lctx, c.db)
	lcancel()
	c.mu.Lock()
	c.cert, c.err, c.have, c.at = cert, err, true, time.Now()
	published = true
	c.mu.Unlock()
	return cert, err
}

// loadStoredCert reads and parses the stored TLS row once. Errors are
// pre-wrapped so the cache can store and re-serve them verbatim.
func loadStoredCert(ctx context.Context, d *sql.DB) (*tls.Certificate, error) {
	t, err := store.RemoteTLSGetContext(ctx, d)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no TLS certificate configured (generate one on the Settings page)")
	}
	if err != nil {
		return nil, fmt.Errorf("TLS certificate lookup failed: %w", err)
	}
	cert, err := tls.X509KeyPair([]byte(t.CertPEM), []byte(t.KeyPEM))
	if err != nil {
		return nil, fmt.Errorf("stored TLS certificate unusable: %w", err)
	}
	return &cert, nil
}

// retentionLoop enforces the usage retention setting (plan
// 2026-11-25-usage-retention-v1): one purge pass at startup, then one
// every 24 h until shutdown. Each pass is capped (store.RetentionPassBatches,
// scan2 #73) and runs on the shutdown ctx: an uncapped drain of a huge
// backlog is thousands of back-to-back write transactions — it starves
// the single SQLite write lock and blocks graceful shutdown. The leftover
// rides the next pass; each batch is its own short transaction either way.
func retentionLoop(ctx context.Context, d *sql.DB) {
	for {
		n, more, err := store.PurgeByRetention(ctx, d, store.RetentionPassBatches)
		if err != nil {
			// A signal landing mid-drain cancels the pass between batches
			// (ocr round on #73): nothing failed, so do not cry wolf in the
			// log — the select below ends the loop quietly.
			if !errors.Is(err, context.Canceled) {
				log.Printf("retention: purge failed: %v", err)
			}
		} else if n > 0 {
			log.Printf("retention: purged %d usage rows", n)
			if more {
				// Same wording as the settings-PUT pass and the retention
				// workflow doc (ocr round): one condition, one phrase.
				log.Printf("retention: backlog remains, the daily pass will continue")
			}
		}
		timer := time.NewTimer(24 * time.Hour)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// noticesSweepInterval bounds how long an expired notice can linger in the
// table after it stopped being served. A var so tests can shrink it.
var noticesSweepInterval = time.Minute

// noticesSweepLoop runs one sweep at startup, then one per interval until
// shutdown (same shape as retentionLoop: bounded work per pass, quiet on
// the shutdown signal).
func noticesSweepLoop(ctx context.Context, d *sql.DB, fedMgr *fed.Manager) {
	for {
		// The store call takes no context; checking here gives the loop the
		// same shutdown contract as retentionLoop (retentionLoop does it
		// correctly with a ctx-aware purge).
		if ctx.Err() != nil {
			return
		}
		n, err := store.SweepExpiredNotices(d)
		if err != nil {
			log.Printf("notices: expiry sweep failed: %v", err)
		} else if n > 0 {
			log.Printf("notices: retired %d expired notices", n)
			fedMgr.NoticesChanged()
		}
		timer := time.NewTimer(noticesSweepInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// runHeadless is the whole headless box: dial the relay, expose the engine,
// redial forever. It returns only when SIGINT/SIGTERM arrives. With
// PROXY_LISTEN set it ALSO binds the opt-in edge listener (ticket #17):
// a /v1 gateway for the box's LAN whose traffic rides the channel. Empty
// (the default) keeps the "connector binds nothing" invariant.
func runHeadless(cfg *config.Config) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Printf("headless: %s → %s (engine %s)", cfg.RelayURL, "/remote/v1/connect", cfg.EngineURL)
	var edge *remote.Edge
	if cfg.ProxyListen != "" {
		var err error
		edge, err = remote.NewEdge(cfg.ProxyListen,
			time.Duration(cfg.ProxyHeadTimeoutSec)*time.Second,
			time.Duration(cfg.ProxyBodyIdleTimeoutSec)*time.Second,
			time.Duration(cfg.ProxyMaxResponseSec)*time.Second, log.Printf)
		if err != nil {
			log.Fatalf("startup: %v", err)
		}
		go func() {
			// A bind failure is fatal on purpose: an operator who asked
			// for the edge expects it up, not silently absent.
			if err := edge.Serve(ctx); err != nil {
				log.Fatalf("edge: %v", err)
			}
		}()
	}
	_ = remote.RunClient(ctx, remote.ClientConfig{
		ServerURL:   cfg.RelayURL,
		Token:       cfg.RelayToken,
		Pin:         cfg.RelayPin,
		EngineURL:   cfg.EngineURL,
		EngineToken: cfg.EngineToken,
		Version:     buildVersion(),
		Edge:        edge,
	}, log.Printf)
	log.Println("bye")
}

// spaHandler serves static files and falls back to index.html for any path
// that is not an API route and not an existing asset.
func spaHandler(root fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/v1/") {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path, "/")
		if name == "" {
			name = "index.html"
		}
		if _, err := fs.Stat(root, name); err != nil {
			// Unknown path: SPA shell for route-like paths, 404 for assets.
			if strings.Contains(path[strings.LastIndex(path, "/"):], ".") {
				http.NotFound(w, r)
				return
			}
			shell, err := fs.ReadFile(root, "index.html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(shell)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

// bootstrapAdmin creates the first admin account from env on an empty DB.
// Errors return (ticket #39 review): the old log.Fatalf skipped d.Close.
func bootstrapAdmin(d *sql.DB, cfg *config.Config) error {
	n, err := store.UserCount(d)
	if err != nil {
		return fmt.Errorf("startup: user count: %w", err)
	}
	// The half-set pair rule is a FIRST-BOOT rule: it protects the empty-DB
	// case, where a half-set pair would leave the server with no admin and
	// no dashboard path to create one. Once users exist the pair is dead
	// config (bootstrap is a no-op for them), and refusing boot then would
	// brick a working server over an env file cleaned up after setup —
	// warn instead (ocr #48-low6; config.Load cannot see the DB, so the
	// rule lives here, where it can).
	if (cfg.AdminUsername == "") != (cfg.AdminPassword == "") {
		if n == 0 {
			return fmt.Errorf("startup: ADMIN_USERNAME and ADMIN_PASSWORD must be set together (one is empty: no admin account would be created)")
		}
		log.Printf("warning: ADMIN_USERNAME/ADMIN_PASSWORD half-set (one empty) — ignored: users already exist, nothing to bootstrap")
		return nil
	}
	if n > 0 || cfg.AdminUsername == "" || cfg.AdminPassword == "" {
		if n == 0 {
			// Both unset on an empty DB: same outcome as the half-set fatal
			// above (no admin, and every dashboard path to create one needs
			// an admin), but a supported boot — make the state visible.
			log.Printf("warning: no users and ADMIN_USERNAME/ADMIN_PASSWORD unset — no admin account was created and the dashboard has no way to create one")
		}
		return nil
	}
	// Min length on first boot (scan2 #26 residual): every dashboard path
	// (create user, PATCH, change password, invite signup) refuses a password
	// under 8 bytes; the env bootstrap was the one door that would happily
	// hash a one-character admin password. Same floor, same reason — and a
	// headless box has no dashboard to fix it later. The unit is BYTES (Go
	// len() on the raw string, the dashboard's minPassBytes rule settled in
	// #255) — the message says bytes so operators tune against the counted
	// unit (#290).
	if len(cfg.AdminPassword) < 8 {
		return fmt.Errorf("startup: ADMIN_PASSWORD must be at least 8 bytes (the dashboard enforces the same floor)")
	}
	hash, err := auth.HashPassword(cfg.AdminPassword)
	if err != nil {
		return fmt.Errorf("startup: admin hash: %w", err)
	}
	// The reserved-NAME gate (api.validateUsername: the audit actors #135 and
	// the usage identity labels #150) is deliberately not mirrored here. It
	// exists so a self-service writer cannot park an account in a
	// machine-owned bucket; ADMIN_USERNAME is the operator's own word on an
	// empty database, and refusing to boot is a harsher failure than a Usage
	// page that folds two buckets into one.
	if _, err := store.CreateUser(d, cfg.AdminUsername, "", hash, "admin"); err != nil {
		return fmt.Errorf("startup: admin create: %w", err)
	}
	log.Printf("bootstrap admin account created: %s", cfg.AdminUsername)
	return nil
}
