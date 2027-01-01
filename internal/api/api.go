// Package api hosts Gubern's management HTTP server. In M1.2 this is just a
// health endpoint that reports liveness and the active config hash, so a reload
// can be verified externally (e.g. curl localhost:9090/health). It is built on
// net/http from the standard library (Non-Negotiable Rule #10).
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/auth"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
	"github.com/sandeepbollavaram/vortex/internal/config"
	"github.com/sandeepbollavaram/vortex/internal/dashboard"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
	"github.com/sandeepbollavaram/vortex/internal/identity"
	"github.com/sandeepbollavaram/vortex/internal/presence"
	proxyhttp "github.com/sandeepbollavaram/vortex/internal/proxy/http"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
	"github.com/sandeepbollavaram/vortex/internal/security"
	"github.com/sandeepbollavaram/vortex/pkg/logger"
)

// DefaultAddr is the management server's default listen address: plain HTTP
// on loopback only. Other machines (a phone, a remote dashboard) reach the
// API over the TLS listener (GUBERN_API_TLS_LISTEN), never in the clear.
// GUBERN_API_LISTEN still overrides it (e.g. ":9090" for the old behaviour).
const DefaultAddr = "127.0.0.1:9090"

// correlationHeader is the request/response header carrying the correlation ID
// that ties together all log lines emitted while handling one request.
const correlationHeader = "X-Correlation-ID"

// Server is the management HTTP server.
type Server struct {
	// clusterApply serves writes forwarded by cluster followers (Track P.2);
	// nil on a single node. Set after the server starts, so it's atomic.
	clusterApply atomic.Pointer[http.Handler]
	// runHooks record logged runs in the cluster's run registry (P.3).
	runHooks RunHooks

	srv *http.Server
	ln  net.Listener // set by Listen; Start serves on it
	// The TLS listener for other devices (ListenTLS); nil when off.
	tlsSrv    *http.Server
	tlsLns    []net.Listener
	mgmtTLS   *ManagementTLS
	holder    *config.Holder
	log       *slog.Logger
	version   string
	startTime time.Time

	// reloadFunc re-reads and re-validates config; set via SetReloadFunc.
	reloadFunc func() error
	// shutdownFunc triggers a graceful shutdown; set via SetShutdownFunc.
	shutdownFunc func()
	// routeStats returns per-route health; set via SetRouteStats. Kept as a
	// callback returning api-owned RouteHealth so this package need not import
	// the full proxy stack.
	routeStats func() []RouteHealth

	// auth protects management endpoints; nil means no auth (legacy/tests). keys
	// and rbac back the /api/keys endpoints. Wired via SetAuth.
	authMW func(http.Handler) http.Handler
	keys   *auth.APIKeyStore
	// aiUsageHistory serves GET /api/ai/cost/history.
	aiUsageHistory func(days int) []AIDayUsage
	// sessions signs the dashboard's browser sessions (browser_session.go).
	sessions *browserSessions
	rbac     *auth.RBAC
	// events is the persisted run event log (milestone D); nil keeps the
	// unrecorded structured stream. sseHeartbeat paces stream heartbeats.
	events       *eventlog.Log
	sseHeartbeat time.Duration
	// pairLimiter rate-limits pairing redemption per address; deviceSeen
	// throttles last-seen writes (milestone F).
	pairLimiter *security.HTTPRateLimiter
	// nodeHub runs execution nodes (E10); nil while they are off.
	nodeHub         NodeHub
	nodeEnrollLimit *security.HTTPRateLimiter
	stepUp          stepUpStore
	deviceSeen      sync.Map
	// configMaintainer changes the active configuration through the
	// maintenance path (decision D18). Optional.
	configMaintainer ConfigMaintainer
	// approvalStore reads the persistent approval service (milestone B).
	approvalStore ApprovalStore
	// autonomy keeps autonomy levels and L3/L4 grants (Q-4); nil: levels
	// follow the in-memory chat modes only.
	autonomy *autonomy.Store
	// auditKeys rotates the audit signing key (maintenance path).
	auditKeys AuditKeyMaintainer
	// sessionStepUps records dashboard sessions freshly re-authenticated.
	sessionStepUps sessionStepUps
	// presence is at-PC user verification (WebAuthn); nil keeps the API-key
	// step-up (presence.go).
	presence *presence.Service
	// presenceBroken is set when presence was turned on but couldn't start:
	// at-PC operations are then refused, never downgraded to the key step-up.
	presenceBroken string
	// browser is the persistent browser runtime's session view (browser.go).
	browser BrowserSessions
	// autoApprove is the owner's auto-approve switch (D-AUTO1); nil: off.
	autoApprove AutoApprove
	// pcFiles is this computer's files for devices (D-FILES1); nil: none.
	pcFiles PCFiles
	// gitPusher opens push approvals for the Git panel; nil: no push.
	gitPusher GitPusher
	// modes is each chat's mode (R3).
	modes chatModes
	// identity maps credentials to principals and holds grants and
	// resource ownership (milestone A). Wired via SetIdentity.
	identity *identity.Store

	// File automations' watcher state (E6 stage 2; autonomy_files.go).
	fileWatchOnce sync.Once
	fileWatchSt   *fileWatchState
	// registeredRoutes lists the protected patterns registered through
	// route, for the registry completeness test.
	registeredRoutes []string

	// auditLog records security-relevant API events (reload, key create/revoke).
	// nil disables audit logging (used by unit tests).
	auditLog *audit.Log

	// metricsHandler serves the Prometheus /metrics endpoint when wired.
	metricsHandler http.Handler

	// Dashboard data providers (all optional; nil yields empty/zero responses).
	// They are callbacks so this package stays decoupled from the audit, plugin,
	// and secret subsystems.
	statusProvider  func() StatusInfo
	skills          SkillsBackend
	connectors      ConnectorsBackend
	workspaces      WorkspacesBackend
	sandboxInfo     *sandbox.Info
	runChanges      RunChangesBackend
	aiCostProvider  func() AICostInfo
	healingProvider func() HealingStatus
	researchList    func() []ResearchReport
	researchGet     func(name string) (string, bool)
	devopsServers   func() []DevOpsServer
	devopsRun       func(ctx context.Context, server, command string) (string, error)
	pipelineAnalyze func(ctx context.Context, source, data, request string) (PipelineResultInfo, error)
	orchestrateRun  func(ctx context.Context, goal string) (string, error)
	secretsProvider func() []SecretStatus
	pluginsProvider func() []PluginInfo

	// Namespace management hooks (admin-only). Optional; nil yields 404/empty.
	nsLister  func() []NamespaceInfo
	nsCreator func(NamespaceInfo) error
	nsDeleter func(id string) error
	nsStats   func(id string) (NamespaceStats, bool)

	// agentRuntime backs the /api/agents endpoints. Optional; nil yields 503.
	agentRuntime AgentRuntime
	// agentLimiter rate-limits POST /api/agents/submit per source IP.
	agentLimiter *security.HTTPRateLimiter
	// M19 hardening: per-API-key budget (applied after auth), a whole-server
	// global budget, and per-IP burst auto-banning, both applied server-wide.
	keyLimiter    *security.APIKeyRateLimiter
	globalLimiter *security.GlobalRateLimiter
	burst         *security.BurstProtection
	// webhooks maps /webhook/<platform> paths to rate-limited, signature-self-
	// verifying handlers (Telegram/WhatsApp/Slack). Set via SetWebhooks.
	webhooks map[string]http.Handler
	// lsp serves language-server diagnostics for the Studio editor.
	lsp LSPDiagnoser
	// models is the model registry and policy.
	models ModelRegistry
	// localModels manages the local model server's models.
	localModels LocalModels
	// studioHandler serves the Gubern Studio tree under /studio/ (auth-gated).
	studioHandler http.Handler

	reloadMu   sync.Mutex
	lastReload *ReloadStatus // see RecordReload
	// forgeRuntime backs the /api/forge endpoints. Optional; nil yields 503.
	forgeRuntime ForgeRuntime
	// logBuffer backs GET /api/logs (recent structured log lines). Optional.
	logBuffer *LogBuffer

	// readinessFunc, when set, aggregates subsystem readiness for /ready.
	readinessFunc func() error

	// OpenAI-compatible /v1/* endpoints (upgrade 3): openaiModels lists
	// servable model IDs, openaiComplete routes to the AI gateway by model,
	// openaiStream is its token-streaming variant (AGUI item C). Wired via
	// SetOpenAIGateway; nil openaiModels/openaiComplete yields 503, nil
	// openaiStream degrades stream:true to buffered compute-then-chunk.
	openaiModels   func() []string
	openaiComplete OpenAICompleteFunc
	openaiStream   OpenAIStreamFunc

	// notifier sends a message through the messaging router (POST /api/notify,
	// used by the TUI code view's Telegram forward). Nil yields 503.
	notifier func(title, body string) error

	// keyStatusProvider backs GET /api/keys/status (autonomous key rotation).
	// Nil yields an empty slot list. Wired via SetKeyStatusProvider.
	keyStatusProvider func() KeyStatusInfo

	// a2aHandler serves the A2A protocol tree under /a2a/ (agent teams). It is
	// outside API-key auth; the caller wraps it in a2a.RequireToken so only the
	// in-process coordinator can reach it. Wired via SetA2AHandler; nil yields
	// 404.
	a2aHandler http.Handler
	// teamAgents backs GET /api/team/agents + /api/team/status (auth-gated
	// views of the agent team). Nil yields an empty list.
	teamAgents func() []TeamAgentInfo

	// orchStore backs GET /api/orchestration/* (read-only run/task state).
	// Nil yields empty collections. Wired via SetOrchStoreProvider.
	orchStore OrchStoreReader

	// Agent-team collaboration providers (AG-UI File 6): the comms feed, direct
	// chat, and human checkpoints. All auth-gated; nil disables each feature.
	comms       CommsProvider
	agentChat   ChatProvider
	checkpoints CheckpointProvider

	// trustLoopback controls whether loopback callers bypass auth on the
	// control plane. Default true (on-box `gubern reload`/`stop` work without a
	// key). Set false for deployments behind a same-host reverse proxy, where
	// every request presents a loopback RemoteAddr and the bypass would expose
	// the control plane (production audit M1). The destructive
	// /internal/shutdown endpoint never honours loopback trust regardless.
	trustLoopback bool
}

// NamespaceInfo mirrors a tenant namespace for the API.
type NamespaceInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	OrgID  string `json:"org_id"`
	Quotas struct {
		MaxRoutes      int   `json:"max_routes"`
		MaxSecrets     int   `json:"max_secrets"`
		MaxConnections int64 `json:"max_connections"`
		BandwidthMbps  int64 `json:"bandwidth_mbps"`
	} `json:"quotas"`
}

// NamespaceStats is a namespace's live usage for the API.
type NamespaceStats struct {
	ActiveConns   int64 `json:"active_conns"`
	BandwidthUsed int64 `json:"bandwidth_used"`
	RouteCount    int   `json:"route_count"`
}

// SetNamespaceHooks wires the namespace management endpoints.
func (s *Server) SetNamespaceHooks(
	lister func() []NamespaceInfo,
	creator func(NamespaceInfo) error,
	deleter func(id string) error,
	stats func(id string) (NamespaceStats, bool),
) {
	s.nsLister = lister
	s.nsCreator = creator
	s.nsDeleter = deleter
	s.nsStats = stats
}

// StatusInfo is the extended status returned by GET /api/status.
type StatusInfo struct {
	NodeID          string   `json:"node_id"`
	TrustDomain     string   `json:"trust_domain"`
	TLSProvider     string   `json:"tls_provider"`
	SecretBackend   string   `json:"secret_backend"`
	PolicyDefault   bool     `json:"policy_default"`
	PluginCount     int      `json:"plugin_count"`
	AuditEntryCount int      `json:"audit_entry_count"`
	ClusterName     string   `json:"cluster_name"`
	Version         string   `json:"version"`
	WorkingDir      string   `json:"working_dir"`
	Routes          int      `json:"routes"`
	RouteNames      []string `json:"route_names,omitempty"`
	// LastReload is nil until the first reload.
	LastReload *ReloadStatus `json:"last_reload,omitempty"`
	// Machine names this server and its TLS fingerprint, so clients can show
	// which machine they are talking to.
	Machine MachineInfo `json:"machine"`
}

// SecretStatus is one declared secret's set/unset state (never its value).
type SecretStatus struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// PluginInfo mirrors a plugin manifest for GET /api/plugins.
type PluginInfo struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	HookTypes   []string `json:"hook_types,omitempty"`
}

// SetStatusProvider wires the GET /api/status data source.
func (s *Server) SetStatusProvider(fn func() StatusInfo) { s.statusProvider = fn }

// AICostInfo is the AI usage/cost summary returned by GET /api/ai/cost.
type AICostInfo struct {
	Provider        string  `json:"provider"`
	TotalUSD        float64 `json:"total_usd"`
	RequestsToday   int     `json:"requests_today"`
	DailyBudget     float64 `json:"daily_budget"`
	RemainingBudget float64 `json:"remaining_budget"`
	Free            bool    `json:"free"`
	// Providers is each AI provider's circuit breaker, for providers called
	// since the server started. An "open" breaker means the provider is
	// paused after repeated failures and requests skip to the next one.
	Providers []AIProviderHealth `json:"providers,omitempty"`
}

// AIProviderHealth is one AI provider's circuit breaker state.
type AIProviderHealth struct {
	Name      string     `json:"name"`
	Host      string     `json:"host,omitempty"`
	Breaker   string     `json:"breaker"` // closed | open | half-open
	Failures  int        `json:"consecutive_failures"`
	OpenUntil *time.Time `json:"open_until,omitempty"` // set only while open
	LastError string     `json:"last_error,omitempty"`
}

// SetClusterApplyHandler enables POST /internal/cluster/apply (cluster mode).
func (s *Server) SetClusterApplyHandler(h http.Handler) {
	if h == nil {
		s.clusterApply.Store(nil)
		return
	}
	s.clusterApply.Store(&h)
}

func (s *Server) handleClusterApply(w http.ResponseWriter, r *http.Request) {
	h := s.clusterApply.Load()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	(*h).ServeHTTP(w, r)
}

// AIDayUsage is one day of AI usage (GET /api/ai/cost/history): what the
// gateway counted, priced with the configured per-token rates.
type AIDayUsage struct {
	Date     string         `json:"date"`
	Requests int            `json:"requests"`
	Tokens   int            `json:"tokens"`
	USD      float64        `json:"usd"`
	Models   []AIModelUsage `json:"models,omitempty"`
}

// AIModelUsage is one model's share of a day.
type AIModelUsage struct {
	Model    string  `json:"model"`
	Requests int     `json:"requests"`
	Tokens   int     `json:"tokens"`
	USD      float64 `json:"usd"`
}

// SetAIUsageHistory wires GET /api/ai/cost/history.
func (s *Server) SetAIUsageHistory(fn func(days int) []AIDayUsage) { s.aiUsageHistory = fn }

// handleAIUsageHistory serves GET /api/ai/cost/history?days=N (1–90,
// default 30), oldest first, including days with no usage.
func (s *Server) handleAIUsageHistory(w http.ResponseWriter, r *http.Request) {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 90 {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "days must be 1 to 90"})
			return
		}
		days = n
	}
	out := []AIDayUsage{}
	if s.aiUsageHistory != nil {
		if h := s.aiUsageHistory(days); h != nil {
			out = h
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"days": out})
}

// SetAICostProvider wires the GET /api/ai/cost data source. When nil, the
// endpoint reports zero/free.
func (s *Server) SetAICostProvider(fn func() AICostInfo) { s.aiCostProvider = fn }

// KeySlotInfo is one API-key slot's status for GET /api/keys/status (autonomous
// key rotation). The raw key is never exposed — only its masked form.
type KeySlotInfo struct {
	ID            string  `json:"id"`
	Provider      string  `json:"provider"`
	Label         string  `json:"label"`
	Model         string  `json:"model"`
	MaskedKey     string  `json:"masked_key"`
	Priority      int     `json:"priority"`
	Enabled       bool    `json:"enabled"`
	Score         int     `json:"score"`
	RequestsToday int64   `json:"requests_today"`
	ErrorsLast10  int     `json:"errors_last_10"`
	AvgLatencyMs  int64   `json:"avg_latency_ms"`
	SpentTodayUSD float64 `json:"spent_today_usd"`
	DailyBudget   float64 `json:"daily_budget"`
	RateLimited   bool    `json:"rate_limited"`
	Active        bool    `json:"active"`
}

// KeyStatusInfo is the GET /api/keys/status response.
type KeyStatusInfo struct {
	Mode     string        `json:"mode"`
	Slots    []KeySlotInfo `json:"slots"`
	TotalUSD float64       `json:"total_usd"`
}

// SetKeyStatusProvider wires the GET /api/keys/status data source. When nil the
// endpoint reports an empty slot list (single-provider mode).
func (s *Server) SetKeyStatusProvider(fn func() KeyStatusInfo) { s.keyStatusProvider = fn }

// handleKeyStatus returns the key-rotation slot statuses.
func (s *Server) handleKeyStatus(w http.ResponseWriter, _ *http.Request) {
	info := KeyStatusInfo{Mode: "single", Slots: []KeySlotInfo{}}
	if s.keyStatusProvider != nil {
		info = s.keyStatusProvider()
	}
	if info.Slots == nil {
		info.Slots = []KeySlotInfo{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

// StatusSnapshot returns the current extended status (for non-HTTP callers like
// the Telegram bot). Empty when no provider is wired.
func (s *Server) StatusSnapshot() StatusInfo {
	if s.statusProvider == nil {
		return StatusInfo{}
	}
	return s.statusProvider()
}

// AICostSnapshot returns the current AI cost summary (free when unwired).
func (s *Server) AICostSnapshot() AICostInfo {
	if s.aiCostProvider == nil {
		return AICostInfo{Free: true}
	}
	return s.aiCostProvider()
}

// handleAICost returns today's AI usage and budget.
func (s *Server) handleAICost(w http.ResponseWriter, _ *http.Request) {
	info := AICostInfo{Free: true}
	if s.aiCostProvider != nil {
		info = s.aiCostProvider()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

// SetSecretsProvider wires the GET /api/secrets/status data source.
func (s *Server) SetSecretsProvider(fn func() []SecretStatus) { s.secretsProvider = fn }

// SetPluginsProvider wires the GET /api/plugins data source.
func (s *Server) SetPluginsProvider(fn func() []PluginInfo) { s.pluginsProvider = fn }

// SetMetricsHandler wires the Prometheus metrics handler served at /metrics.
func (s *Server) SetMetricsHandler(h http.Handler) { s.metricsHandler = h }

// SetAuditLog wires the audit log used to record reload and key-management
// events. A nil log disables audit recording.
func (s *Server) SetAuditLog(l *audit.Log) { s.auditLog = l }

// requireAudit durably records that a consequential operator action is about
// to run, before it runs (decision D19, risk-based audit failure). When the
// record can't be written it answers 503 audit-unavailable and returns false,
// and the action must not run. With no audit log wired (tests, embedded
// uses) there is nothing to fail and it allows.
func (s *Server) requireAudit(w http.ResponseWriter, r *http.Request, action, resource string, detail map[string]any) bool {
	if s.auditLog == nil {
		return true
	}
	if detail == nil {
		detail = map[string]any{}
	}
	if dev := deviceFrom(r.Context()); dev != "" {
		detail["device"] = dev
	}
	if err := s.auditLog.Append(r.Context(), principalID(r), action, resource, detail); err != nil {
		s.log.Error("operator action refused: its audit record could not be written", "action", action, "err", err)
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error":  "the audit log can't be written, so this action can't be recorded and was not run",
			"reason": "audit-unavailable",
		})
		return false
	}
	return true
}

// audit records an event if an audit log is wired; it is a no-op otherwise.
func (s *Server) audit(actor, action, resource string, detail map[string]any) {
	if s.auditLog == nil {
		return
	}
	if err := s.auditLog.Append(context.Background(), actor, action, resource, detail); err != nil {
		s.log.Warn("audit append failed", "action", action, "err", err)
	}
}

// SetAuth wires the authentication middleware and the key/role stores backing
// the /api/keys endpoints. It must be called before New builds the mux — so it
// is passed through New via the optional AuthDeps rather than set afterward.
// (Provided as a method for symmetry with the other Set* wirings used in tests
// that construct the server in stages.)
func (s *Server) SetAuth(mw func(http.Handler) http.Handler, keys *auth.APIKeyStore, rbac *auth.RBAC) {
	s.authMW = mw
	s.keys = keys
	s.rbac = rbac
}

// RouteHealth is one route's health summary in the /health response.
type RouteHealth struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Listen   string `json:"listen"`
	Active   int64  `json:"active"`
	// Backends is each backend's state on HTTP routes: healthy, degraded,
	// ejected (too many failures in a row), half-open or down (failing its
	// health check).
	Backends []BackendHealth `json:"backends,omitempty"`
	// Traffic is measured from the route's own requests over the recent
	// window (HTTP routes only).
	Traffic *TrafficSummary `json:"traffic,omitempty"`
}

// TrafficSummary is measured request traffic over WindowSeconds: counts,
// and the median and 95th percentile time to the backend's response, in
// milliseconds. With no requests the times are absent, never zero-filled.
type TrafficSummary struct {
	WindowSeconds int      `json:"window_seconds"`
	Requests      int      `json:"requests"`
	Errors        int      `json:"errors"`
	P50Ms         *float64 `json:"p50_ms,omitempty"`
	P95Ms         *float64 `json:"p95_ms,omitempty"`
}

// BackendHealth is one proxy backend's state.
type BackendHealth struct {
	Addr         string          `json:"addr"`
	State        string          `json:"state"`
	Failures     int             `json:"consecutive_failures"`
	Ejections    int             `json:"ejections,omitempty"`
	EjectedUntil *time.Time      `json:"ejected_until,omitempty"`
	LastError    string          `json:"last_error,omitempty"`
	Traffic      *TrafficSummary `json:"traffic,omitempty"`
}

// SetRouteStats registers a callback supplying live per-route stats for the
// /health response. start.go wires this to the proxy manager after it starts.
func (s *Server) SetRouteStats(fn func() []RouteHealth) { s.routeStats = fn }

// SetReloadFunc registers the callback invoked by POST /internal/reload. It
// should re-read and re-validate the config and return an error if invalid.
func (s *Server) SetReloadFunc(fn func() error) { s.reloadFunc = fn }

// SetShutdownFunc registers the callback invoked by POST /internal/shutdown to
// begin a graceful shutdown.
func (s *Server) SetShutdownFunc(fn func()) { s.shutdownFunc = fn }

// New constructs a management Server. holder supplies the live config so
// /health always reports the currently active hash, including after a reload.
func New(addr string, holder *config.Holder, version string, log *slog.Logger) *Server {
	if addr == "" {
		addr = DefaultAddr
	}
	s := &Server{
		holder:    holder,
		log:       log,
		version:   version,
		startTime: time.Now(),
		// Agent submit is expensive (spawns work, may call an AI provider), so
		// it is rate-limited per source IP: 10/min, burst 5.
		agentLimiter: security.NewHTTPRateLimiter(security.HTTPRateLimiterConfig{
			RPM: 10, Burst: 5, Enabled: true,
		}),
		keyLimiter:    security.NewAPIKeyRateLimiter(security.APIKeyRateLimiterConfig{Enabled: true}),
		globalLimiter: security.NewGlobalRateLimiter(0),
		burst:         security.NewBurstProtection(security.BurstProtectionConfig{}),
		// Loopback trust defaults on; operators behind a same-host proxy set
		// GUBERN_TRUST_LOOPBACK=false so a loopback RemoteAddr does not bypass
		// control-plane auth (production audit M1).
		trustLoopback: loopbackTrustEnabled(),
		sseHeartbeat:  sseHeartbeatInterval(),
		pairLimiter: security.NewHTTPRateLimiter(security.HTTPRateLimiterConfig{
			RPM: 10, Burst: 5, Enabled: true,
		}),
	}
	// Until SetSessionKey gives a stable key, sessions are signed with a
	// random one and end when the process does.
	if k := make([]byte, 32); randRead(k) == nil {
		s.sessions = newBrowserSessions(k)
	}
	mux := http.NewServeMux()
	// Public endpoints — liveness/readiness must never require auth.
	mux.HandleFunc("GET /health", s.handleHealth)
	// A webhook automation's trigger (E6): authenticated by the grant's own
	// token, not an API key (see handleAutonomyHook).
	mux.HandleFunc("POST /api/autonomy/hooks/{grant}", s.handleAutonomyHook)
	mux.HandleFunc("GET /ready", s.handleReady)
	// The management dashboard SPA is served (unauthenticated; it is the login
	// surface) under /dashboard/.
	mux.Handle("GET /dashboard/", dashboard.Handler())
	// Protected endpoints — wrapped at request time with the auth middleware
	// (if one has been wired via SetAuth) so a missing/invalid credential is
	// rejected before the handler runs.
	s.route(mux, "POST /internal/reload", http.HandlerFunc(s.handleInternalReload))
	// /internal/shutdown is the SIGTERM equivalent used by `gubern stop` from
	// the same host, so it honours loopback trust like reload. Operators behind
	// a same-host reverse proxy set GUBERN_TRUST_LOOPBACK=false to require a
	// credential here too (production audit M1) — see protected().
	s.route(mux, "POST /internal/shutdown", http.HandlerFunc(s.handleInternalShutdown))
	// /metrics is protected like the control plane: reachable from localhost
	// (scrapers commonly run on-box) or with a valid key.
	s.route(mux, "GET /metrics", http.HandlerFunc(s.handleMetrics))
	s.route(mux, "GET /api/keys", http.HandlerFunc(s.handleListKeys))
	s.route(mux, "POST /api/keys", http.HandlerFunc(s.handleCreateKey))
	s.route(mux, "DELETE /api/keys/{id}", http.HandlerFunc(s.handleRevokeKey))

	// Dashboard data endpoints (protected: localhost or valid key).
	s.route(mux, "GET /api/status", http.HandlerFunc(s.handleStatus))
	s.route(mux, "GET /api/routes", http.HandlerFunc(s.handleRoutes))
	s.route(mux, "GET /api/ai/cost", http.HandlerFunc(s.handleAICost))
	s.route(mux, "GET /api/ai/cost/history", http.HandlerFunc(s.handleAIUsageHistory))
	s.route(mux, "GET /api/keys/status", http.HandlerFunc(s.handleKeyStatus))
	s.route(mux, "GET /api/healing/status", http.HandlerFunc(s.handleHealingStatus))
	s.route(mux, "GET /api/healing/events", http.HandlerFunc(s.handleHealingEvents))
	s.route(mux, "GET /api/research/reports", http.HandlerFunc(s.handleResearchReports))
	s.route(mux, "GET /api/research/reports/{name}", http.HandlerFunc(s.handleResearchReport))
	s.route(mux, "GET /api/devops/servers", http.HandlerFunc(s.handleDevOpsServers))
	s.route(mux, "POST /api/devops/command", http.HandlerFunc(s.handleDevOpsCommand))
	s.route(mux, "POST /api/pipeline/analyze", http.HandlerFunc(s.handlePipelineAnalyze))
	s.route(mux, "POST /api/orchestrate", http.HandlerFunc(s.handleOrchestrate))
	s.route(mux, "GET /api/orchestration/runs", http.HandlerFunc(s.handleOrchRuns))
	s.route(mux, "GET /api/orchestration/runs/{id}/tasks", http.HandlerFunc(s.handleOrchRunTasks))
	s.route(mux, "GET /api/secrets/status", http.HandlerFunc(s.handleSecretsStatus))
	s.route(mux, "GET /api/plugins", http.HandlerFunc(s.handlePlugins))
	s.route(mux, "GET /api/audit", http.HandlerFunc(s.handleAudit))
	s.route(mux, "POST /api/audit/verify", http.HandlerFunc(s.handleAuditVerify))

	// Namespace management (admin only).
	// Agent runtime (M10).
	// Agent endpoints are the data plane (they can run tools), so unlike the
	// /internal/* control plane they require a real API key even from localhost
	// (no loopback bypass). Submit is additionally rate-limited per IP.
	s.route(mux, "POST /api/agents/submit", s.rateLimitAgents(http.HandlerFunc(s.handleAgentSubmit)))
	s.route(mux, "GET /api/agents/status", http.HandlerFunc(s.handleAgentStatus))
	s.route(mux, "GET /api/agents/catalog", http.HandlerFunc(s.handleAgentCatalog))
	s.route(mux, "POST /api/agents/approve", http.HandlerFunc(s.handleAgentApprove))
	s.route(mux, "GET /api/agents/pending", http.HandlerFunc(s.handleAgentPending))
	s.route(mux, "GET /api/attention", http.HandlerFunc(s.handleAttention))
	s.route(mux, "GET /api/me", http.HandlerFunc(s.handleMe))
	s.route(mux, "POST /api/session", http.HandlerFunc(s.handleSessionCreate))
	s.route(mux, "DELETE /api/session", http.HandlerFunc(s.handleSessionEnd))
	s.route(mux, "POST /api/pairing", http.HandlerFunc(s.handlePairingCreate))
	s.route(mux, "POST /api/stepup/challenge", http.HandlerFunc(s.handleStepUpChallenge))
	s.route(mux, "GET /api/devices", http.HandlerFunc(s.handleDevicesList))
	s.route(mux, "GET /api/workspaces", http.HandlerFunc(s.handleWorkspacesList))
	s.route(mux, "POST /api/workspaces", http.HandlerFunc(s.handleWorkspaceAdd))
	s.route(mux, "DELETE /api/workspaces/{name}", http.HandlerFunc(s.handleWorkspaceRemove))
	s.route(mux, "GET /api/mcp/connectors", http.HandlerFunc(s.handleConnectorsList))
	s.route(mux, "POST /api/mcp/connectors", http.HandlerFunc(s.handleConnectorAdd))
	s.route(mux, "GET /api/mcp/connectors/{id}", http.HandlerFunc(s.handleConnectorGet))
	s.route(mux, "PATCH /api/mcp/connectors/{id}", http.HandlerFunc(s.handleConnectorUpdate))
	s.route(mux, "DELETE /api/mcp/connectors/{id}", http.HandlerFunc(s.handleConnectorRemove))
	s.route(mux, "POST /api/mcp/connectors/{id}/enable", http.HandlerFunc(s.handleConnectorEnable))
	s.route(mux, "POST /api/mcp/connectors/{id}/disable", http.HandlerFunc(s.handleConnectorDisable))
	s.route(mux, "POST /api/mcp/connectors/{id}/reconnect", http.HandlerFunc(s.handleConnectorReconnect))
	s.route(mux, "PUT /api/mcp/connectors/{id}/tools/{tool}/policy", http.HandlerFunc(s.handleConnectorToolPolicy))
	s.route(mux, "PUT /api/mcp/connectors/{id}/secrets/{name}", http.HandlerFunc(s.handleConnectorSecret))
	s.route(mux, "GET /api/skills", http.HandlerFunc(s.handleSkillsList))
	s.route(mux, "GET /api/skills/{name}", http.HandlerFunc(s.handleSkillGet))
	s.route(mux, "POST /api/skills/install", http.HandlerFunc(s.handleSkillInstall))
	s.route(mux, "POST /api/skills/{name}/enable", http.HandlerFunc(s.handleSkillEnable))
	s.route(mux, "POST /api/skills/{name}/disable", http.HandlerFunc(s.handleSkillDisable))
	s.route(mux, "DELETE /api/devices/{id}", http.HandlerFunc(s.handleDeviceRevoke))
	s.route(mux, "GET /api/nodes", http.HandlerFunc(s.handleNodesList))
	s.route(mux, "POST /api/nodes/codes", http.HandlerFunc(s.handleNodeCode))
	s.route(mux, "DELETE /api/nodes/{id}", http.HandlerFunc(s.handleNodeRevoke))
	s.route(mux, "POST /api/node/poll", http.HandlerFunc(s.handleNodePoll))
	s.route(mux, "POST /api/node/result", http.HandlerFunc(s.handleNodeResult))
	s.route(mux, "POST /api/devices/{id}/rotate", http.HandlerFunc(s.handleDeviceRotate))
	s.route(mux, "GET /api/links", http.HandlerFunc(s.handleLinksList))
	s.route(mux, "DELETE /api/links/{provider}/{subject}", http.HandlerFunc(s.handleLinkRevoke))
	// Redeeming a pairing code is the one unauthenticated write: the code is
	// the credential. It is rate limited per address.
	mux.HandleFunc("POST /api/pairing/redeem", s.handlePairingRedeem)
	mux.HandleFunc("POST /api/nodes/enroll", s.handleNodeEnroll)
	// Writes forwarded by cluster followers authenticate with an HMAC keyed
	// by the cluster secret, not an API key (cluster.ApplyHandler checks it).
	// On a single node, and in a cluster that forwards over mTLS on its own
	// port, the route doesn't exist (404).
	mux.HandleFunc("POST /internal/cluster/apply", s.handleClusterApply)
	s.route(mux, "GET /api/runs", http.HandlerFunc(s.handleRunsList))
	s.route(mux, "GET /api/runs/{id}", http.HandlerFunc(s.handleRunGet))
	s.route(mux, "GET /api/runs/{id}/events", http.HandlerFunc(s.handleRunEvents))
	s.route(mux, "GET /api/runs/{id}/children", http.HandlerFunc(s.handleRunChildren))
	s.route(mux, "GET /api/runs/{id}/tree", http.HandlerFunc(s.handleRunTree))
	s.route(mux, "POST /api/session/step-up", http.HandlerFunc(s.handleSessionStepUp))
	s.route(mux, "GET /api/maintenance/audit-key", http.HandlerFunc(s.handleAuditKeyGet))
	s.route(mux, "POST /api/maintenance/audit-key", http.HandlerFunc(s.handleAuditKeyRotate))
	s.route(mux, "GET /api/presence", http.HandlerFunc(s.handlePresenceGet))
	s.route(mux, "GET /api/browser/sessions", http.HandlerFunc(s.handleBrowserSessions))
	s.route(mux, "GET /api/browser/sessions/{id}", http.HandlerFunc(s.handleBrowserSession))
	s.route(mux, "GET /api/browser/sessions/{id}/view", http.HandlerFunc(s.handleBrowserView))
	s.route(mux, "POST /api/browser/sessions/{id}/close", http.HandlerFunc(s.handleBrowserClose))
	s.route(mux, "POST /api/presence/enroll", http.HandlerFunc(s.handlePresenceEnroll))
	s.route(mux, "GET /api/presence/requests/{id}", http.HandlerFunc(s.handlePresenceStatus))
	s.route(mux, "POST /api/presence/credentials/{id}/revoke", http.HandlerFunc(s.handlePresenceRevoke))
	s.route(mux, "GET /api/autonomy", http.HandlerFunc(s.handleAutonomyGet))
	s.route(mux, "PUT /api/autonomy", http.HandlerFunc(s.handleAutonomySet))
	s.route(mux, "GET /api/autonomy/grants", http.HandlerFunc(s.handleGrantsList))
	s.route(mux, "POST /api/autonomy/grants", http.HandlerFunc(s.handleGrantCreate))
	s.route(mux, "DELETE /api/autonomy/grants/{id}", http.HandlerFunc(s.handleGrantRevoke))
	s.route(mux, "POST /api/autonomy/grants/{id}/renew", http.HandlerFunc(s.handleGrantRenew))
	s.route(mux, "POST /api/runs/{id}/resume", http.HandlerFunc(s.handleRunResume))
	s.route(mux, "GET /api/runs/{id}/changes", http.HandlerFunc(s.handleRunChanges))
	s.route(mux, "GET /api/runs/{id}/changes/{step}", http.HandlerFunc(s.handleRunChangeDiff))
	s.route(mux, "POST /api/runs/{id}/restore", http.HandlerFunc(s.handleRunRestore))
	s.route(mux, "POST /api/runs/{id}/cancel", http.HandlerFunc(s.handleRunCancel))
	s.route(mux, "GET /api/activity", http.HandlerFunc(s.handleActivity))
	s.route(mux, "GET /api/approvals", http.HandlerFunc(s.handleApprovalsList))
	s.route(mux, "GET /api/approvals/{id}", http.HandlerFunc(s.handleApprovalGet))
	s.route(mux, "POST /api/approvals/{id}/decision", http.HandlerFunc(s.handleApprovalDecision))
	s.route(mux, "GET /api/approvals/auto", http.HandlerFunc(s.handleAutoApproveGet))
	s.route(mux, "GET /api/maintenance/config", http.HandlerFunc(s.handleMaintenanceConfigGet))
	s.route(mux, "POST /api/maintenance/config", http.HandlerFunc(s.handleMaintenanceConfigPropose))
	s.route(mux, "GET /api/emergency-stop", http.HandlerFunc(s.handleEmergencyGet))
	s.route(mux, "POST /api/emergency-stop", http.HandlerFunc(s.handleEmergencyStop))
	s.route(mux, "POST /api/emergency-stop/release", http.HandlerFunc(s.handleEmergencyRelease))
	s.route(mux, "PUT /api/approvals/auto", http.HandlerFunc(s.handleAutoApproveSet))
	s.route(mux, "GET /api/files/access", http.HandlerFunc(s.handleFilesAccessGet))
	s.route(mux, "PUT /api/files/access", http.HandlerFunc(s.handleFilesAccessSet))
	s.route(mux, "GET /api/files/roots", http.HandlerFunc(s.handleFilesRoots))
	s.route(mux, "GET /api/files/list", http.HandlerFunc(s.handleFilesList))
	s.route(mux, "GET /api/files/content", http.HandlerFunc(s.handleFilesRead))
	s.route(mux, "PUT /api/files/content", http.HandlerFunc(s.handleFilesWrite))
	s.route(mux, "DELETE /api/files/content", http.HandlerFunc(s.handleFilesDelete))
	s.route(mux, "POST /api/files/mkdir", http.HandlerFunc(s.handleFilesMkdir))
	s.route(mux, "POST /api/files/rename", http.HandlerFunc(s.handleFilesRename))
	s.route(mux, "GET /api/files/search", http.HandlerFunc(s.handleFilesSearch))
	s.route(mux, "POST /api/files/workspace", http.HandlerFunc(s.handleFilesWorkspace))
	s.route(mux, "GET /api/workspaces/{name}/git", http.HandlerFunc(s.handleGitStatus))
	s.route(mux, "GET /api/workspaces/{name}/git/diff", http.HandlerFunc(s.handleGitDiff))
	s.route(mux, "POST /api/workspaces/{name}/git/commit", http.HandlerFunc(s.handleGitCommit))
	s.route(mux, "POST /api/workspaces/{name}/git/push", http.HandlerFunc(s.handleGitPush))
	s.route(mux, "GET /api/workspaces/{name}/diagnostics", http.HandlerFunc(s.handleWorkspaceDiagnostics))
	s.route(mux, "GET /api/workspaces/{name}/symbol", http.HandlerFunc(s.handleWorkspaceSymbol))
	// The model registry and policy (E5a stage 1).
	s.route(mux, "GET /api/models", http.HandlerFunc(s.handleModels))
	s.route(mux, "POST /api/models/probe", http.HandlerFunc(s.handleModelsProbe))
	s.route(mux, "POST /api/models/evaluate", http.HandlerFunc(s.handleModelsEvaluate))
	s.route(mux, "PUT /api/models/roles", http.HandlerFunc(s.handleModelsRoles))
	s.route(mux, "PUT /api/models/offline", http.HandlerFunc(s.handleModelsOffline))
	s.route(mux, "GET /api/models/local", http.HandlerFunc(s.handleLocalModels))
	s.route(mux, "POST /api/models/local/pull", s.handleLocalModelRequest(false))
	s.route(mux, "POST /api/models/local/remove", s.handleLocalModelRequest(true))
	s.route(mux, "GET /api/models/hardware", http.HandlerFunc(s.handleHardware))
	s.route(mux, "GET /api/search", http.HandlerFunc(s.handleSearch))
	s.route(mux, "GET /api/agents/history", http.HandlerFunc(s.handleAgentHistory))
	s.route(mux, "GET /api/agents/history/{id}", http.HandlerFunc(s.handleAgentSessionHistory))

	// Gubern Forge (M13) — autonomous app builder. Data-plane: requires a key.
	s.route(mux, "POST /api/forge/build", http.HandlerFunc(s.handleForgeBuild))
	s.route(mux, "GET /api/forge/status/{id}", http.HandlerFunc(s.handleForgeStatus))
	s.route(mux, "GET /api/forge/jobs", http.HandlerFunc(s.handleForgeJobs))

	// Recent structured logs (for the TUI log viewer), auth-gated.
	s.route(mux, "GET /api/logs", http.HandlerFunc(s.handleLogs))

	// Outbound notification (the TUI code view's [T] Telegram forward).
	s.route(mux, "POST /api/notify", http.HandlerFunc(s.handleNotify))

	// OpenAI-compatible surface (upgrade 3): lets any OpenAI-speaking tool
	// (Claude Code, Aider, Cline, Cursor) use Gubern as its AI backend. Data
	// plane — requires a key (Bearer or X-API-Key) even from localhost.
	s.route(mux, "GET /v1/models", http.HandlerFunc(s.handleOpenAIModels))
	s.route(mux, "POST /v1/chat/completions", http.HandlerFunc(s.handleChatCompletions))
	s.route(mux, "POST /v1/responses", http.HandlerFunc(s.handleResponses))

	// Messaging webhooks (M11): no API-key auth (each verifies its own platform
	// signature), per-IP rate limited. Both GET (WhatsApp verification) and POST
	// route through the same dispatcher.
	mux.HandleFunc("/webhook/", s.handleWebhook)

	// Gubern Studio (M12): browser IDE/terminal/db/git, auth-gated.
	mux.HandleFunc("/studio/", s.handleStudio)

	// A2A protocol tree (agent teams). Not behind API-key auth: the handler set
	// via SetA2AHandler is wrapped in a2a.RequireToken, a per-process token only
	// the in-process coordinator holds (RPC submits tasks that write files).
	// 404 when team mode is off.
	mux.HandleFunc("/a2a/", s.handleA2A)
	s.route(mux, "GET /api/team/agents", http.HandlerFunc(s.handleTeamAgents))
	s.route(mux, "GET /api/team/status", http.HandlerFunc(s.handleTeamAgents))

	// Agent-team collaboration (AG-UI File 6): comms feed + SSE, direct chat,
	// checkpoint review.
	s.registerTeamCollab(mux)

	s.route(mux, "GET /api/namespaces", http.HandlerFunc(s.handleListNamespaces))
	s.route(mux, "POST /api/namespaces", http.HandlerFunc(s.handleCreateNamespace))
	s.route(mux, "DELETE /api/namespaces/{id}", http.HandlerFunc(s.handleDeleteNamespace))
	s.route(mux, "GET /api/namespaces/{id}/stats", http.HandlerFunc(s.handleNamespaceStats))

	// Server-level protection (M19), outermost-in: security headers,
	// correlation IDs, per-IP burst auto-banning, then the global request
	// budget. Per-key limits are applied per-route after auth (see keyLimit).
	handler := s.globalLimiter.Middleware()(mux)
	handler = burstExceptStaticDashboard(s.burst.Middleware(), handler, mux)
	handler = s.correlationMiddleware(handler)
	handler = noStoreAPI(handler)
	// HSTS without includeSubDomains or preload, and none for localhost or
	// an IP (pentest PT-3): the management API isn't a public site.
	handler = proxyhttp.NewSecurityHeaders(proxyhttp.SecurityHeadersConfig{Version: version, HSTS: "max-age=31536000", HSTSSkipLocal: true})(handler)
	handler = drainSmallBody(handler)
	s.srv = &http.Server{
		Addr:    addr,
		Handler: handler,
		// Bound every phase of a request so slowloris-style and idle
		// connections cannot pin resources indefinitely (production audit I4).
		// AI-backed and streaming endpoints legitimately outlive WriteTimeout;
		// they opt out per-request via allowLongResponse.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	return s
}

// allowLongResponse clears the per-request write deadline that the server's
// global WriteTimeout (production audit I4) arms. The global timeout protects
// the fast management endpoints; endpoints that legitimately exceed it — AI
// completions that generate for minutes, and long-lived SSE streams (agent
// replies, the comms feed, /v1 streaming) — call this at handler entry and are
// bounded by their own context deadlines instead. Without it, any response
// still being produced 60s after the request headers were read is cut off
// mid-write. The error is ignored: recorders and exotic writers that do not
// support deadline control (http.ErrNotSupported) simply keep the default.
func allowLongResponse(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

// TeamAgentInfo is one team agent's status for /api/team/agents.
type TeamAgentInfo struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Role         string   `json:"role"`
	Status       string   `json:"status"`
	Capabilities []string `json:"capabilities"`
}

// SetA2AHandler wires the A2A protocol handler tree under /a2a/. Nil disables
// it (404). Enables agent teams.
func (s *Server) SetA2AHandler(h http.Handler) { s.a2aHandler = h }

// SetTeamAgentsProvider wires the GET /api/team/agents data source.
func (s *Server) SetTeamAgentsProvider(fn func() []TeamAgentInfo) { s.teamAgents = fn }

// handleA2A dispatches /a2a/* to the A2A handler (404 when team mode is off).
func (s *Server) handleA2A(w http.ResponseWriter, r *http.Request) {
	if s.a2aHandler == nil {
		http.NotFound(w, r)
		return
	}
	s.a2aHandler.ServeHTTP(w, r)
}

// handleTeamAgents returns the agent-team cards (auth-gated).
func (s *Server) handleTeamAgents(w http.ResponseWriter, _ *http.Request) {
	agents := []TeamAgentInfo{}
	if s.teamAgents != nil {
		agents = s.teamAgents()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"agents": agents})
}

// SetNotifier wires the messaging router behind POST /api/notify. Nil = 503.
func (s *Server) SetNotifier(fn func(title, body string) error) { s.notifier = fn }

// handleNotify sends a {title, body} message through the messaging router.
func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		http.Error(w, "messaging not configured", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Body) == "" {
		http.Error(w, "title/body required", http.StatusBadRequest)
		return
	}
	// Decision D19: the message leaves the machine, so it is sent only once
	// its audit record is durably written (ninth E3 review, R9-7). The record
	// names the message by length and hash, never its text.
	sum := sha256.Sum256([]byte(req.Title + "\n" + req.Body))
	detail := map[string]any{"title_len": len(req.Title), "body_len": len(req.Body), "sha256": hex.EncodeToString(sum[:])}
	if !s.requireAudit(w, r, "notify.send.intent", "notify", detail) {
		return
	}
	if err := s.notifier(req.Title, req.Body); err != nil {
		// The error isn't recorded: a channel's transport error can carry
		// its URL, and a bot token with it.
		s.audit(principalID(r), "notify.send_failed", "notify", map[string]any{"sha256": detail["sha256"]})
		http.Error(w, "send failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.audit(principalID(r), "notify.sent", "notify", map[string]any{"sha256": detail["sha256"]})
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

// SetReadinessFunc registers a callback that reports whether the server's
// subsystems are ready. When set, /ready returns 503 if it returns a non-nil
// error, instead of always reporting ready (production audit I3). The error
// message is surfaced in the response body.
func (s *Server) SetReadinessFunc(fn func() error) { s.readinessFunc = fn }

// SetBurstNotifier wires the out-of-band alert (e.g. Telegram via the
// notification router) sent when burst protection bans an IP.
func (s *Server) SetBurstNotifier(fn func(title, body string)) {
	s.burst.SetNotify(fn)
}

// keyLimit applies the per-API-key rate limiter to an authenticated request.
// It runs inside the auth middleware so the authenticated user is in context;
// unauthenticated requests (e.g. loopback bypass) pass through and rely on
// the per-IP and global limiters instead. Admin keys are never limited.
func (s *Server) keyLimit(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := auth.UserFromContext(r.Context())
		if ok && s.keyLimiter != nil {
			admin := false
			for _, role := range user.Roles {
				if role == auth.RoleAdmin {
					admin = true
					break
				}
			}
			if !s.keyLimiter.Allow(user.ID, admin) {
				s.log.Warn("API key rate limit exceeded", "user", user.ID, "path", r.URL.Path)
				w.Header().Set("Retry-After", "60")
				s.writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"error": "API key rate limit exceeded", "retry_after": "60",
				})
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// loopbackTrustEnabled reports whether loopback callers bypass control-plane
// auth. Enabled by default; set GUBERN_TRUST_LOOPBACK=false/0/no to disable.
func loopbackTrustEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GUBERN_TRUST_LOOPBACK"))) {
	case "false", "0", "no", "off":
		return false
	default:
		return true
	}
}

// correlationMiddleware ensures every request carries a correlation ID. It
// reuses an incoming X-Correlation-ID header when present (so a caller's ID
// flows through the system) or generates a fresh 32-char hex ID otherwise. The
// ID is echoed back in the response header — set before the wrapped handler can
// write anything — and stored in the request context so downstream logging
// (via pkg/logger) automatically tags log lines with it.
func (s *Server) correlationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(correlationHeader)
		if id == "" {
			id = newCorrelationID()
		}
		// Must be set before the handler writes the body or status.
		w.Header().Set(correlationHeader, id)
		ctx := logger.WithCorrelationID(r.Context(), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// newCorrelationID returns a 32-character hex string (16 random bytes). If the
// system RNG fails (effectively never), it falls back to a timestamp-derived
// value so a request is never left without an ID.
func newCorrelationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().Format("20060102150405.000000")))[:32]
	}
	return hex.EncodeToString(b[:])
}

// Addr returns the configured listen address.
func (s *Server) Addr() string { return s.srv.Addr }

// healthResponse is the JSON body returned by /health. ClusterName is omitted
// for anonymous callers — a deployment identifier should not leak on an
// unauthenticated endpoint (production audit C1) — and included only for
// authenticated/loopback requests.
type healthResponse struct {
	Status      string        `json:"status"`
	Version     string        `json:"version"`
	ConfigHash  string        `json:"config_hash"`
	ClusterName string        `json:"cluster_name,omitempty"`
	Uptime      string        `json:"uptime"`
	Routes      []RouteHealth `json:"routes,omitempty"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	cfg := s.holder.Get()
	resp := healthResponse{
		Status:     "ok",
		Version:    s.version,
		ConfigHash: cfg.Hash(),
		Uptime:     time.Since(s.startTime).Round(time.Second).String(),
	}
	// Only reveal the cluster name to trusted callers. Loopback peers are
	// trusted like the rest of the control plane; remote authenticated callers
	// read it from /api/status instead. When no auth is wired (tests/legacy)
	// the field is populated as before so existing behaviour is preserved.
	// Routes follow the same rule: /health is public, and the route list
	// (names, listen addresses, live connection counts) maps the deployment
	// for anyone on the internet. Not authenticating a key here is deliberate:
	// a bcrypt check per request on a public endpoint is a CPU lever.
	if s.authMW == nil || (s.trustLoopback && loopbackTrusted(r)) {
		resp.ClusterName = cfg.Cluster.Name
		if s.routeStats != nil {
			resp.Routes = s.routeStats()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		s.log.Error("encoding health response", "err", err)
	}
}

// handleMetrics serves the Prometheus metrics exposition when a handler is
// wired; otherwise it reports that metrics are unconfigured.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.metricsHandler == nil {
		http.Error(w, "metrics not configured", http.StatusServiceUnavailable)
		return
	}
	s.metricsHandler.ServeHTTP(w, r)
}

// handleReady is a readiness probe. When a readiness func is registered
// (SetReadinessFunc) it aggregates subsystem health and returns 503 with the
// reason if anything is not ready (production audit I3); otherwise it reports
// ready, since reaching this handler means boot completed.
func (s *Server) handleReady(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if s.readinessFunc != nil {
		if err := s.readinessFunc(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"ready": false, "reason": err.Error()})
			return
		}
	}
	if err := json.NewEncoder(w).Encode(map[string]bool{"ready": true}); err != nil {
		s.log.Error("encoding ready response", "err", err)
	}
}

// Listen binds the management address now, so a busy port is a startup
// error instead of a log line from a goroutine. Without it the process kept
// running with no management API: no /health, no auth'd API, and on Windows
// no way for `gubern stop` (which goes through /internal/shutdown) to reach it.
func (s *Server) Listen() error {
	ln, err := listenExclusive(s.srv.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	return nil
}

// Start begins serving in a background goroutine on the listener from Listen
// (or binds itself if Listen wasn't called). It returns immediately; serve
// errors other than graceful shutdown are logged.
func (s *Server) Start() {
	go func() {
		s.log.Info("management API listening", "addr", s.srv.Addr)
		var err error
		if s.ln != nil {
			err = s.srv.Serve(s.ln)
		} else {
			err = s.srv.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			s.log.Error("management API stopped unexpectedly", "err", err)
		}
	}()
	if s.tlsSrv != nil {
		for _, ln := range s.tlsLns {
			go func(ln net.Listener) {
				s.log.Info("management API listening (TLS)", "addr", ln.Addr().String(), "fingerprint", s.mgmtTLS.Fingerprint)
				if err := s.tlsSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
					s.log.Error("management TLS listener stopped unexpectedly", "addr", ln.Addr().String(), "err", err)
				}
			}(ln)
		}
	}
}

// StartCleanup runs the background sweeps that bound the rate-limiter maps
// (per-IP agent limiter, per-key limiter, burst-protection windows/bans) so
// none grows without bound under a churn of distinct IPs/keys (production
// audit H5). It returns when ctx is cancelled.
func (s *Server) StartCleanup(ctx context.Context) {
	go s.agentLimiter.StartCleanup(ctx)
	go s.keyLimiter.StartCleanup(ctx)
	go s.burst.StartCleanup(ctx)
}

// Shutdown gracefully stops the server, respecting ctx's deadline.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.tlsSrv != nil {
		if err := s.tlsSrv.Shutdown(ctx); err != nil {
			_ = s.srv.Shutdown(ctx)
			return err
		}
	}
	return s.srv.Shutdown(ctx)
}
