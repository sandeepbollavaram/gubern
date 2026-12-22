package agents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Typed specialist tools (R3 G-1, decision D20). The specialists that the
// keyword dispatcher used to call directly (research, DevOps, Forge builds,
// data pipelines) are offered to the agent loop as typed tools instead, so
// every one of their actions passes the decision point like any other tool:
// ToolSpec risk class → mode → policy → approval (bound to the chat's session
// and the call's parameters) → effect fence → events and audit.
//
// The implementations live in effector packages that only internal/cmd may
// import (internal/archtest). This package defines the contracts; cmd plugs
// them in through CoordinatorConfig.

// DevOpsOps runs one typed DevOps operation. Approved is set only by
// ExecuteApproved, after the decision point approved this exact call; the
// implementation must then run it without asking again (and must ask, or
// refuse, when Approved is false and the operation changes the server).
type DevOpsOps interface {
	DevOps(ctx context.Context, call DevOpsCall) (string, error)
}

// DevOpsCall is one DevOps operation: Op is the tool name (devops_*).
type DevOpsCall struct {
	Op       string
	Args     map[string]string
	Approved bool
	// Emit receives progress lines (streamed to the run as tool output).
	Emit func(string)
}

// ErrSpecialistUnavailable: the specialist behind a tool isn't configured.
var ErrSpecialistUnavailable = errors.New("agents: this specialist isn't configured on this server")

// devopsOp describes one devops_* tool.
type devopsOp struct {
	name, desc   string
	required     []string
	optional     map[string]string // name → description
	mutating     bool
	describe     func(args map[string]string) string // the approval's description
	validateArgs func(args map[string]string) error
}

var (
	// unitName: systemd unit and container names. The devops layer shell-
	// quotes every argument; this is defence in depth against a model
	// smuggling options or separators into a name.
	unitName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:+-]{0,127}$`)
	domainName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,62}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62}[A-Za-z0-9])?)+$`)
)

func checkArg(re *regexp.Regexp, what, v string) error {
	if !re.MatchString(v) {
		return fmt.Errorf("agents: %q isn't a valid %s", v, what)
	}
	return nil
}

var devopsOps = []devopsOp{
	{name: "devops_system_info", desc: "Show the connected server's hostname, CPU, memory, disk, uptime and load."},
	{name: "devops_list_containers", desc: "List the containers on the connected server."},
	{
		name: "devops_container_logs", desc: "Show the last lines of a container's log on the connected server.",
		required: []string{"name"}, optional: map[string]string{"lines": "How many lines (default 100, at most 1000)."},
		validateArgs: func(a map[string]string) error { return checkArg(unitName, "container name", a["name"]) },
	},
	{
		name: "devops_restart_service", desc: "Restart a systemd service on the connected server (asks first).",
		required: []string{"service"}, mutating: true,
		describe:     func(a map[string]string) string { return "restart service " + a["service"] + " on the server" },
		validateArgs: func(a map[string]string) error { return checkArg(unitName, "service name", a["service"]) },
	},
	{
		name: "devops_install_package", desc: "Install package(s) with the server's package manager (asks first).",
		required: []string{"package"}, mutating: true,
		describe: func(a map[string]string) string { return "install package(s) " + a["package"] + " on the server" },
	},
	{
		name: "devops_add_nginx_site", desc: "Add an nginx reverse-proxy site on the server (asks first).",
		required: []string{"domain"}, mutating: true,
		optional: map[string]string{"upstream": "Where to proxy, e.g. http://localhost:3000 (the default)."},
		describe: func(a map[string]string) string {
			return "add nginx site " + a["domain"] + " → " + a["upstream"] + " on the server"
		},
		validateArgs: func(a map[string]string) error { return checkArg(domainName, "domain", a["domain"]) },
	},
	{
		name: "devops_enable_ssl", desc: "Request a TLS certificate for an nginx site on the server (asks first).",
		required: []string{"domain"}, mutating: true,
		optional: map[string]string{"email": "Contact email for the certificate (default admin@<domain>)."},
		describe: func(a map[string]string) string { return "enable SSL for " + a["domain"] + " on the server" },
		validateArgs: func(a map[string]string) error {
			return checkArg(domainName, "domain", a["domain"])
		},
	},
	{
		name: "devops_run_command", desc: "Run a shell command on the connected server (asks first).",
		required: []string{"command"}, mutating: true,
		describe: func(a map[string]string) string { return "run on the server: " + a["command"] },
	},
}

// DevOpsTool is one typed DevOps operation.
type DevOpsTool struct {
	op  devopsOp
	ops DevOpsOps
}

// NewDevOpsTools returns the devops_* tools over ops (nil ops: none).
func NewDevOpsTools(ops DevOpsOps) []Tool {
	if ops == nil {
		return nil
	}
	out := make([]Tool, 0, len(devopsOps))
	for _, op := range devopsOps {
		out = append(out, DevOpsTool{op: op, ops: ops})
	}
	return out
}

// Name returns the tool name.
func (t DevOpsTool) Name() string { return t.op.name }

// Description returns a human-readable summary.
func (t DevOpsTool) Description() string { return t.op.desc }

// SideEffecting reports whether the operation changes the server.
func (t DevOpsTool) SideEffecting() bool { return t.op.mutating }

// Spec is the operation's ToolSpec: reads are risk "read" (Assist may use
// them); changes are risk "exec" with a side effect, so Ask and Assist never
// reach them and Operate asks first.
func (t DevOpsTool) Spec() ToolSpec {
	props := map[string]any{}
	for _, k := range t.op.required {
		props[k] = str("The " + strings.ReplaceAll(k, "_", " ") + ".")
	}
	for k, d := range t.op.optional {
		if k == "lines" {
			props[k] = map[string]any{"type": "integer", "description": d}
			continue
		}
		props[k] = str(d)
	}
	s := ToolSpec{Name: t.op.name, Description: t.op.desc, Parameters: obj(t.op.required, props), Risk: RiskRead}
	if t.op.mutating {
		s.Risk, s.SideEffect = RiskExec, true
	}
	return s
}

// args collects and validates the operation's parameters.
func (t DevOpsTool) args(params map[string]any) (map[string]string, error) {
	a := map[string]string{}
	for _, k := range t.op.required {
		v, err := strParam(params, k)
		if err != nil {
			return nil, err
		}
		v = strings.TrimSpace(v)
		if v == "" || strings.ContainsAny(v, "\x00\r\n") {
			return nil, fmt.Errorf("agents: %s needs a single-line %s", t.op.name, k)
		}
		a[k] = v
	}
	for k := range t.op.optional {
		if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
			if strings.ContainsAny(v, "\x00\r\n") {
				return nil, fmt.Errorf("agents: %s: %s must be one line", t.op.name, k)
			}
			a[k] = strings.TrimSpace(v)
		} else if n, ok := params[k].(float64); ok {
			a[k] = fmt.Sprintf("%d", int(n))
		}
	}
	if t.op.name == "devops_add_nginx_site" && a["upstream"] == "" {
		a["upstream"] = "http://localhost:3000"
	}
	if t.op.name == "devops_enable_ssl" && a["email"] == "" {
		a["email"] = "admin@" + a["domain"]
	}
	if t.op.validateArgs != nil {
		if err := t.op.validateArgs(a); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// Execute runs a read operation, or asks for approval for a mutating one.
func (t DevOpsTool) Execute(ctx context.Context, params map[string]any) (any, error) {
	a, err := t.args(params)
	if err != nil {
		return nil, err
	}
	if t.op.mutating {
		desc := t.op.describe(a)
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool: t.op.name, Description: desc, Preview: "🖥 " + desc, Params: params,
		}}
	}
	return t.run(ctx, a, false)
}

// ExecuteApproved runs the operation the decision point approved.
func (t DevOpsTool) ExecuteApproved(ctx context.Context, params map[string]any) (any, error) {
	a, err := t.args(params)
	if err != nil {
		return nil, err
	}
	return t.run(ctx, a, true)
}

func (t DevOpsTool) run(ctx context.Context, a map[string]string, approved bool) (any, error) {
	live := agentevents.LiveWriter(ctx)
	emit := func(s string) {
		if live != nil {
			_, _ = live.Write([]byte(s + "\n"))
		}
	}
	out, err := t.ops.DevOps(ctx, DevOpsCall{Op: t.op.name, Args: a, Approved: approved, Emit: emit})
	if live != nil {
		_ = live.Close()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// --- research, build, pipeline ---------------------------------------------

// specialistTool wraps a request-in, report-out specialist (research, Forge
// build, data pipeline). Each asks first: research sends a query the model
// wrote to web search and saves a report; builds and pipelines write files.
// The approval shows the exact request, so nothing leaves the machine or
// lands on disk that the person didn't see.
type specialistTool struct {
	name, desc, param, paramDesc string
	verb                         string // for the approval: "research the web for", …
	run                          func(ctx context.Context, request string, emit func(string)) (string, error)
}

// Name returns the tool name.
func (t specialistTool) Name() string { return t.name }

// Description returns a human-readable summary.
func (t specialistTool) Description() string { return t.desc }

// SideEffecting: every specialist here writes or sends something.
func (t specialistTool) SideEffecting() bool { return true }

// Spec: research is risk "exec" (it sends a model-written query off the
// machine, like web_fetch); builds and pipelines write the workspace.
func (t specialistTool) Spec() ToolSpec {
	risk := RiskWorkspaceWrite
	if t.name == "research" {
		risk = RiskExec
	}
	return ToolSpec{
		Name: t.name, Description: t.desc, Risk: risk, SideEffect: true,
		Parameters: obj([]string{t.param}, map[string]any{t.param: str(t.paramDesc)}),
	}
}

func (t specialistTool) request(params map[string]any) (string, error) {
	v, err := strParam(params, t.param)
	if err != nil {
		return "", err
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", fmt.Errorf("agents: %s needs a %s", t.name, t.param)
	}
	if len(v) > 4000 {
		return "", fmt.Errorf("agents: %s: %s is too long (at most 4000 characters)", t.name, t.param)
	}
	return v, nil
}

// Execute asks for approval of the exact request.
func (t specialistTool) Execute(_ context.Context, params map[string]any) (any, error) {
	req, err := t.request(params)
	if err != nil {
		return nil, err
	}
	return nil, &ApprovalError{Request: ApprovalRequest{
		Tool: t.name, Description: t.verb + ": " + truncatePreview(req, 200), Preview: t.verb + ":\n" + req, Params: params,
	}}
}

// ExecuteApproved runs the approved request.
func (t specialistTool) ExecuteApproved(ctx context.Context, params map[string]any) (any, error) {
	req, err := t.request(params)
	if err != nil {
		return nil, err
	}
	live := agentevents.LiveWriter(ctx)
	emit := func(s string) {
		if live != nil {
			_, _ = live.Write([]byte(s + "\n"))
		}
	}
	out, err := t.run(ctx, req, emit)
	if live != nil {
		_ = live.Close()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SpecialistFuncs are the specialists a coordinator can offer as tools.
type SpecialistFuncs struct {
	Research ResearchFunc
	BuildApp BuildAppFunc
	Pipeline PipelineFunc
	DevOps   DevOpsOps
}

// specialistTools returns the typed tools for the configured specialists;
// session is the chat a Forge build belongs to.
func specialistTools(f SpecialistFuncs, session string) []Tool {
	var out []Tool
	if f.Research != nil {
		fn := f.Research
		out = append(out, specialistTool{
			name: "research", param: "query", paramDesc: "What to research.",
			desc: "Research a topic on the web and write a sourced report (asks first: the query goes to web search).",
			verb: "research the web for",
			run: func(ctx context.Context, q string, emit func(string)) (string, error) {
				return fn(ctx, q, emit)
			},
		})
	}
	if f.BuildApp != nil {
		fn := f.BuildApp
		out = append(out, specialistTool{
			name: "build_app", param: "request", paramDesc: "What to build, in plain words.",
			desc: "Build an app with Gubern Forge from a description (asks first: it creates a project).",
			verb: "build an app",
			run: func(ctx context.Context, r string, _ func(string)) (string, error) {
				return fn(ctx, r, session)
			},
		})
	}
	if f.Pipeline != nil {
		fn := f.Pipeline
		out = append(out, specialistTool{
			name: "run_pipeline", param: "request", paramDesc: "The analysis to run, in plain words.",
			desc: "Run a data pipeline: analyse a dataset and write results and charts (asks first).",
			verb: "run a data pipeline",
			run: func(ctx context.Context, r string, emit func(string)) (string, error) {
				return fn(ctx, r, emit)
			},
		})
	}
	out = append(out, NewDevOpsTools(f.DevOps)...)
	return out
}

// SetSpecialistOps wires the typed DevOps operations and agents.policy for
// the specialist tools (R3 G-1). Called once at startup.
func (c *Coordinator) SetSpecialistOps(ops DevOpsOps, policy ToolPolicy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.DevOpsOps = ops
	c.cfg.ToolPolicy = policy
}

// withSpecialistTools returns base plus the coordinator's specialist tools
// for session. A name a first-party tool already has is never replaced.
func (c *Coordinator) withSpecialistTools(base *ToolRegistry, session string) *ToolRegistry {
	c.mu.Lock()
	funcs := SpecialistFuncs{Research: c.cfg.Research, BuildApp: c.cfg.BuildApp, Pipeline: c.cfg.Pipeline, DevOps: c.cfg.DevOpsOps}
	policy := c.cfg.ToolPolicy
	c.mu.Unlock()
	extra := specialistTools(funcs, session)
	if len(extra) == 0 {
		return base
	}
	// agents.policy covers these tools too: wrap them on their own (the
	// base tools already carry the policy) before merging.
	own := NewToolRegistry()
	for _, t := range extra {
		_ = own.Register(t)
	}
	if err := own.ApplyPolicy(policy); err != nil {
		// The policy was validated at startup; a failure here means a bug,
		// and the safe answer is to offer none of these tools.
		slog.Warn("agents.policy could not be applied to the specialist tools; not offering them", "err", err)
		return base
	}
	reg := NewToolRegistry()
	if base != nil {
		for _, name := range base.List() {
			if t, err := base.Get(name); err == nil {
				_ = reg.Register(t)
			}
		}
	}
	for _, name := range own.List() {
		if _, err := reg.Get(name); err == nil {
			continue // a first-party tool keeps its name
		}
		if t, err := own.Get(name); err == nil {
			_ = reg.Register(t)
		}
	}
	return reg
}

// specialistToolNames lists the typed specialist tool names, so
// agents.policy may name them (KnownToolNames).
func specialistToolNames() []string {
	names := []string{"research", "build_app", "run_pipeline"}
	for _, op := range devopsOps {
		names = append(names, op.name)
	}
	return names
}
