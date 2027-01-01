// Package config implements Gubern's CUE-based configuration engine (build
// plan M1.2).
//
// The user edits a single gubern.cue file. At startup it is unified against the
// embedded master schema (config/schema.cue). If it violates any type or
// constraint, or declares an unknown field, loading fails with the offending
// file, line, and field path and the process exits 1 — config is always valid
// or rejected, never validated lazily at first use (Non-Negotiable Rule #3).
//
// A loaded Config is exposed as plain typed Go structs. A Holder wraps the
// active *Config behind an atomic pointer so it can be read from many
// goroutines while SIGHUP-driven reloads swap it atomically (see reload.go).
//
// Secrets never appear in config — only secret names (Rule #2).
package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
)

// DefaultPath is where Gubern looks for the config file when none is
// specified; LegacyPath is the pre-rename name, still used when it exists and
// DefaultPath doesn't (see ResolvePath).
const (
	DefaultPath = "gubern.cue"
	LegacyPath  = "vortex.cue"
)

// ResolvePath returns the config file to use for path: path itself when it
// names a file explicitly, otherwise DefaultPath, or LegacyPath when only a
// pre-rename vortex.cue is present.
func ResolvePath(path string) string {
	if path != "" && path != DefaultPath {
		return path
	}
	if _, err := os.Stat(DefaultPath); err != nil {
		if _, lerr := os.Stat(LegacyPath); lerr == nil {
			return LegacyPath
		}
	}
	return DefaultPath
}

// Config is the fully-typed, validated configuration. It is produced by Load
// and is safe to treat as immutable; reloads create a new Config rather than
// mutating an existing one.
type Config struct {
	Cluster       Cluster       `json:"cluster"`
	TLS           TLS           `json:"tls"`
	Routes        []Route       `json:"routes"`
	Security      Security      `json:"security"`
	Secrets       Secrets       `json:"secrets"`
	Observability Observability `json:"observability"`
	Agents        Agents        `json:"agents"`
	Servers       []Server      `json:"servers,omitempty"`
	Nodes         Nodes         `json:"nodes"`

	// hash is the SHA-256 of the canonical JSON encoding of the config,
	// computed once at load time. It lets /health report which config is live
	// so a reload can be verified externally.
	hash string
}

// Server mirrors #Server in schema.cue: an SSH-reachable host for the DevOps
// agent (M16). Password/KeyPath are credentials — prefer KeyPath.
type Server struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	KeyPath  string `json:"key_path,omitempty"`
	Password string `json:"password,omitempty"`
}

// Cluster mirrors #Cluster in schema.cue.
type Cluster struct {
	Name       string   `json:"name"`
	Nodes      []string `json:"nodes"`
	GossipPort int      `json:"gossip_port"`
	RaftPort   int      `json:"raft_port"`
	// ForwardTransport ("http" or "mtls") and ForwardPort carry a member's
	// writes to the leader.
	ForwardTransport string `json:"forward_transport"`
	ForwardPort      int    `json:"forward_port"`
}

// TLS mirrors #TLS.
type TLS struct {
	ACMEEmail  string `json:"acme_email"`
	Provider   string `json:"provider"`
	MinVersion string `json:"min_version"`
}

// Backend mirrors #Backend.
type Backend struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Weight int    `json:"weight"`
}

// HealthCheck mirrors #HealthCheck.
type HealthCheck struct {
	Path     string `json:"path"`
	Interval string `json:"interval"`
}

// RateLimit mirrors #RateLimit.
type RateLimit struct {
	RPM   int `json:"rpm"`
	Burst int `json:"burst"`
}

// Route mirrors #Route. Pointer fields are optional in the schema.
type Route struct {
	Name        string       `json:"name"`
	Protocol    string       `json:"protocol"`
	Host        string       `json:"host,omitempty"`
	Listen      int          `json:"listen,omitempty"`
	Backends    []Backend    `json:"backends"`
	HealthCheck *HealthCheck `json:"health_check,omitempty"`
	RateLimit   *RateLimit   `json:"rate_limit,omitempty"`
	Timeout     string       `json:"timeout,omitempty"`
	IdleTimeout string       `json:"idle_timeout,omitempty"`
	MTLS        bool         `json:"mtls"`
	Plugins     []string     `json:"plugins"`
	NamespaceID string       `json:"namespace_id,omitempty"`
}

// Security mirrors #Security.
type Security struct {
	BlockTor    bool     `json:"block_tor"`
	BlockClouds bool     `json:"block_clouds"`
	IPAllowlist []string `json:"ip_allowlist"`
	Presence    Presence `json:"presence"`
}

// Nodes mirrors #Nodes: execution nodes (E10), off by default.
type Nodes struct {
	Enabled bool `json:"enabled"`
}

// Presence mirrors #Presence: at-PC confirmation with WebAuthn.
type Presence struct {
	Enabled             bool   `json:"enabled"`
	Listen              string `json:"listen"`
	AllowBackupEligible bool   `json:"allow_backup_eligible"`
}

// Secrets mirrors #Secrets — names only, never values.
type Secrets struct {
	Store string   `json:"store"`
	Keys  []string `json:"keys"`
	// DeprecatedInjectEnv records a leftover `inject_env` setting so it can
	// be reported. It has no effect: nothing ever injected secrets into a
	// process, so the setting was removed rather than left promising it.
	DeprecatedInjectEnv *bool `json:"inject_env,omitempty"`
}

// Deprecations lists settings in cfg (or the environment) that are accepted
// for compatibility but shouldn't be used: ones that no longer do anything,
// and a password written in the config. Each is a message for the operator.
// Startup logs them and `gubern check` prints them.
func Deprecations(cfg *Config) []string {
	var out []string
	if cfg != nil && cfg.Secrets.DeprecatedInjectEnv != nil {
		out = append(out, "secrets.inject_env is no longer supported and is ignored "+
			"(Gubern never injected secrets into processes); remove it from the config")
	}
	if cfg != nil {
		for _, srv := range cfg.Servers {
			if srv.Password != "" {
				out = append(out, fmt.Sprintf("servers: %q has its SSH password in the config file, readable by anyone who can read the file; "+
					"set key_path to an SSH key instead (password still works, but will be removed)", srv.Name))
			}
		}
	}
	for _, name := range []string{envPrefix + "SECRETS_INJECT_ENV", "VORTEX_SECRETS_INJECT_ENV"} {
		if _, set := os.LookupEnv(name); set {
			out = append(out, name+" is no longer supported and is ignored; unset it")
		}
	}
	return out
}

// Observability mirrors #Observability.
type Observability struct {
	MetricsPath   string    `json:"metrics_path"`
	Tracing       bool      `json:"tracing"`
	TraceEndpoint string    `json:"trace_endpoint"`
	LogLevel      string    `json:"log_level"`
	LogSink       string    `json:"log_sink"`
	LogFile       string    `json:"log_file"`
	LogSampling   bool      `json:"log_sampling"`
	LogRotate     LogRotate `json:"log_rotate"`
}

// Agents mirrors #Agents.
// LSP mirrors #LSP.
type LSP struct {
	// ProjectCode names the languages whose servers may start although they
	// can run the project's code.
	ProjectCode []string `json:"project_code"`
}

type Agents struct {
	LocalTools LocalTools  `json:"local_tools"`
	Policy     AgentPolicy `json:"policy"`
	// LSP is agents.lsp.
	LSP LSP `json:"lsp"`
	// LegacyDispatch is agents.legacy_dispatch; nil (a config built in Go,
	// not from CUE) means false, the default: one engine (R3 G-5).
	LegacyDispatch *bool `json:"legacy_dispatch,omitempty"`
	// DefaultMode is agents.default_mode; "" means assist (decision D17).
	DefaultMode string `json:"default_mode,omitempty"`
	// ChannelMode is agents.channel_mode, the mode channel messages run in;
	// "" means assist (decision D17). ChannelModes overrides it per channel
	// (telegram, discord, slack, whatsapp).
	ChannelMode  string            `json:"channel_mode,omitempty"`
	ChannelModes map[string]string `json:"channel_modes,omitempty"`
	// DefaultAutonomyLevel and ChannelAutonomyLevel are the canonical form
	// of DefaultMode and ChannelMode (owner decision Q-4): "L1" or "L2";
	// when set they win. See EffectiveDefaultMode.
	DefaultAutonomyLevel string `json:"default_autonomy_level,omitempty"`
	ChannelAutonomyLevel string `json:"channel_autonomy_level,omitempty"`
	// MemoryCompiler is agents.memory_compiler: "" or "new" builds each
	// turn's prompt with the context compiler (memory engine M1); "legacy"
	// sends every message every turn (the rollback).
	MemoryCompiler string `json:"memory_compiler,omitempty"`
}

// EffectiveDefaultMode is the mode new chats start in: from
// default_autonomy_level when set (L1 assist, L2 operate), else default_mode.
func (a Agents) EffectiveDefaultMode() string { return levelOr(a.DefaultAutonomyLevel, a.DefaultMode) }

// EffectiveChannelMode is the mode channel messages run in, likewise.
func (a Agents) EffectiveChannelMode() string { return levelOr(a.ChannelAutonomyLevel, a.ChannelMode) }

// levelOr maps an autonomy level onto its mode, or returns mode when no
// level is set. The schema admits only L1 and L2.
func levelOr(level, mode string) string {
	switch level {
	case "L1":
		return "assist"
	case "L2":
		return "operate"
	}
	return mode
}

// Legacy reports agents.legacy_dispatch (false unless set true). The keyword
// dispatcher is a temporary compatibility setting (R3 G-5).
func (a Agents) Legacy() bool { return a.LegacyDispatch != nil && *a.LegacyDispatch }

// AgentPolicy mirrors #AgentPolicy — per-tool deny/ask lists for the local
// agent tools (validated against the tool names at startup).
type AgentPolicy struct {
	DenyTools []string `json:"deny_tools"`
	AskTools  []string `json:"ask_tools"`
}

// LocalTools mirrors #LocalTools — workspace trust for coordinator local FS tools.
type LocalTools struct {
	TrustedRoot string  `json:"trusted_root"`
	AutoMode    bool    `json:"auto_mode"`
	Sandbox     Sandbox `json:"sandbox"`
	Browser     string  `json:"browser"`
}

// Sandbox mirrors #Sandbox — the OS boundary for run_terminal commands.
type Sandbox struct {
	Mode         string   `json:"mode"`
	Network      string   `json:"network"`
	Windows      string   `json:"windows"`
	MaxProcesses int      `json:"max_processes"`
	MemoryMB     int      `json:"memory_mb"`
	ReadPaths    []string `json:"read_paths"`
}

// LogRotate mirrors #LogRotate.
type LogRotate struct {
	Enabled    bool `json:"enabled"`
	MaxSizeMB  int  `json:"max_size_mb"`
	MaxAgeDays int  `json:"max_age_days"`
	MaxBackups int  `json:"max_backups"`
	Compress   bool `json:"compress"`
}

// Hash returns the SHA-256 hex digest of this config's canonical encoding.
func (c *Config) Hash() string { return c.hash }

// computeHash sets c.hash from the canonical JSON encoding of c.
func (c *Config) computeHash() error {
	b, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("hashing config: %w", err)
	}
	sum := sha256.Sum256(b)
	c.hash = fmt.Sprintf("%x", sum[:])
	return nil
}

// Holder is a thread-safe container for the active *Config. Many goroutines may
// call Get concurrently; Store atomically swaps in a new Config during reload.
type Holder struct {
	v atomic.Pointer[Config]
}

// NewHolder returns a Holder pre-loaded with cfg.
func NewHolder(cfg *Config) *Holder {
	h := &Holder{}
	h.v.Store(cfg)
	return h
}

// Get returns the currently active config. Never nil once initialized.
func (h *Holder) Get() *Config { return h.v.Load() }

// Store atomically replaces the active config.
func (h *Holder) Store(cfg *Config) { h.v.Store(cfg) }
