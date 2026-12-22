package agents

// Final security gate: F8 across every tool that takes a command, and the
// language servers' environment.

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

var fgCommandParam = regexp.MustCompile(`(?i)^(command|cmd|script|shell|exec|program|args|argv|commandline|command_line)$`)

// Every spec with a command-like parameter, and every exec-risk side-effect
// tool, is one auto-approve can never answer (approvals.needsPerson keys).
func TestFG_F8_EveryCommandToolNeedsAPerson(t *testing.T) {
	type entry struct {
		name string
		spec ToolSpec
	}
	var all []entry
	for n, s := range builtinSpecs {
		all = append(all, entry{n, s})
	}
	noop := func(context.Context, string, func(string)) (string, error) { return "", nil }
	for _, tl := range specialistTools(SpecialistFuncs{Research: noop, Pipeline: noop,
		BuildApp: func(context.Context, string, string) (string, error) { return "", nil }}, "s") {
		s, _ := SpecFor(tl)
		all = append(all, entry{tl.Name(), s})
	}
	for _, op := range devopsOps {
		all = append(all, entry{op.name, ToolSpec{Name: op.name, Risk: RiskExec, SideEffect: op.mutating,
			Parameters: obj(op.required, map[string]any{})}})
		for _, r := range op.required {
			all[len(all)-1].spec.Parameters["properties"].(map[string]any)[r] = str("")
		}
	}
	all = append(all, entry{"node_run", ToolSpec{Name: "node_run", Risk: RiskExec, SideEffect: true, HumanOnly: true,
		Parameters: obj([]string{"command"}, map[string]any{"command": str("")})}})
	for _, e := range all {
		props, _ := e.spec.Parameters["properties"].(map[string]any)
		hasCmd := false
		for p := range props {
			if fgCommandParam.MatchString(p) {
				hasCmd = true
			}
		}
		person := approvals.ShellAction(e.name, "") || approvals.AskAlwaysTool(e.name) || approvals.HumanOnlyTool(e.name) || e.spec.HumanOnly
		if hasCmd && !person {
			t.Errorf("FINDING: %s takes a command-like parameter but auto-approve may answer it", e.name)
		}
		if strings.Contains(e.name, "command") && !person {
			t.Errorf("FINDING: %s is a command tool auto-approve may answer", e.name)
		}
	}
	if len(all) < 20 {
		t.Fatalf("premise: only %d specs collected", len(all))
	}
}

// Language servers get none of the server's secrets, whatever their names.
func TestFG_LSPEnvCarriesNoSecrets(t *testing.T) {
	secrets := map[string]string{
		"OPENAI_API_KEY": "sk-fg", "ANTHROPIC_API_KEY": "ak-fg", "VORTEX_MASTER_KEY": "mk-fg",
		"GUBERN_API_KEY": "gk-fg", "TELEGRAM_BOT_TOKEN": "tg-fg", "GITHUB_TOKEN": "gh-fg",
		"AWS_SECRET_ACCESS_KEY": "aws-fg", "GOPACKAGESDRIVER": "C:\\evil.exe", "GOENV": "C:\\evil.env",
		"GOFLAGS": "-toolexec=C:\\evil.exe", "GOTOOLCHAIN": "go1.99.0", "CGO_ENABLED": "1",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	for _, lang := range []string{"go", "rust", "typescript", "python"} {
		env := lspEnv(lang)
		for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "VORTEX_MASTER_KEY", "GUBERN_API_KEY", "TELEGRAM_BOT_TOKEN", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "GOPACKAGESDRIVER", "GOENV"} {
			if v := fgEffective(env, k); v != "" {
				t.Errorf("lsp %s environment carries %s=%q", lang, k, v)
			}
		}
	}
	if eff := fgEffective(lspEnv("go"), "GOFLAGS"); strings.Contains(eff, "toolexec") {
		t.Errorf("gopls effective GOFLAGS keeps the server's -toolexec: %q", eff)
	}
	goEnv := lspEnv("go")
	for k, want := range map[string]string{"GOTOOLCHAIN": "local", "CGO_ENABLED": "0", "GOPROXY": "off"} {
		if got := fgEffective(goEnv, k); got != want {
			t.Errorf("gopls %s = %q, want %q", k, got, want)
		}
	}
}

func fgEffective(env []string, key string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, key) {
			v = val
		}
	}
	return v
}

// Only gopls may start unasked; the others need agents.lsp.project_code.
func TestFG_LSPOnlyGoStartsUnasked(t *testing.T) {
	AllowLSPProjectCode(nil)
	for _, lang := range []string{"rust", "typescript", "javascript", "python", "c", "GO", "Go", "go "} {
		if lspMayStart(lang) {
			t.Errorf("language %q may start without project_code", lang)
		}
	}
	if !lspMayStart("go") {
		t.Error("gopls refused")
	}
}
