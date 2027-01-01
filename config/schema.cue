// VORTEX master configuration schema (build plan M1.2).
//
// This file defines the shape, types, constraints, and defaults for the
// user-edited vortex.cue. The config engine unifies a user's vortex.cue against
// #Config below; any field that violates a type or constraint, or any unknown
// field, is rejected at startup with a file:line and field path
// (Non-Negotiable Rule #3: config is always valid or rejected).
//
// Secrets never appear here or in vortex.cue — only secret *names* (Rule #2).
package vortex

// #Config is the root schema. The user's vortex.cue is unified with this.
#Config: {
	cluster:       #Cluster
	tls:           #TLS
	routes: [...#Route]
	security:      #Security
	// nodes turns execution nodes on (off by default).
	nodes: #Nodes
	secrets:       #Secrets
	observability: #Observability
	// agents configures coordinator / local-tool behaviour (workspace trust).
	// Every field of #Agents has a default, so an absent section is complete.
	agents: #Agents
	// servers are SSH-reachable hosts the DevOps agent (M16) can manage. Empty
	// for deployments that don't use remote VPS management.
	servers: [...#Server] | *[]
}

// #Server is an SSH-reachable host the DevOps agent can manage.
#Server: {
	name:     string & !=""
	host:     string & !=""
	port:     int & >0 & <=65535 | *22
	user:     string & !=""
	key_path: string | *""
	// password is the literal SSH password. Deprecated: it sits in this file in
	// plain text, and Gubern warns when it is set. Use key_path; leave empty to use
	// a key.
	password: string | *""
}

// #Cluster describes this node's membership in a VORTEX cluster.
#Cluster: {
	// name is the cluster identifier; required, non-empty.
	name: string & !=""
	// nodes is the list of peer node addresses (IP or host). May be empty for
	// a single-node deployment.
	nodes: [...string] | *[]
	// gossip_port is the UDP SWIM gossip port — internal only, never public.
	gossip_port: int & >0 & <=65535 | *7946
	// raft_port is the TCP Raft consensus port — internal only, never public.
	raft_port: int & >0 & <=65535 | *7947
	// forward_transport is how a member sends writes to the leader: "http"
	// (signed, but readable on the network) or "mtls" (encrypted, and both
	// ends prove they hold the cluster secret). Every member must use the
	// same one.
	forward_transport: *"http" | "mtls"
	// forward_port is the listener for "mtls" — internal only, never public.
	forward_port: int & >0 & <=65535 | *7948
}

// #TLS configures certificate acquisition and the minimum protocol version.
#TLS: {
	// acme_email is the contact email for the ACME account (Let's Encrypt).
	// Required when provider is an ACME CA; we require it generally for clarity.
	acme_email: string & =~"^[^@\\s]+@[^@\\s]+\\.[^@\\s]+$"
	// provider selects the certificate source.
	provider: "letsencrypt" | "zerossl" | "internal" | *"letsencrypt"
	// min_version is the minimum negotiated TLS version.
	min_version: "TLS1.2" | "TLS1.3" | *"TLS1.2"
}

// #Backend is a single upstream target for a route.
#Backend: {
	host:    string & !=""
	port:    int & >0 & <=65535
	// weight biases load balancing across backends; defaults to 1.
	weight: int & >=0 | *1
}

// #HealthCheck describes how a route's backends are probed.
// #HealthCheck probes every backend of an http/https/h3 route with GET path
// on the interval; a backend that doesn't answer 2xx or 3xx gets no traffic
// until a probe passes. Without it, backends are still watched passively:
// five failed requests in a row take a backend out for 30 s (doubling on
// repeats, up to 5 min), never more than half the backends at once.
#HealthCheck: {
	path:     string & !="" | *"/health"
	interval: #Duration | *"10s"
}

// #RateLimit bounds request rate for a route.
#RateLimit: {
	rpm:   int & >0
	burst: int & >0 | *(div(rpm, 60) + 1)
}

// #Route is one routing rule. The protocol determines which other fields apply.
#Route: {
	// name is a unique, human-readable identifier for the route; required.
	name: string & !=""
	// protocol selects the proxy behavior for this route.
	protocol: "https" | "http" | "h3" | "tcp" | "udp" | "ws" | "grpc"

	// host is the matched Host header / SNI for L7 protocols.
	host?: string & !=""
	// listen is the local port for L4 (tcp/udp) routes.
	listen?: int & >0 & <=65535

	// backends are the upstream targets; at least one is required.
	backends: [#Backend, ...#Backend]

	// Optional cross-cutting settings.
	health_check?: #HealthCheck
	rate_limit?:   #RateLimit
	timeout?:      #Duration
	// idle_timeout ends a grpc call in which nothing was sent either way for
	// this long (default 15m). grpc routes only.
	idle_timeout?: #Duration
	mtls:          bool | *false
	plugins: [...string] | *[]
	// namespace_id assigns the route to a tenant namespace for quota
	// enforcement and isolation; empty means no tenancy.
	namespace_id: string | *""
}

// #Security configures edge-level protections.
#Security: {
	block_tor:    bool | *false
	block_clouds: bool | *false
	// ip_allowlist, when non-null, restricts access to the listed CIDRs/IPs.
	ip_allowlist: [...string] | *null
	// presence is at-PC confirmation: privileged operations at this computer
	// (audit-key rotation, later break-glass) need a WebAuthn confirmation
	// with user verification (Windows Hello), bound to that one operation, on
	// a loopback-only listener. Off by default until a real Windows Hello
	// ceremony has been verified on the machine; while off, the API-key
	// step-up applies.
	presence: #Presence
}

// #Nodes configures execution nodes (internal/nodes): other machines that
// run commands a person approved. Off by default.
#Nodes: {
	enabled: bool | *false
}

// #Presence configures at-PC confirmation (internal/presence).
#Presence: {
	enabled: bool | *false
	// listen must be 127.0.0.1:<port>; the page's origin is
	// http://localhost:<port> and the WebAuthn RP ID "localhost".
	listen: =~#"^127\.0\.0\.1:[0-9]{1,5}$"# | *"127.0.0.1:9091"
	// allow_backup_eligible admits credentials that sync to other devices
	// (passkeys). Off: device-bound credentials only.
	allow_backup_eligible: bool | *false
}

// #Secrets declares secret *names* only. Values live in the encrypted store
// (Rule #2); startup checks which declared names are set.
#Secrets: {
	store: "local" | "vault" | "aws-ssm" | "gcp-sm" | *"local"
	keys: [...string] | *[]
	// Deprecated and ignored: Gubern never injected secrets into any
	// process. Still accepted so existing configs keep loading; startup and
	// `gubern check` warn when it is set.
	inject_env?: bool
}

// #Observability configures metrics, tracing, and logging.
#Observability: {
	metrics_path:   string & =~"^/" | *"/metrics"
	tracing:        bool | *false
	trace_endpoint: string | *""
	log_level:      "debug" | "info" | "warn" | "error" | *"info"

	// Logging output and rotation (M1.5).
	log_sink:     "auto" | "stdout" | "stderr" | "file" | *"auto"
	log_file:     string | *"/var/log/vortex/vortex.log"
	log_sampling: bool | *false
	log_rotate:   #LogRotate
}

// #LogRotate configures file-based log rotation (used when log_sink is "file").
#LogRotate: {
	enabled:      bool | *true
	max_size_mb:  int & >=1 & <=10000 | *100
	max_age_days: int & >=1 | *7
	max_backups:  int & >=1 | *5
	compress:     bool | *true
}

// #Duration is a Go time.Duration string, e.g. "10s", "500ms", "30s", "1m".
#Duration: =~"^[0-9]+(ns|us|µs|ms|s|m|h)$"

// #Agents configures agent-runtime options (coordinator local tools).
#Agents: {
	local_tools: #LocalTools
	policy:      #AgentPolicy
	// lsp configures the language servers behind the read-only code tools.
	lsp: #LSP
	// legacy_dispatch: true brings back the keyword dispatcher (research,
	// DevOps, pipeline, build, file words, the AI classifier) as a temporary
	// compatibility setting (R3 G-5). The default, false, runs chat messages
	// as agent-loop runs: one engine, with events, approvals and
	// checkpoints. /agent, /team and the local slash commands (/ls, /run,
	// ...) behave the same either way.
	legacy_dispatch: bool | *false
	// memory_compiler chooses how each agent-loop turn's prompt is built.
	// "new" (the default) uses the context compiler: the rules, the goal
	// and the run ledger's digest always; recent turns while they fit the
	// model's context window; older turns left out first, with a note.
	// "legacy" sends every message every turn, as before (the rollback).
	memory_compiler: "new" | "legacy" | *"new"
	// default_mode is the mode a new chat starts in (decision D17: Assist,
	// autonomy level L1, is the initial default): "ask" answers only,
	// "assist" reads and prepares, "operate" may change things behind
	// approvals. A chat can switch at any time.
	default_mode: *"assist" | "operate" | "ask"
	// channel_mode is the mode a message from a communication channel
	// (Telegram, Discord, Slack, WhatsApp) runs in (decision D17: Assist by
	// default); channel_modes overrides it per channel.
	channel_mode: *"assist" | "operate" | "ask"
	channel_modes?: {
		telegram?: "assist" | "operate" | "ask"
		discord?:  "assist" | "operate" | "ask"
		slack?:    "assist" | "operate" | "ask"
		whatsapp?: "assist" | "operate" | "ask"
	}
	// default_autonomy_level and channel_autonomy_level are the canonical
	// form (owner decision Q-4); the modes above are their aliases. When set
	// they win: "L1" (Assisted, the mode assist) or "L2" (Approval, the mode
	// operate). L0, L3 and L4 aren't available until the server enforces
	// them, so they aren't accepted here.
	default_autonomy_level?: "L1" | "L2"
	channel_autonomy_level?: "L1" | "L2"
}

// #LSP: the Go language server runs by default, held so that it can't run
// the project's code. The others can (build scripts, plugins), and the code
// tools ask nobody, so each starts only when named here.
#LSP: {
	project_code: [..."rust" | "typescript" | "python"] | *[]
}

// #AgentPolicy is the per-tool policy for the local agent tools: tools that
// never run (and aren't offered to the model), and tools that always need an
// approval, even read-only ones and even under Auto Mode. Names are checked
// at startup; an unknown name refuses to start.
#AgentPolicy: {
	deny_tools: [...string] | *[]
	ask_tools:  [...string] | *[]
}

// #LocalTools configures real-machine FS tools (approval-gated by default).
// Auto Mode never enables global host access — it only waives repeated
// in-scope file approvals when trusted_root is set.
#LocalTools: {
	trusted_root: string | *""
	auto_mode:    bool | *false
	if auto_mode {
		trusted_root: string & !=""
	}
	sandbox: #Sandbox
	// browser gives /agent runs a "browse" tool (Phase 5, O): a fresh
	// headless Chrome or Edge per visit behind a filtering proxy, each visit
	// approved. "auto" uses an installed browser; "off" (default) doesn't.
	browser: *"off" | "auto"
}

// #Sandbox runs run_terminal commands inside an operating-system boundary
// (Phase 4). Linux uses bubblewrap: only the workspace is writable, the home
// folder is hidden, and network "off" leaves only loopback. Windows uses a Job
// Object: the whole process tree is killed together and processes and memory
// are capped, but the file system and network are not fenced (containment,
// not isolation). "auto" uses the adapter when it is available; "required"
// refuses to start without it. "isolated" also requires filesystem isolation
// (bubblewrap on Linux or windows: "appcontainer" on Windows).
#Sandbox: {
	mode:          *"auto" | "required" | "isolated" | "off"
	network:       *"on" | "off"
	// windows picks the Windows adapter: "job" contains commands (tree kill,
	// caps); "appcontainer" also fences files and network (M.8).
	windows: *"job" | "appcontainer"
	max_processes: int & >=8 & <=65536 | *256
	// memory_mb caps the whole process tree (Windows); 0 means no cap.
	memory_mb: int & >=0 | *8192
	// read_paths are extra host folders commands may read on Linux (for
	// toolchains installed outside the system folders).
	read_paths: [...string] | *[]
}
