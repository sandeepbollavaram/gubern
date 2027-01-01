package devops

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/agents"
)

// Notifier delivers DevOps alerts. Satisfied by *messaging.Router via an
// adapter (keeps devops decoupled from messaging). Nil-safe at call sites.
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}

// DevOpsAgent orchestrates SSH/Docker/Nginx operations on connected servers.
//
//nolint:revive // DevOpsAgent name is mandated by the M16 spec
type DevOpsAgent struct {
	gateway  agents.AIGateway
	notifier Notifier
	approver func(action string) bool

	server *Server
	docker *DockerManager
	nginx  *NginxManager

	// ledger, when set, fences this agent's side-effecting actions so a
	// crash-resumed orchestration task replays their recorded outcome instead
	// of re-running them (production audit H3, increment 2). Optional: without
	// it the agent behaves exactly as before (at-least-once).
	ledger *agents.EffectLedger
}

// NewDevOpsAgent constructs a DevOps agent. approver gates mutating ops.
func NewDevOpsAgent(gateway agents.AIGateway, notifier Notifier, approver func(action string) bool) *DevOpsAgent {
	return &DevOpsAgent{gateway: gateway, notifier: notifier, approver: approver}
}

// SetEffectLedger enables side-effect fencing for this agent's mutating
// operations (restart, install, nginx changes, arbitrary remote commands).
func (a *DevOpsAgent) SetEffectLedger(l *agents.EffectLedger) { a.ledger = l }

// fence runs a side-effecting action at most once per (effect scope, action).
// Under a durable orchestration task, a resumed attempt that reaches the same
// action replays its recorded result instead of re-executing it — the audit's
// H3 scenario is a devops command running a second time after a crash.
//
// Outside an effect scope, or with no ledger wired, it simply runs the action:
// interactive devops requests are not resumable and must never be replayed.
// Only successful outcomes are journaled, so a failed action is retried
// normally on resume rather than replaying its error.
func (a *DevOpsAgent) fence(ctx context.Context, action string, fn func() (string, error)) (string, error) {
	scope, scoped := agents.EffectScope(ctx)
	if !scoped || a.ledger == nil {
		return fn()
	}
	key := a.ledger.CallKey(scope, "devops:"+action, nil)
	if recorded, hit := a.ledger.Lookup(scope, key); hit {
		return recorded, nil
	}
	out, err := fn()
	if err != nil {
		return out, err
	}
	if cerr := a.ledger.Commit(scope, key, out); cerr != nil {
		slog.Default().Warn("devops: journaling effect", "action", action, "scope", scope, "err", cerr)
	}
	return out, nil
}

// Connect establishes an SSH connection to host and builds the sub-managers.
func (a *DevOpsAgent) Connect(ctx context.Context, host, user, keyPath string) error {
	ssh, err := NewSSHClient(SSHConfig{Host: host, User: user, KeyPath: keyPath})
	if err != nil {
		return err
	}
	if err := ssh.Connect(ctx); err != nil {
		return err
	}
	return a.attach(ctx, ssh)
}

// attach builds the Server + managers from a connected SSH client.
func (a *DevOpsAgent) attach(ctx context.Context, ssh *SSHClient) error {
	srv, err := newServerWithRunner(ctx, ssh)
	if err != nil {
		return err
	}
	srv.ssh = ssh // keep the concrete client so nginx can write files
	srv.SetApprover(a.approver)
	a.server = srv
	a.docker = NewDockerManager(srv)
	a.nginx = NewNginxManager(srv)
	return nil
}

// Servers returns the connected server hostnames (currently one).
func (a *DevOpsAgent) Servers() []string {
	if a.server == nil {
		return nil
	}
	info, err := a.server.SystemInfo()
	if err != nil || info.Hostname == "" {
		return []string{"connected"}
	}
	return []string{info.Hostname}
}

// Handle routes a natural-language DevOps request to the right operation,
// streaming progress via progressFn.
func (a *DevOpsAgent) Handle(ctx context.Context, msg string, progressFn func(string)) (string, error) {
	if a.server == nil {
		return "", fmt.Errorf("devops: no server connected")
	}
	emit := func(s string) {
		if progressFn != nil {
			progressFn(s)
		}
	}
	low := strings.ToLower(strings.TrimSpace(msg))

	switch {
	case strings.Contains(low, "server status"), strings.Contains(low, "system info"),
		strings.Contains(low, "disk space"), strings.Contains(low, "memory"):
		emit("📊 Gathering system info…")
		return a.SystemInfoText(ctx)

	case strings.Contains(low, "docker ps"), strings.Contains(low, "list containers"):
		emit("🐳 Listing containers…")
		return a.ContainersText(ctx)

	case strings.HasPrefix(low, "docker logs "):
		return a.ContainerLogs(ctx, strings.TrimSpace(msg[len("docker logs "):]), 100)

	case strings.HasPrefix(low, "restart "):
		return a.RestartService(ctx, strings.TrimSpace(msg[len("restart "):]), emit)

	case strings.HasPrefix(low, "install "):
		return a.InstallPackage(ctx, strings.TrimSpace(msg[len("install "):]), emit)

	case strings.HasPrefix(low, "add nginx site "):
		// Default upstream localhost:3000 unless the message names a port.
		return a.AddNginxSite(ctx, strings.TrimSpace(msg[len("add nginx site "):]), "http://localhost:3000", emit)

	case strings.HasPrefix(low, "enable ssl "):
		domain := strings.TrimSpace(msg[len("enable ssl "):])
		return a.EnableSSL(ctx, domain, "admin@"+domain, emit)

	default:
		// General command, run via the approval gate with streamed output.
		emit("$ " + msg)
		return a.RunCommand(ctx, msg, progressFn)
	}
}

// ErrNoServer: no server is connected, so no DevOps operation can run.
var ErrNoServer = fmt.Errorf("devops: no server connected")

// The typed DevOps operations (R3 G-1). Handle maps chat words onto them; the
// coordinator's typed tools call them directly (through internal/cmd), each
// with its own ToolSpec, so every operation passes the decision point. The
// mutating ones are fenced (at most once per effect scope) and approval-gated:
// by the server's approver, or by the decision point's approval carried in
// ctx (WithPreApproval).

// SystemInfoText reports hostname, CPU, memory, disk, uptime and load.
func (a *DevOpsAgent) SystemInfoText(_ context.Context) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	info, err := a.server.SystemInfo()
	if err != nil {
		return "", err
	}
	return formatSystemInfo(info), nil
}

// ContainersText lists the server's containers.
func (a *DevOpsAgent) ContainersText(ctx context.Context) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	cs, err := a.docker.ListContainers(ctx)
	if err != nil {
		return "", err
	}
	return formatContainers(cs), nil
}

// ContainerLogs returns the last lines of a container's log.
func (a *DevOpsAgent) ContainerLogs(ctx context.Context, name string, lines int) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	return a.docker.Logs(ctx, name, lines)
}

// RestartService restarts a systemd service (approval-gated, fenced).
func (a *DevOpsAgent) RestartService(ctx context.Context, service string, emit func(string)) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	return a.fence(ctx, "restart:"+service, func() (string, error) {
		say(emit, "🔄 Restarting "+service+"…")
		if err := a.server.ServiceRestart(ctx, service); err != nil {
			return "", err
		}
		return "✓ Restarted " + service, nil
	})
}

// InstallPackage installs package(s) with the server's package manager
// (validated, approval-gated, fenced).
func (a *DevOpsAgent) InstallPackage(ctx context.Context, pkg string, emit func(string)) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	return a.fence(ctx, "install:"+pkg, func() (string, error) {
		say(emit, "📦 Installing "+pkg+"…")
		if err := a.server.InstallPackage(ctx, pkg); err != nil {
			return "", err
		}
		return "✓ Installed " + pkg, nil
	})
}

// AddNginxSite adds an nginx reverse-proxy site (validated, approval-gated,
// fenced).
func (a *DevOpsAgent) AddNginxSite(ctx context.Context, domain, upstream string, emit func(string)) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	return a.fence(ctx, "nginx-site:"+domain, func() (string, error) {
		say(emit, "🌐 Adding nginx site "+domain+"…")
		if err := a.nginx.AddSite(ctx, domain, upstream, false); err != nil {
			return "", err
		}
		return "✓ Added nginx site " + domain, nil
	})
}

// EnableSSL requests a certificate for an nginx site (validated,
// approval-gated, fenced).
func (a *DevOpsAgent) EnableSSL(ctx context.Context, domain, email string, emit func(string)) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	return a.fence(ctx, "enable-ssl:"+domain, func() (string, error) {
		say(emit, "🔒 Enabling SSL for "+domain+"…")
		if err := a.nginx.EnableSSL(ctx, domain, email); err != nil {
			return "", err
		}
		return "✓ SSL enabled for " + domain, nil
	})
}

// RunCommand runs a shell command on the server with streamed output
// (approval-gated, fenced: the audit's H3 scenario is a devops command
// re-executing after a crash).
func (a *DevOpsAgent) RunCommand(ctx context.Context, command string, stream func(string)) (string, error) {
	if a.server == nil {
		return "", ErrNoServer
	}
	return a.fence(ctx, "command:"+command, func() (string, error) {
		return a.server.RunCommand(ctx, command, stream)
	})
}

func say(emit func(string), s string) {
	if emit != nil {
		emit(s)
	}
}

// --- formatting -------------------------------------------------------------

func formatSystemInfo(i *SystemInfo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Host: %s (%s/%s)\n", i.Hostname, i.OS, i.Arch)
	fmt.Fprintf(&b, "CPUs: %d  Memory: %d MB  Disk: %d GB\n", i.CPUs, i.MemoryMB, i.DiskGB)
	fmt.Fprintf(&b, "Uptime: %s\nLoad: %s", i.Uptime, i.LoadAvg)
	return b.String()
}

func formatContainers(cs []Container) string {
	if len(cs) == 0 {
		return "No running containers."
	}
	var b strings.Builder
	for _, c := range cs {
		fmt.Fprintf(&b, "%s  %s  %s  %s\n", c.Name, c.Image, c.Status, c.Ports)
	}
	return strings.TrimRight(b.String(), "\n")
}
