// Package archtest holds repository-wide architecture tests (R3, "no effector
// bypasses the decision point"). It has no production code.
//
// The rules pin today's reviewed shape so a new path to an effect can't
// appear unnoticed:
//
//  1. Effector packages (things that change machines, servers or data) are
//     wired only from the composition root, internal/cmd, which hands them
//     to the agent runtime (typed tools, approvals) or to an audited operator
//     service. Nothing else may import them.
//  2. Starting processes (os/exec) is confined to a reviewed list of files,
//     each with the reason it is allowed.
//
// A failure here is not a test to "fix" by widening a list: route the new
// effect through the broker (a ToolSpec'd tool) or an audited operator
// service, then add the entry with its reason in the same change, for review.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/sandeepbollavaram/vortex/"

// repoRoot is the repository root (this file lives in internal/archtest).
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("can't locate the test file")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// imports maps each non-test Go file (slash path relative to the root) to the
// import paths it uses.
func imports(t *testing.T) map[string][]string {
	t.Helper()
	root := repoRoot(t)
	out := map[string][]string{}
	fset := token.NewFileSet()
	for _, top := range []string{"cmd", "internal", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || n == "node_modules" || strings.HasPrefix(n, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, perr := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
			if perr != nil {
				return perr
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			for _, im := range f.Imports {
				v, _ := strconv.Unquote(im.Path.Value)
				out[rel] = append(out[rel], v)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", top, err)
		}
	}
	if len(out) < 100 {
		t.Fatalf("only %d Go files found; is the root right?", len(out))
	}
	return out
}

// effectors: package → the packages allowed to import it, and why.
var effectors = map[string]map[string]string{
	"internal/devops":   {"internal/cmd": "wired into the coordinator; approvals through the approval service (brokerApprovalFunc)"},
	"internal/forge":    {"internal/cmd": "build jobs wired into the coordinator"},
	"internal/pipeline": {"internal/cmd": "data pipeline wired into the coordinator"},
	"internal/research": {"internal/cmd": "research agent wired into the coordinator"},
	"internal/studio":   {"internal/cmd": "opt-in Studio (GUBERN_STUDIO_WORKSPACE): person-operated, behind authz"},
	"internal/browser":  {"internal/cmd": "browse tool wiring (egress proxy)"},
	// E10: remote execution. The node_run tool is ToolSpec'd, human-only and
	// ask-always; the API routes are the node protocol behind nodes:connect and
	// the owner's at-PC enrolment, off unless nodes.enabled.
	"internal/nodes": {
		"internal/cmd": "wiring (server) and the gubern node commands",
		"internal/api": "operator service: enrol at the PC, revoke; the node protocol behind nodes:connect",
	},
	"internal/healing": {"internal/cmd": "watchdog wiring"},
	"internal/pcfiles": {
		"internal/cmd": "wiring",
		"internal/api": "operator service: owner switch, scopes files:read/files:write, every call audited",
	},
	"internal/gitops": {
		"internal/cmd": "push approvals (gitPushBackend, PushApproved)",
		"internal/api": "operator service: status/diff read; commit audited; push only through an approval",
	},
	"internal/connectors": {
		"internal/cmd": "wiring",
		"internal/api": "operator service: enable/disable connectors (HIGH approval)",
	},
	"internal/sandbox": {
		"internal/cmd":        "wiring",
		"internal/agents":     "run_terminal runs inside it",
		"internal/api":        "reports the sandbox in effect (read-only info)",
		"internal/connectors": "MCP stdio servers run inside it",
		"internal/forge":      "builds run inside it",
		"internal/nodes":      "a node runs approved commands only inside an isolating sandbox",
	},
}

func pkgOf(file string) string { return filepath.ToSlash(filepath.Dir(file)) }

func TestNoBypass_EffectorsOnlyWiredFromReviewedPackages(t *testing.T) {
	var bad []string
	for file, ims := range imports(t) {
		for _, im := range ims {
			pkg, ok := strings.CutPrefix(im, module)
			if !ok {
				continue
			}
			allowed, isEffector := effectors[pkg]
			if !isEffector {
				continue
			}
			from := pkgOf(file)
			if from == pkg || strings.HasPrefix(from, pkg+"/") {
				continue // the package itself and its subpackages
			}
			if _, ok := allowed[from]; !ok {
				bad = append(bad, file+" imports "+pkg)
			}
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("effector imported outside the reviewed wiring: %s (route it through a ToolSpec'd tool or an audited operator service; see the package comment)", b)
	}
}

// execAllowed: the files that may start processes, and why. Anything else
// must reach a process through one of these.
var execAllowed = map[string]string{
	"internal/agents/local_tools.go":           "run_terminal: approval or Auto Mode in the trusted root, then runContained (sandbox)",
	"internal/agents/tools.go":                 "RunCommandTool: command allowlist, approval required (release builds can't waive it)",
	"internal/agents/git_tools.go":             "git tools behind ToolSpecs (vcs-write asks)",
	"internal/agents/gitcheckpoint.go":         "per-step git checkpoints in a private ref",
	"internal/agents/lsp.go":                   "operator-configured language server",
	"internal/agents/proctree_unix.go":         "kills a command's process tree",
	"internal/agents/proctree_windows.go":      "kills a command's process tree",
	"internal/browser/browser.go":              "finds the Chromium binary (LookPath)",
	"internal/cmd/selfupdate.go":               "signed self-update",
	"internal/cmd/selfupdate_unix.go":          "signed self-update",
	"internal/cmd/selfupdate_windows.go":       "signed self-update",
	"internal/connectors/manager.go":           "MCP stdio servers the operator enabled (HIGH approval)",
	"internal/forge/builder.go":                "Forge builds",
	"internal/forge/dependency.go":             "Forge dependency checks",
	"internal/forge/sandbox.go":                "Forge build sandbox",
	"internal/gitops/gitops.go":                "git panel: read, audited commit, approval-bound push",
	"internal/healing/watchdog.go":             "restarts the configured gubern binary",
	"internal/perf/tuner.go":                   "operator-run sysctl tuning",
	"internal/sandbox/appcontainer_windows.go": "the sandbox itself",
	"internal/sandbox/bwrap_linux.go":          "the sandbox itself",
	"internal/sandbox/job_windows.go":          "the sandbox itself",
	"internal/sandbox/sandbox.go":              "the sandbox itself",
	"internal/service/install.go":              "OS service installation (operator CLI)",
	"internal/skills/install.go":               "skill install behind a HIGH approval",
	"internal/studio/codeserver.go":            "opt-in Studio: code-server",
	"internal/studio/gitpanel.go":              "opt-in Studio: git panel",
	"internal/studio/terminal.go":              "opt-in Studio: the person's terminal",
	"internal/testutil/process.go":             "test helper (not linked into the binary)",
}

func TestNoBypass_ProcessesStartOnlyInReviewedFiles(t *testing.T) {
	seen := map[string]bool{}
	var bad []string
	for file, ims := range imports(t) {
		for _, im := range ims {
			if im != "os/exec" {
				continue
			}
			seen[file] = true
			if _, ok := execAllowed[file]; !ok {
				bad = append(bad, file)
			}
		}
	}
	sort.Strings(bad)
	for _, f := range bad {
		t.Errorf("%s starts processes (os/exec) but isn't a reviewed entry point; route it through run_terminal/the sandbox or add it with its reason", f)
	}
	// Keep the list honest: a stale entry hides the next real addition.
	for f := range execAllowed {
		if !seen[f] {
			t.Errorf("execAllowed lists %s, which no longer imports os/exec; remove the entry", f)
		}
	}
}

// TestNoBypass_NoOtherProcessStarts: os/exec isn't the only way to start a
// process. os.StartProcess, syscall's fork/exec and the Windows
// CreateProcess/ShellExecute calls would bypass the reviewed entry points
// above unnoticed (E3 round 2, Info). None are used today; one appearing
// must be routed through the sandbox or reviewed and listed here.
func TestNoBypass_NoOtherProcessStarts(t *testing.T) {
	root := repoRoot(t)
	calls := []string{"os.StartProcess(", "syscall.StartProcess(", "syscall.ForkExec(", "syscall.Exec(",
		"windows.CreateProcess(", "windows.CreateProcessAsUser(", "windows.ShellExecute(", "procCreateProcessW", "ShellExecuteW"}
	var bad []string
	for _, top := range []string{"cmd", "internal", "pkg"} {
		_ = filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || n == "node_modules" || strings.HasPrefix(n, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			for _, c := range calls {
				if strings.Contains(string(b), c) {
					rel, _ := filepath.Rel(root, p)
					bad = append(bad, filepath.ToSlash(rel)+" uses "+strings.TrimSuffix(c, "("))
				}
			}
			return nil
		})
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: starts processes outside os/exec's reviewed entry points", b)
	}
}

// agents.RunShell runs a shell command with no approval of its own, and the
// exec list above can't see its callers. Only execution nodes may use it: the
// node runs it for a signed grant that a person's approval produced.
func TestNoBypass_RunShellOnlyFromNodes(t *testing.T) {
	root := repoRoot(t)
	allowed := map[string]string{
		"internal/agents/local_tools.go": "defines it",
		"internal/nodes/agent.go":        "runs a verified, single-use grant inside an isolating sandbox",
	}
	seen := map[string]bool{}
	for file := range imports(t) {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "RunShell(") {
			continue
		}
		seen[file] = true
		if _, ok := allowed[file]; !ok {
			t.Errorf("%s uses agents.RunShell: a shell command must go through run_terminal and its approval", file)
		}
	}
	for file := range allowed {
		if !seen[file] {
			t.Errorf("the RunShell list names %s, which no longer uses it; remove the entry", file)
		}
	}
}
