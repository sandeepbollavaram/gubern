package agents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/pathguard"
)

// Typed file tools (R3 step 4): move_file, rename_file, delete_file and
// apply_patch. Before R3 an agent could only do these through run_terminal
// (mv, rm, git apply), which the policy layer sees as opaque "exec". As typed
// tools they get a workspace-write risk class, path containment, the protected
// path checks, an approval that names the exact files, and the mode gate
// (Assist and Ask refuse them, like write_file).

// --- MoveFileTool -----------------------------------------------------------

// MoveFileTool moves (or renames) a file or directory inside the workspace.
type MoveFileTool struct {
	cfg             LocalFSConfig
	RequireApproval bool
}

// Name returns the tool name.
func (MoveFileTool) Name() string { return "move_file" }

// SideEffecting marks moves for effect fencing.
func (MoveFileTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (MoveFileTool) Description() string { return "Move or rename a file (approval required)" }

// Execute moves params["from"] to params["to"].
func (t MoveFileTool) Execute(_ context.Context, params map[string]any) (any, error) {
	from, err := strParam(params, "from")
	if err != nil {
		return nil, err
	}
	to, err := strParam(params, "to")
	if err != nil {
		return nil, err
	}
	overwrite, _ := params["overwrite"].(bool)
	return moveChecked(t.cfg, t.Name(), t.RequireApproval, from, to, overwrite, params)
}

// --- RenameFileTool ---------------------------------------------------------

// RenameFileTool renames a file or directory in place: the new name is a bare
// name, so the entry stays in the same directory.
type RenameFileTool struct {
	cfg             LocalFSConfig
	RequireApproval bool
}

// Name returns the tool name.
func (RenameFileTool) Name() string { return "rename_file" }

// SideEffecting marks renames for effect fencing.
func (RenameFileTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (RenameFileTool) Description() string { return "Rename a file in place (approval required)" }

// Execute renames params["path"] to params["new_name"].
func (t RenameFileTool) Execute(_ context.Context, params map[string]any) (any, error) {
	p, err := strParam(params, "path")
	if err != nil {
		return nil, err
	}
	name, err := strParam(params, "new_name")
	if err != nil {
		return nil, err
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return nil, fmt.Errorf("agents: new_name must be a plain name, not a path: %q", name)
	}
	return moveChecked(t.cfg, t.Name(), t.RequireApproval, p, filepath.Join(filepath.Dir(p), name), false, params)
}

// moveChecked is the shared move: both ends resolved and contained, neither
// protected, no clobbering unless asked, and never the workspace root itself.
// resolveEntry resolves p for an operation on the directory entry itself
// (move, rename, delete). The parent is resolved and confined like any path,
// but the last element is kept as written, so a symlink is moved or deleted
// as a link and the file it points at is left alone (audit 19, F-1). The
// full path is resolved too and must also pass, so a link whose target
// leaves the workspace is refused rather than handled.
func (cfg LocalFSConfig) resolveEntry(p string) (entry, target string, err error) {
	clean := filepath.Clean(p)
	base := filepath.Base(clean)
	if base == "." || base == ".." || base == string(filepath.Separator) || filepath.Dir(clean) == clean {
		return "", "", fmt.Errorf("%w: %q names no file", ErrDangerousAction, p)
	}
	parent, err := cfg.resolveLocal(filepath.Dir(clean))
	if err != nil {
		return "", "", err
	}
	if target, err = cfg.resolveLocal(clean); err != nil {
		return "", "", err
	}
	return filepath.Join(parent, base), target, nil
}

func moveChecked(cfg LocalFSConfig, tool string, requires bool, from, to string, overwrite bool, params map[string]any) (any, error) {
	src, srcTarget, err := cfg.resolveEntry(from)
	if err != nil {
		return nil, err
	}
	dst, dstTarget, err := cfg.resolveEntry(to)
	if err != nil {
		return nil, err
	}
	for _, p := range []string{src, dst, srcTarget, dstTarget, from, to} {
		if isProtectedTree(p) {
			return nil, protectedPathError(p)
		}
	}
	if isWorkspaceRoot(cfg, src) {
		return nil, fmt.Errorf("agents: refusing to move the workspace root")
	}
	srcInfo, serr := os.Lstat(src)
	if serr != nil {
		return nil, serr
	}
	if samePath(src, dst) {
		return nil, fmt.Errorf("agents: %s and %s are the same path", from, to)
	}
	if rel, rerr := filepath.Rel(src, dst); rerr == nil && filepath.IsLocal(rel) {
		return nil, fmt.Errorf("agents: can't move %s inside itself", from)
	}
	replaces := false
	if di, derr := os.Lstat(dst); derr == nil {
		if !overwrite {
			return nil, fmt.Errorf("agents: %s already exists (set overwrite to replace it)", to)
		}
		if di.IsDir() {
			return nil, fmt.Errorf("agents: %s is a directory; won't replace it", to)
		}
		replaces = true
	}
	if cfg.needsApproval(requires, src) || cfg.needsApproval(requires, dst) {
		desc, preview := "move "+src+" → "+dst, "📦 "+src+"\n→  "+dst
		if replaces {
			// The card says what the move destroys (third E3 review, R3-8):
			// the existing file at the destination is replaced. Undo can
			// bring its previous contents back from the backup.
			desc = "move " + src + " → " + dst + ", replacing the existing " + dst
			preview += "\n⚠ " + dst + " already exists and will be replaced (overwritten); undo can restore its previous contents"
		}
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        tool,
			Description: desc,
			Preview:     preview,
			Params:      params,
		}}
	}
	if overwrite {
		session, _ := params["session_id"].(string)
		backupBeforeWrite(session, dst)
	}
	if mkerr := os.MkdirAll(filepath.Dir(dst), 0o755); mkerr != nil { //nolint:gosec // user dirs
		return nil, mkerr
	}
	if rerr := renameLanded(src, dst, srcInfo); rerr != nil {
		return nil, rerr
	}
	return map[string]any{"from": src, "to": dst}, nil
}

// renameLanded renames from to to, then checks what actually happened, as
// writeGuarded does for writes (R2-10; third E3 review, R3-9). The checks
// above are by name: a junction or link swapped in after them could steer
// the rename into Gubern's state, or move some other entry than the one
// checked. So after the rename:
//   - the destination is resolved to its final path (links and junctions
//     followed) and checked, by name and by identity, against the
//     protected set and the system paths;
//   - the entry that arrived must be the one checked before (same file
//     identity as checked's Lstat).
//
// If either fails, the rename is undone (renamed back to where it came
// from) and refused. A rename can't be checked through a handle the way an
// open file can, so this detects and reverts rather than prevents; a file
// the move replaced was backed up beforehand (backupBeforeWrite).
func renameLanded(from, to string, checked os.FileInfo) error {
	// Compare identities while from still exists: on Windows an Lstat
	// result reads its file ID lazily, by path, the first time SameFile
	// needs it, and after the rename that path is gone. This also refuses
	// a source replaced since it was checked.
	if now, err := os.Lstat(from); err != nil || !os.SameFile(now, checked) {
		return fmt.Errorf("agents: %s changed since it was checked; not moving it", from)
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	// The folder it landed in, with no links left to follow, plus its own
	// name (a moved link is checked as a link; its target was checked).
	// When that can't be told, fail closed.
	bad := true
	if dir, derr := pathguard.Canonical(filepath.Dir(to)); derr == nil {
		landed := filepath.Join(dir, filepath.Base(to))
		bad = isProtectedTree(landed) || isProtectedTree(to)
	}
	if !bad {
		if li, lerr := os.Lstat(to); lerr != nil || !os.SameFile(li, checked) {
			bad = true
		}
	}
	if !bad {
		return nil
	}
	if uerr := os.Rename(to, from); uerr != nil {
		return fmt.Errorf("%w (and moving it back failed: %v)", protectedPathError(to), uerr)
	}
	return fmt.Errorf("%w (the move landed somewhere other than what was checked; it was moved back)", protectedPathError(to))
}

// --- DeleteFileTool ---------------------------------------------------------

// DeleteFileTool deletes a file, or a directory when recursive is set. A
// deleted file is backed up first, so the undo tool can bring it back. Its
// approval is never waived by Auto Mode or for team specialists: deleting is
// the one workspace change a later write can't repair.
type DeleteFileTool struct {
	cfg LocalFSConfig
	// approved is set only by the approval flow.
	approved bool
}

// Name returns the tool name.
func (DeleteFileTool) Name() string { return "delete_file" }

// SideEffecting marks deletes for effect fencing.
func (DeleteFileTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (DeleteFileTool) Description() string { return "Delete a file (approval required)" }

// Execute deletes params["path"].
func (t DeleteFileTool) Execute(_ context.Context, params map[string]any) (any, error) {
	p, err := strParam(params, "path")
	if err != nil {
		return nil, err
	}
	recursive, _ := params["recursive"].(bool)
	abs, target, err := t.cfg.resolveEntry(p)
	if err != nil {
		return nil, err
	}
	if isProtectedTree(abs) || isProtectedTree(target) || isProtectedTree(p) {
		return nil, protectedPathError(abs)
	}
	if isWorkspaceRoot(t.cfg, abs) || isWorkspaceRoot(t.cfg, target) || filepath.Dir(abs) == abs {
		return nil, fmt.Errorf("%w: refusing to delete %q", ErrDangerousAction, abs)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return nil, err
	}
	what, preview := "file", "🗑 "+abs
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		what = "link (the file it points at is kept)"
		preview += "\n→ link to " + target + " (kept)"
	case info.IsDir():
		if !recursive {
			return nil, fmt.Errorf("agents: %s is a directory (set recursive to delete it and everything in it)", p)
		}
		what = "directory and everything in it"
		// Say plainly what can't be brought back (audit 19, F-2): undo
		// restores single files, so a deleted folder is gone.
		preview += fmt.Sprintf("\n%s\nThis can't be undone: undo restores single files, not folders.", countEntries(abs))
	}
	if !t.approved {
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        t.Name(),
			Description: "delete " + what + " " + abs,
			Preview:     preview,
			Params:      params,
		}}
	}
	if info.Mode().IsRegular() {
		session, _ := params["session_id"].(string)
		backupBeforeWrite(session, abs)
	}
	if info.IsDir() {
		err = os.RemoveAll(abs)
	} else {
		err = os.Remove(abs)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": abs, "deleted": what}, nil
}

// maxCountEntries bounds the walk that sizes a folder for its delete approval.
const maxCountEntries = 10000

// countEntries describes how much a folder holds, for the delete approval.
// It stops counting at maxCountEntries and never follows links.
func countEntries(dir string) string {
	files, dirs, capped := 0, 0, false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		if files+dirs >= maxCountEntries {
			capped = true
			return filepath.SkipAll
		}
		if d.IsDir() {
			dirs++
		} else {
			files++
		}
		return nil
	})
	if capped {
		return fmt.Sprintf("More than %d entries.", maxCountEntries)
	}
	return fmt.Sprintf("%d file(s) in %d folder(s).", files, dirs)
}

// --- ApplyPatchTool ---------------------------------------------------------

// ApplyPatchTool applies a unified diff to files in the workspace. Every hunk
// must apply exactly (context and removed lines match) or nothing is
// written: the patch is all-or-nothing.
type ApplyPatchTool struct {
	cfg             LocalFSConfig
	RequireApproval bool
}

// Name returns the tool name.
func (ApplyPatchTool) Name() string { return "apply_patch" }

// SideEffecting marks patches for effect fencing.
func (ApplyPatchTool) SideEffecting() bool { return true }

// Description returns a human-readable summary.
func (ApplyPatchTool) Description() string { return "Apply a unified diff (approval required)" }

// maxPatchBytes bounds a patch an agent may apply in one call.
const maxPatchBytes = 1 << 20

// Execute applies params["patch"].
func (t ApplyPatchTool) Execute(_ context.Context, params map[string]any) (any, error) {
	patch, err := strParam(params, "patch")
	if err != nil {
		return nil, err
	}
	if len(patch) > maxPatchBytes {
		return nil, fmt.Errorf("agents: patch is larger than %d bytes", maxPatchBytes)
	}
	files, err := parseUnifiedDiff(patch)
	if err != nil {
		return nil, err
	}
	type planned struct {
		abs     string
		content string
		created bool
	}
	plan := make([]planned, 0, len(files))
	approval := false
	seen := map[string]bool{}
	for _, f := range files {
		abs, rerr := t.cfg.resolveLocal(f.path)
		if rerr != nil {
			return nil, rerr
		}
		if isProtectedPath(abs) || isProtectedPath(f.path) {
			return nil, protectedPathError(abs)
		}
		if seen[abs] {
			return nil, fmt.Errorf("agents: patch touches %s twice", f.path)
		}
		seen[abs] = true
		var old string
		if f.create {
			if _, serr := os.Lstat(abs); serr == nil {
				return nil, fmt.Errorf("agents: patch creates %s, which already exists", f.path)
			}
		} else {
			data, rerr := os.ReadFile(abs) //nolint:gosec // contained workspace read
			if rerr != nil {
				return nil, rerr
			}
			old = string(data)
		}
		updated, aerr := applyHunks(old, f.hunks)
		if aerr != nil {
			return nil, fmt.Errorf("agents: %s: %w", f.path, aerr)
		}
		if t.cfg.needsApproval(t.RequireApproval, abs) {
			approval = true
		}
		plan = append(plan, planned{abs: abs, content: updated, created: f.create})
	}
	if approval {
		names := make([]string, len(plan))
		for i, p := range plan {
			names[i] = p.abs
		}
		return nil, &ApprovalError{Request: ApprovalRequest{
			Tool:        t.Name(),
			Description: fmt.Sprintf("patch %d file(s): %s", len(plan), strings.Join(names, ", ")),
			Preview:     patch, // whole; the decision point refuses a card too large to show (R11-3)
			Params:      params,
		}}
	}
	session, _ := params["session_id"].(string)
	changed := make([]string, 0, len(plan))
	for _, p := range plan {
		if p.created {
			if mkerr := os.MkdirAll(filepath.Dir(p.abs), 0o755); mkerr != nil { //nolint:gosec // user dirs
				return nil, mkerr
			}
		} else {
			backupBeforeWrite(session, p.abs)
		}
		if werr := writeGuarded(p.abs, []byte(p.content)); werr != nil {
			return nil, werr
		}
		changed = append(changed, p.abs)
	}
	return map[string]any{"files": changed}, nil
}

func truncatePreview(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n… (" + strconv.Itoa(len(s)-n) + " more bytes)"
}

// isWorkspaceRoot reports whether abs is the trusted root or Root.
func isWorkspaceRoot(cfg LocalFSConfig, abs string) bool {
	for _, r := range []string{cfg.TrustedRoot, cfg.Root} {
		if r != "" && samePath(r, abs) {
			return true
		}
	}
	return false
}

// samePath compares two paths after cleaning and resolving links (Windows
// junctions included) where they exist, case-insensitively on Windows.
func samePath(a, b string) bool {
	norm := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if r, err := evalLinks(p); err == nil {
			p = r
		}
		p = filepath.Clean(p)
		if filepath.Separator == '\\' {
			p = strings.ToLower(p)
		}
		return p
	}
	return norm(a) == norm(b)
}

// --- unified diff ------------------------------------------------------------

type patchFile struct {
	path   string
	create bool
	hunks  []patchHunk
}

type patchHunk struct {
	oldStart int
	lines    []string // each prefixed with ' ', '-' or '+'
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// errPatchDelete steers file deletion to delete_file, which has its own
// stricter approval.
var errPatchDelete = errors.New("agents: a patch can't delete a file; use delete_file")

// parseUnifiedDiff reads a unified diff ("--- a/x", "+++ b/x", "@@" hunks).
// git-style "diff --git" and "index" lines are skipped. Renames, binary
// patches and deletions are refused.
func parseUnifiedDiff(patch string) ([]patchFile, error) {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	var files []patchFile
	var cur *patchFile
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		switch {
		case strings.HasPrefix(l, "--- "):
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "+++ ") {
				return nil, fmt.Errorf("agents: patch line %d: '---' without '+++'", i+1)
			}
			oldName := diffPath(l[4:])
			newName := diffPath(lines[i+1][4:])
			i++
			if newName == "/dev/null" {
				return nil, errPatchDelete
			}
			if oldName != "/dev/null" && oldName != newName {
				return nil, fmt.Errorf("agents: patch renames %s to %s; use move_file", oldName, newName)
			}
			files = append(files, patchFile{path: newName, create: oldName == "/dev/null"})
			cur = &files[len(files)-1]
		case strings.HasPrefix(l, "@@"):
			if cur == nil {
				return nil, fmt.Errorf("agents: patch line %d: hunk before a file header", i+1)
			}
			m := hunkHeader.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("agents: patch line %d: bad hunk header", i+1)
			}
			start, _ := strconv.Atoi(m[1])
			oldN, newN := 1, 1
			if m[2] != "" {
				oldN, _ = strconv.Atoi(m[2])
			}
			if m[4] != "" {
				newN, _ = strconv.Atoi(m[4])
			}
			h := patchHunk{oldStart: start}
			seenOld, seenNew := 0, 0
			for seenOld < oldN || seenNew < newN {
				i++
				if i >= len(lines) {
					return nil, fmt.Errorf("agents: patch ends inside a hunk")
				}
				hl := lines[i]
				if hl == `\ No newline at end of file` {
					continue
				}
				if hl == "" { // some tools drop the space on empty context lines
					hl = " "
				}
				switch hl[0] {
				case ' ':
					seenOld++
					seenNew++
				case '-':
					seenOld++
				case '+':
					seenNew++
				default:
					return nil, fmt.Errorf("agents: patch line %d: unexpected %q in a hunk", i+1, hl)
				}
				h.lines = append(h.lines, hl)
			}
			if seenOld != oldN || seenNew != newN {
				return nil, fmt.Errorf("agents: patch line %d: hunk line counts don't match its header", i+1)
			}
			cur.hunks = append(cur.hunks, h)
		case strings.HasPrefix(l, "GIT binary patch"), strings.HasPrefix(l, "Binary files "):
			return nil, fmt.Errorf("agents: binary patches aren't supported")
		case strings.HasPrefix(l, "rename from "), strings.HasPrefix(l, "rename to "):
			return nil, fmt.Errorf("agents: patch renames a file; use move_file")
		case strings.HasPrefix(l, "deleted file mode"):
			return nil, errPatchDelete
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("agents: no file changes found in the patch")
	}
	for _, f := range files {
		if len(f.hunks) == 0 {
			return nil, fmt.Errorf("agents: patch for %s has no hunks", f.path)
		}
	}
	return files, nil
}

// diffPath strips a header's timestamp and its a/ or b/ prefix.
func diffPath(s string) string {
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if s == "/dev/null" {
		return s
	}
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		s = s[2:]
	}
	return s
}

// applyHunks applies hunks in order. A hunk's old lines must match exactly;
// it is placed at its stated line when that matches, else at the nearest
// unique match after the previous hunk, else the patch fails.
func applyHunks(content string, hunks []patchHunk) (string, error) {
	// A CRLF file is patched as LF (models write LF diffs) and written back
	// with its CRLF line endings.
	if strings.Contains(content, "\r\n") {
		res, err := applyHunks(strings.ReplaceAll(content, "\r\n", "\n"), hunks)
		return strings.ReplaceAll(res, "\n", "\r\n"), err
	}
	trailingNL := content == "" || strings.HasSuffix(content, "\n")
	src := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if content == "" {
		src = nil
	}
	var out []string
	pos := 0
	for n, h := range hunks {
		var old, repl []string
		for _, l := range h.lines {
			switch l[0] {
			case ' ':
				old = append(old, l[1:])
				repl = append(repl, l[1:])
			case '-':
				old = append(old, l[1:])
			case '+':
				repl = append(repl, l[1:])
			}
		}
		at := -1
		want := h.oldStart - 1
		if len(old) == 0 { // pure insertion (e.g. a new file): use the stated line
			at = max(want, pos)
			if h.oldStart == 0 {
				at = pos
			}
			if at > len(src) {
				return "", fmt.Errorf("hunk %d starts past the end of the file", n+1)
			}
		} else if want >= pos && matchAt(src, old, want) {
			at = want
		} else {
			for i := pos; i+len(old) <= len(src); i++ {
				if matchAt(src, old, i) {
					if at >= 0 {
						return "", fmt.Errorf("hunk %d matches more than one place", n+1)
					}
					at = i
				}
			}
			if at < 0 {
				return "", fmt.Errorf("hunk %d doesn't match the file", n+1)
			}
		}
		out = append(out, src[pos:at]...)
		out = append(out, repl...)
		pos = at + len(old)
	}
	out = append(out, src[pos:]...)
	res := strings.Join(out, "\n")
	if trailingNL && len(out) > 0 {
		res += "\n"
	}
	return res, nil
}

func matchAt(src, old []string, at int) bool {
	if at < 0 || at+len(old) > len(src) {
		return false
	}
	for i, l := range old {
		if src[at+i] != l {
			return false
		}
	}
	return true
}
