package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/pathguard"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// Local filesystem + terminal tools give the agent real machine access (like
// Claude Code). Read-only tools (list_directory, read_file) run freely;
// mutating tools (write_file, edit_file, run_terminal, create_project) return an
// *ApprovalError and only execute after a human approves AND the request clears
// the guardrails below. This deliberately re-opens audit findings C2/C3 behind
// an approval gate, with guardrails as defence in depth (owner-approved).

// ErrDangerousAction is returned when an action matches a catastrophic,
// always-blocked pattern (e.g. rm -rf /, a fork bomb, formatting a disk, or
// writing into a Windows system directory). These are refused EVEN WITH user
// approval — they are non-recoverable system destruction, not normal edits.
// When TrustedRoot is unset there is no path/working-directory confinement:
// the approval gate is the security control (the Claude Code model). When
// TrustedRoot is set, resolveLocal enforces workspace containment (including
// symlink escape checks). Auto Mode may waive routine in-scope approvals only
// inside that trusted root; it never expands permissions.
var ErrDangerousAction = fmt.Errorf("agents: action blocked (catastrophic system destruction)")

// dangerousCommandPatterns are commands refused even after approval.
var dangerousCommandPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\brm\s+-rf\s+/(\s|$)`),          // rm -rf /
	regexp.MustCompile(`(?i)\brm\s+-rf\s+/\*`),              // rm -rf /*
	regexp.MustCompile(`(?i)\brm\s+-rf\s+\*`),               // rm -rf * with no specific path
	regexp.MustCompile(`(?i)\brm\s+-rf\s+~`),                // rm -rf ~ (home)
	regexp.MustCompile(`(?i)\bdel\s+/[fsq].*[A-Za-z]:\\?$`), // del /f /s /q C:\  (root of a drive)
	regexp.MustCompile(`(?i)\bdel\s+/[fsq].*\b[CD]:\\?(\s|$)`),
	regexp.MustCompile(`(?i)\bformat\s+[A-Za-z]:`),         // format C: / format D:
	regexp.MustCompile(`:\(\)\s*\{\s*:\|:&\s*\}\s*;`),      // fork bomb :(){ :|:& };:
	regexp.MustCompile(`(?i)\bmkfs\b`),                     // format a filesystem
	regexp.MustCompile(`(?i)\bdd\b.*\bif=/dev/zero`),       // dd if=/dev/zero …
	regexp.MustCompile(`(?i)\bdd\b.*\bof=/dev/`),           // dd to a device
	regexp.MustCompile(`(?i)>\s*/dev/sd[a-z]`),             // overwrite a disk
	regexp.MustCompile(`(?i)\bchmod\s+-R\s+777\s+/(\s|$)`), // chmod -R 777 /
}

// isDangerousCommand reports whether a command matches a blocked pattern.
func isDangerousCommand(command string) bool {
	for _, re := range dangerousCommandPatterns {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

// protectedWritePrefixes are absolute path prefixes that may never be written
// to or edited, even with approval — overwriting them bricks the OS.
var protectedWritePrefixes = []string{
	`c:\windows\system32`,
	`c:\windows`,
}

// isProtectedPath reports whether p targets a protected system directory. It
// matches the Windows system paths regardless of host OS (so the check is
// deterministic in CI on Linux too): it normalises separators and looks for a
// "c:\windows" / "c:\windows\system32" prefix in the path as written.
func isProtectedPath(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	for _, prefix := range protectedWritePrefixes {
		if norm == prefix || strings.HasPrefix(norm, prefix+`\`) {
			return true
		}
	}
	// A spelling the boundary can't reason about (a Windows device path,
	// an alternate data stream, a network path back to this computer) is
	// refused outright: it could name anything, the system paths above
	// included (E3 review F1).
	if pathguard.CheckSpelling(p) != nil {
		return true
	}
	// Gubern's own state (decision D18): config, executable, data dirs.
	return isProtectedSystemPath(p)
}

// isProtectedTree is isProtectedPath for a delete or a move, which take a
// folder's contents with them: it also refuses a folder that holds a
// protected path (E3 review F3).
func isProtectedTree(p string) bool {
	return isProtectedPath(p) || isProtectedSystemAncestor(p)
}

// LocalFSConfig configures the local FS/terminal tools.
type LocalFSConfig struct {
	// Root is the base for resolving relative paths (default: os.Getwd).
	Root string
	// TrustedRoot, when non-empty, confines all resolved paths to that
	// directory after symlink evaluation. Empty means no workspace
	// confinement (approval remains the primary control).
	TrustedRoot string
	// AutoMode, when true with a TrustedRoot, allows routine in-scope
	// write/edit/create_project actions without a repeated approval prompt.
	// Shell execution and release-build gates are unaffected. The runtime
	// enforces the boundary — prompts/models cannot expand it.
	AutoMode bool
	// RequireApproval gates mutating tools (default true via NewLocalTools).
	RequireApproval bool
	// GateSensitive keeps an approval prompt on sensitive paths (.git, hook
	// dirs, gubern.cue) even when RequireApproval is off. NewTrustedLocalTools
	// sets it for the team specialists (audit F-05).
	GateSensitive bool
	// Policy is the operator's per-tool deny/ask policy (agents.policy),
	// applied by RegisterLocalTools.
	Policy ToolPolicy
	// Sandbox, when set, runs run_terminal commands inside the platform's
	// boundary (Phase 4, M.2); SandboxConfig holds its network and limits.
	Sandbox       sandbox.Sandbox
	SandboxConfig sandbox.Config
	// SandboxInfo describes the boundary in effect (also when there is none).
	SandboxInfo sandbox.Info
}

// sandboxPolicy is the boundary for a command run in dir: the workspace
// (the trusted root, else Root) is the one writable folder.
func (cfg LocalFSConfig) sandboxPolicy(dir string) sandbox.Policy {
	ws := cfg.TrustedRoot
	if ws == "" {
		ws = cfg.Root
	}
	if ws == "" {
		ws = dir
	}
	return sandbox.Policy{Writable: ws, Dir: dir, Network: cfg.SandboxConfig.Network, Limits: cfg.SandboxConfig.Limits.ForWorkspace(ws)}
}

// resolveLocal resolves p to an absolute path. Relative paths resolve against
// Root (or the process cwd). When TrustedRoot is set, the result must stay
// inside that workspace (lexical + symlink checks). Catastrophic system paths
// remain blocked separately by isProtectedPath at write sites.
func (cfg LocalFSConfig) resolveLocal(p string) (string, error) {
	if p == "" {
		p = "."
	}
	if !filepath.IsAbs(p) {
		base := cfg.Root
		if base == "" {
			base, _ = os.Getwd()
		}
		p = filepath.Join(base, p)
	}
	// No network paths: a UNC path can be another name for a local file
	// (this computer's own admin share, by any of its addresses), one that
	// no final-path lookup turns back into its drive form, so the protected
	// boundary can't reason about it. PC files refuses them for the same
	// reason (second E3 review, R2-1).
	if isUNCPath(p) {
		return "", networkPathError(p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if isUNCPath(abs) {
		return "", networkPathError(abs)
	}
	return containInTrustedRoot(cfg.TrustedRoot, abs)
}

// isUNCPath reports whether p is a Windows network or device path (it
// starts with two separators). Elsewhere "//x" is an ordinary path.
func isUNCPath(p string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	s := strings.ReplaceAll(p, "/", `\`)
	return strings.HasPrefix(s, `\\`)
}

// networkPathError refuses a UNC path. A device-namespace spelling keeps
// the boundary's own message.
func networkPathError(p string) error {
	if pathguard.CheckSpelling(p) != nil {
		return protectedPathError(p)
	}
	return networkPathErr(p)
}

// networkPathErr is a refused UNC path; it is ErrDangerousAction for
// callers (errors.Is).
type networkPathErr string

func (e networkPathErr) Error() string {
	return fmt.Sprintf("agents: %q is a network (UNC) path; agent file tools take local drive paths only", string(e))
}

func (e networkPathErr) Is(target error) bool { return target == ErrDangerousAction }

// --- ListDirectoryTool (read-only) ------------------------------------------

// ListDirectoryTool lists a directory's entries. Read-only, no approval.
type ListDirectoryTool struct{ cfg LocalFSConfig }

// Name returns the tool name.
func (ListDirectoryTool) Name() string { return "list_directory" }

// Description returns a human-readable summary.
func (ListDirectoryTool) Description() string { return "List a local directory" }

// Execute lists params["path"] (default: working dir).
func (t ListDirectoryTool) Execute(_ context.Context, params map[string]any) (any, error) {
	p, _ := params["path"].(string)
	abs, err := t.cfg.resolveLocal(p)
	if err != nil {
		return nil, err
	}
	g := readGuard()
	if err := readProtected(g, abs); err != nil {
		return nil, err
	}
	dirents, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	// Entries that are protected state (a folder holding Gubern's data
	// directory, say) are listed by name only, marked, never sized.
	overlaps := g.Overlaps(abs)
	entries := make([]map[string]any, 0, len(dirents))
	for _, d := range dirents {
		if full := filepath.Join(abs, d.Name()); secretsInName(full) || (overlaps && g.Denied(full)) {
			entries = append(entries, map[string]any{"name": d.Name(), "type": "protected", "protected": true})
			continue
		}
		info, ierr := d.Info()
		size := int64(0)
		mod := ""
		if ierr == nil {
			size = info.Size()
			mod = info.ModTime().Format(time.RFC3339)
		}
		typ := "file"
		if d.IsDir() {
			typ = "dir"
		}
		entries = append(entries, map[string]any{
			"name": d.Name(), "type": typ, "size": size, "modified": mod,
		})
	}
	return map[string]any{"path": abs, "entries": entries}, nil
}

// --- ReadLocalFileTool (read-only) ------------------------------------------

// ReadLocalFileTool reads a real file. Read-only, no approval.
type ReadLocalFileTool struct{ cfg LocalFSConfig }

// Name returns the tool name.
func (ReadLocalFileTool) Name() string { return "read_file" }

// Description returns a human-readable summary.
func (ReadLocalFileTool) Description() string { return "Read a local file" }

// Execute reads params["path"].
func (t ReadLocalFileTool) Execute(_ context.Context, params map[string]any) (any, error) {
	p, err := strParam(params, "path")
	if err != nil {
		return nil, err
	}
	abs, err := t.cfg.resolveLocal(p)
	if err != nil {
		return nil, err
	}
	g := readGuard()
	if err := readProtected(g, abs); err != nil {
		return nil, err
	}
	// Read through the guard: it checks the file the open reached, so a
	// junction swapped after the check above still can't hand the model
	// Gubern's keys (R2-2, R2-10).
	data, err := g.ReadFile(abs)
	if errors.Is(err, pathguard.ErrProtected) {
		return nil, errProtectedRead(abs)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"content": string(data), "size": len(data),
		"path": abs, "ext": strings.TrimPrefix(filepath.Ext(abs), "."),
	}, nil
}

// --- WriteLocalFileTool (approval) ------------------------------------------

// WriteLocalFileTool writes a real file. Requires approval.
type WriteLocalFileTool struct {
	cfg             LocalFSConfig
	RequireApproval bool
}

// Name returns the tool name.
func (WriteLocalFileTool) Name() string { return "write_file" }

// SideEffecting marks local file writes for effect fencing (H3 increment 2).
func (WriteLocalFileTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (WriteLocalFileTool) Description() string { return "Write a local file (approval required)" }

// Execute writes params["path"] with params["content"], optionally creating
// parent dirs (params["create_dirs"]). Returns an *ApprovalError when approval
// is required.
func (t WriteLocalFileTool) Execute(_ context.Context, params map[string]any) (any, error) {
	p, err := strParam(params, "path")
	if err != nil {
		return nil, err
	}
	content, err := strParam(params, "content")
	if err != nil {
		return nil, err
	}
	abs, err := t.cfg.resolveLocal(p)
	if err != nil {
		return nil, err
	}
	if isProtectedPath(abs) || isProtectedPath(p) {
		return nil, protectedPathError(abs)
	}
	needApproval := t.cfg.needsApproval(t.RequireApproval, abs)
	if needApproval {
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        t.Name(),
			Description: "create/overwrite file " + abs,
			Preview:     filePreview(abs, content),
			Params:      params,
		}}
	}
	createDirs, _ := params["create_dirs"].(bool)
	if createDirs {
		if mkerr := os.MkdirAll(filepath.Dir(abs), 0o755); mkerr != nil { //nolint:gosec // user dirs
			return nil, mkerr
		}
	}
	// Back up an existing file before overwriting, so /undo can restore it.
	session, _ := params["session_id"].(string)
	backupBeforeWrite(session, abs)
	if werr := writeGuarded(abs, []byte(content)); werr != nil {
		return nil, werr
	}
	return map[string]any{"path": abs, "bytes_written": len(content)}, nil
}

// --- EditFileTool (approval) ------------------------------------------------

// EditFileTool replaces an exact string in a real file. Requires approval.
type EditFileTool struct {
	cfg             LocalFSConfig
	RequireApproval bool
}

// Name returns the tool name.
func (EditFileTool) Name() string { return "edit_file" }

// SideEffecting marks file edits for effect fencing (H3 increment 2).
func (EditFileTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (EditFileTool) Description() string {
	return "Edit a local file by string replace (approval required)"
}

// Execute replaces params["old_str"] with params["new_str"] in params["path"].
func (t EditFileTool) Execute(_ context.Context, params map[string]any) (any, error) {
	p, err := strParam(params, "path")
	if err != nil {
		return nil, err
	}
	oldStr, err := strParam(params, "old_str")
	if err != nil {
		return nil, err
	}
	newStr, err := strParam(params, "new_str")
	if err != nil {
		return nil, err
	}
	abs, err := t.cfg.resolveLocal(p)
	if err != nil {
		return nil, err
	}
	if isProtectedPath(abs) || isProtectedPath(p) {
		return nil, protectedPathError(abs)
	}
	data, err := os.ReadFile(abs) //nolint:gosec // user-approved local read
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(data), oldStr) {
		return nil, fmt.Errorf("agents: old_str not found in %s", abs)
	}
	needApproval := t.cfg.needsApproval(t.RequireApproval, abs)
	if needApproval {
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        t.Name(),
			Description: "edit file " + abs,
			Preview:     diffPreview(oldStr, newStr),
			Params:      params,
		}}
	}
	updated := strings.Replace(string(data), oldStr, newStr, 1)
	if werr := writeGuarded(abs, []byte(updated)); werr != nil {
		return nil, werr
	}
	return map[string]any{
		"path": abs, "lines_changed": strings.Count(oldStr, "\n") + 1,
		"preview": diffPreview(oldStr, newStr),
	}, nil
}

// --- RunTerminalTool (approval) ---------------------------------------------

// RunTerminalTool runs an arbitrary command (approval required, guardrailed).
type RunTerminalTool struct {
	cfg LocalFSConfig
	// RequireApproval gates execution. Its zero value is false, so a struct
	// literal omitting it is ungated; release builds ignore the field
	// entirely (approvalAlwaysRequired, audit I6).
	RequireApproval bool
	// approved is set only by the approval flow after a human authorised this
	// exact action. Unexported so it cannot be forged from outside the
	// package — that is what makes the release-build gate unwaivable.
	approved bool
}

// Name returns the tool name.
func (RunTerminalTool) Name() string { return "run_terminal" }

// SideEffecting marks terminal commands for effect fencing (H3 increment 2).
func (RunTerminalTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (RunTerminalTool) Description() string { return "Run a terminal command (approval required)" }

// Execute runs params["command"] in params["cwd"] with params["timeout"] (s).
func (t RunTerminalTool) Execute(ctx context.Context, params map[string]any) (any, error) {
	command, err := strParam(params, "command")
	if err != nil {
		return nil, err
	}
	if isDangerousCommand(command) {
		return nil, fmt.Errorf("%w: %q", ErrDangerousAction, command)
	}
	cwd, _ := params["cwd"].(string)
	resolvedCwd := t.cfg.Root
	if cwd != "" {
		resolvedCwd, err = t.cfg.resolveLocal(cwd)
		if err != nil {
			return nil, err
		}
	} else if t.cfg.TrustedRoot != "" {
		// Empty cwd defaults to Root; when TrustedRoot is set, refuse a Root
		// that sits outside the trust boundary (misconfiguration / legacy).
		if _, cerr := containInTrustedRoot(t.cfg.TrustedRoot, resolvedCwd); cerr != nil {
			resolvedCwd, err = containInTrustedRoot(t.cfg.TrustedRoot, t.cfg.TrustedRoot)
			if err != nil {
				return nil, err
			}
		}
	}
	// Gate unless a human already approved THIS action; release builds ignore
	// the waiver entirely (audit I6).
	if !t.approved && (t.RequireApproval || approvalAlwaysRequired) {
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        t.Name(),
			Description: "run: " + command,
			Preview:     commandPreview(resolvedCwd, command),
			Params:      params,
		}}
	}
	timeout := 30 * time.Second
	if v, ok := params["timeout"].(float64); ok && v > 0 {
		timeout = time.Duration(v) * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	name, args := shellCommand(command)
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.Dir = resolvedCwd
	// Contain the whole process tree (production audit M5). Without this the
	// caller-supplied timeout bounds the tool call but not the work it started.
	setProcessGroup(cmd)
	setShellCommandLine(cmd, command)
	cmd.Cancel = func() error { killProcessTree(cmd); return nil }
	cmd.WaitDelay = commandWaitDelay
	// Never hand the server's environment (provider keys, tokens) to a
	// user-approved command (production audit M5). On Windows, a program named
	// without a folder is not looked for in the working folder: a script the
	// run wrote there under a system program's name would otherwise run in
	// place of the program the approval card names (E10-8, owner decision
	// 2026-12-14). Workspace scripts are run as .\name.
	cmd.Env = append(scrubbedEnv(), "NoDefaultCurrentDirectoryInExePath=1")
	// Bounded capture: see boundedbuf.go. This tool takes a caller-supplied
	// timeout, so an unbounded buffer had no ceiling at all.
	stdout, stderr := newCommandBuffer(), newCommandBuffer()
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// Live terminal: the clients see the output while it runs.
	if live := agentevents.LiveWriter(ctx); live != nil {
		cmd.Stdout = io.MultiWriter(stdout, live)
		cmd.Stderr = io.MultiWriter(stderr, live)
		defer func() { _ = live.Close() }()
	}
	start := time.Now()
	runErr := runContained(ctx, cmd, t.cfg.Sandbox, t.cfg.sandboxPolicy(resolvedCwd))
	exit := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exit = ee.ExitCode()
		} else if cctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("agents: command timed out after %s", timeout)
		} else {
			return nil, runErr
		}
	}
	return map[string]any{
		"stdout": stdout.String(), "stderr": stderr.String(),
		"exit_code": exit, "duration_ms": time.Since(start).Milliseconds(),
		"sandbox": t.sandboxLabel(),
	}, nil
}

// RunShell runs a shell command in dir inside box under p, the way
// run_terminal does: the dangerous-command refusal, a scrubbed environment,
// bounded output, and the whole process tree killed on timeout or when ctx
// ends. Execution nodes (internal/nodes) use it for a command a person has
// already approved on the control plane.
func RunShell(ctx context.Context, command, dir string, timeout time.Duration, box sandbox.Sandbox, p sandbox.Policy) (stdout, stderr string, exit int, err error) {
	if isDangerousCommand(command) {
		return "", "", -1, fmt.Errorf("%w: %q", ErrDangerousAction, command)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name, args := shellCommand(command)
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.Dir = dir
	setProcessGroup(cmd)
	setShellCommandLine(cmd, command)
	cmd.Cancel = func() error { killProcessTree(cmd); return nil }
	cmd.WaitDelay = commandWaitDelay
	// On Windows, a program named without a folder is not looked for in the
	// working folder, where an earlier command may have planted one under a
	// system program's name; write .\name to run a workspace script (E10
	// review, E10-8).
	cmd.Env = append(scrubbedEnv(), "NoDefaultCurrentDirectoryInExePath=1")
	out, errOut := newCommandBuffer(), newCommandBuffer()
	cmd.Stdout, cmd.Stderr = out, errOut
	runErr := runContained(cctx, cmd, box, p)
	if cctx.Err() != nil {
		return out.String(), errOut.String(), -1, cctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		return out.String(), errOut.String(), ee.ExitCode(), nil
	}
	if runErr != nil {
		return out.String(), errOut.String(), -1, runErr
	}
	return out.String(), errOut.String(), 0, nil
}

// runContained runs cmd, inside box when there is one (Phase 4), and waits
// for it. Both run_terminal and run_command go through it, so a command
// gets the same boundary whichever tool started it. The network is the one
// the run was granted (M.4): only the coordinator sets it, after an approval
// when it widens the server's default.
func runContained(ctx context.Context, cmd *exec.Cmd, box sandbox.Sandbox, p sandbox.Policy) error {
	if box == nil {
		return cmd.Run()
	}
	if n := agentevents.NetworkFrom(ctx); n == string(sandbox.NetworkOn) || n == string(sandbox.NetworkOff) {
		p.Network = sandbox.Network(n)
	}
	proc, err := box.Prepare(cmd, p)
	if err != nil {
		return err
	}
	defer proc.Close()
	cmd.Cancel = func() error { proc.Kill(); killProcessTree(cmd); return nil }
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := proc.Started(cmd); err != nil {
		killProcessTree(cmd)
		_ = cmd.Wait()
		return err
	}
	return cmd.Wait()
}

// sandboxLabel names the boundary a command ran in, for the run record.
func (t RunTerminalTool) sandboxLabel() string {
	if t.cfg.Sandbox == nil {
		return "none"
	}
	return t.cfg.Sandbox.Info().Adapter
}

// --- CreateProjectTool (approval) -------------------------------------------

// CreateProjectTool scaffolds a project (approval required).
type CreateProjectTool struct {
	cfg             LocalFSConfig
	RequireApproval bool
}

// Name returns the tool name.
func (CreateProjectTool) Name() string { return "create_project" }

// Description returns a human-readable summary.
func (CreateProjectTool) Description() string { return "Create a project skeleton (approval required)" }

// projectFiles returns the file map for a project type.
func projectFiles(name, typ, description string) map[string]string {
	readme := "# " + name + "\n\n" + description + "\n"
	switch typ {
	case "go":
		return map[string]string{
			"go.mod":    "module " + name + "\n\ngo 1.26\n",
			"main.go":   "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"" + name + "\")\n}\n",
			"README.md": readme,
		}
	case "node":
		return map[string]string{
			"package.json": "{\n  \"name\": \"" + name + "\",\n  \"version\": \"0.1.0\",\n  \"main\": \"index.js\"\n}\n",
			"index.js":     "console.log(\"" + name + "\");\n",
			"README.md":    readme,
		}
	case "flutter":
		return map[string]string{
			"pubspec.yaml": "name: " + name + "\n",
			"README.md":    readme,
		}
	default: // python
		return map[string]string{
			"main.py":          "def main():\n    print(\"" + name + "\")\n\n\nif __name__ == \"__main__\":\n    main()\n",
			"requirements.txt": "",
			"README.md":        readme,
		}
	}
}

// Execute creates the project skeleton at params["path"]/params["name"].
func (t CreateProjectTool) Execute(_ context.Context, params map[string]any) (any, error) {
	name, err := strParam(params, "name")
	if err != nil {
		return nil, err
	}
	typ, _ := params["type"].(string)
	if typ == "" {
		typ = "python"
	}
	description, _ := params["description"].(string)
	path, _ := params["path"].(string)
	rawDir := filepath.Join(path, name)
	dir, err := t.cfg.resolveLocal(rawDir)
	if err != nil {
		return nil, err
	}
	if isProtectedPath(dir) || isProtectedPath(rawDir) {
		return nil, protectedPathError(dir)
	}
	files := projectFiles(name, typ, description)

	needApproval := t.cfg.needsApproval(t.RequireApproval, dir)
	if needApproval {
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        t.Name(),
			Description: fmt.Sprintf("create %s project %q at %s", typ, name, dir),
			Preview:     treePreview(dir, files),
			Params:      params,
		}}
	}
	if mkerr := os.MkdirAll(dir, 0o755); mkerr != nil { //nolint:gosec // user dir
		return nil, mkerr
	}
	created := make([]string, 0, len(files))
	for fname, content := range files {
		full := filepath.Join(dir, fname)
		if werr := os.WriteFile(full, []byte(content), 0o644); werr != nil { //nolint:gosec // approved
			return nil, werr
		}
		created = append(created, fname)
	}
	return map[string]any{"path": dir, "type": typ, "files": created}, nil
}

// --- preview / shell helpers ------------------------------------------------

// filePreview renders a boxed file-content preview.
func filePreview(path, content string) string {
	var b strings.Builder
	b.WriteString("📄 " + path + "\n")
	b.WriteString("┌" + strings.Repeat("─", 40) + "\n")
	for _, line := range strings.Split(content, "\n") {
		b.WriteString("│ " + line + "\n")
	}
	b.WriteString("└" + strings.Repeat("─", 40))
	return b.String()
}

// diffPreview renders a +/- unified-ish preview.
func diffPreview(oldStr, newStr string) string {
	var b strings.Builder
	for _, l := range strings.Split(oldStr, "\n") {
		b.WriteString("- " + l + "\n")
	}
	for _, l := range strings.Split(newStr, "\n") {
		b.WriteString("+ " + l + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// commandPreview renders a command + cwd preview.
func commandPreview(cwd, command string) string {
	if cwd == "" {
		cwd = "(working dir)"
	}
	return "📂 " + cwd + "\n$ " + command
}

// treePreview renders the file tree a project would create.
func treePreview(dir string, files map[string]string) string {
	var b strings.Builder
	b.WriteString("📁 " + dir + "\n")
	for fname := range files {
		b.WriteString("  • " + fname + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// shellCommand wraps a command string for the platform shell.
func shellCommand(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/c", command}
	}
	return "sh", []string{"-c", command}
}

// NewLocalTools returns the local FS + terminal tools bound to cfg, with
// approval REQUIRED on all mutating tools.
func NewLocalTools(cfg LocalFSConfig) []Tool {
	cfg.RequireApproval = true
	tools := []Tool{
		ListDirectoryTool{cfg: cfg},
		ReadLocalFileTool{cfg: cfg},
		WriteLocalFileTool{cfg: cfg, RequireApproval: true},
		EditFileTool{cfg: cfg, RequireApproval: true},
		RunTerminalTool{cfg: cfg, RequireApproval: true},
		CreateProjectTool{cfg: cfg, RequireApproval: true},
		WebFetchTool{RequireApproval: true},
		MoveFileTool{cfg: cfg, RequireApproval: true},
		RenameFileTool{cfg: cfg, RequireApproval: true},
		DeleteFileTool{cfg: cfg},
		ApplyPatchTool{cfg: cfg, RequireApproval: true},
	}
	tools = append(tools, gitTools(cfg)...)
	tools = append(tools, searchTools(cfg)...)
	tools = append(tools, UndoTool{cfg: cfg, RequireApproval: true})
	tools = append(tools, lspTools(lspRoot(cfg))...)
	return tools
}

// lspTools are the language-server read tools for one folder; they share the
// servers.
func lspTools(root string) []Tool {
	d := &LSPDiagnosticsTool{WorkDir: root}
	return []Tool{d, LSPNavigateTool{Servers: d}}
}

// lspRoot is the folder lsp_diagnostics is confined to: the trusted root,
// else the working root, else the current directory (never unconfined).
func lspRoot(cfg LocalFSConfig) string {
	for _, d := range []string{cfg.TrustedRoot, cfg.Root, "."} {
		if d != "" {
			if abs, err := filepath.Abs(d); err == nil {
				return abs
			}
		}
	}
	return "."
}

// NewTrustedLocalTools returns the local FS + terminal tools for an autonomous
// specialist agent: file writes/edits/creates run WITHOUT an approval gate
// (the human already approved the overall team task), but RunTerminalTool
// keeps its approval gate because arbitrary command execution stays dangerous
// even mid-task. git_commit also keeps approval (it mutates history).
//
// Nobody is asked before these writes, so the tools always stay in one folder:
// TrustedRoot, or the work folder (Root) when it is unset.
func NewTrustedLocalTools(cfg LocalFSConfig) []Tool {
	cfg.RequireApproval = false
	cfg.GateSensitive = true
	cfg.TrustedRoot = cmp.Or(cfg.TrustedRoot, cfg.Root, ".")
	tools := []Tool{
		ListDirectoryTool{cfg: cfg},
		ReadLocalFileTool{cfg: cfg},
		WriteLocalFileTool{cfg: cfg, RequireApproval: false},
		EditFileTool{cfg: cfg, RequireApproval: false},
		RunTerminalTool{cfg: cfg, RequireApproval: true},
		CreateProjectTool{cfg: cfg, RequireApproval: false},
		MoveFileTool{cfg: cfg, RequireApproval: false},
		RenameFileTool{cfg: cfg, RequireApproval: false},
		DeleteFileTool{cfg: cfg}, // deleting always asks, even mid-task
		ApplyPatchTool{cfg: cfg, RequireApproval: false},
	}
	tools = append(tools,
		GitStatusTool{cfg: cfg},
		GitDiffTool{cfg: cfg},
		GitAddTool{cfg: cfg, RequireApproval: false},
		GitCommitTool{cfg: cfg, RequireApproval: true},
	)
	tools = append(tools, searchTools(cfg)...)
	tools = append(tools, lspTools(lspRoot(cfg))...)
	return tools
}

// NewTrustedToolRegistry builds a ToolRegistry pre-loaded with the trusted
// local tools for a specialist agent. agents.policy applies here too: a tool
// the operator denied must not come back through team mode, and an "ask"
// tool keeps its prompt even though the team task was approved as a whole.
func NewTrustedToolRegistry(cfg LocalFSConfig) (*ToolRegistry, error) {
	reg := NewToolRegistry()
	for _, t := range NewTrustedLocalTools(cfg) {
		if err := reg.Register(t); err != nil {
			return nil, err
		}
	}
	if err := reg.ApplyPolicy(cfg.Policy); err != nil {
		return nil, err
	}
	return reg, nil
}

// RunContained runs cmd inside box (nil: no sandbox) under p, the same way
// run_terminal does; Forge builds use it.
func RunContained(ctx context.Context, cmd *exec.Cmd, box sandbox.Sandbox, p sandbox.Policy) error {
	return runContained(ctx, cmd, box, p)
}
