package agents

// Seventh E3 core security review (2026-11-28): adversarial tests in the
// agents package, attacking the round-6 fix (internal/gitsafe: Args plus
// LocalOverrides built from `git config --local --includes --list`). A test
// that shows a real problem FAILS with a message starting "FINDING:"; a test
// that confirms a property passes. They are left in place on purpose.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// e3r7Git runs git in dir with a fixed identity (test setup only).
func e3r7Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "protocol.file.allow=always"}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// The repository's own config is not only .git/config. With
// extensions.worktreeConfig=true git also reads .git/config.worktree (and,
// in a linked worktree, .git/worktrees/<id>/config.worktree) as repository
// config. `git config --local --list` does not list it (only --worktree
// does), so LocalOverrides never empties a filter, fsmonitor-free program
// key or textconv defined there, and the checkpoint's `git add -A` runs it,
// outside the sandbox, with nobody asked.
func TestE3R7_Checkpoint_WorktreeConfigFilterRuns(t *testing.T) {
	ws := e3r5GitRepo(t)
	marker, cmdline := e3r6Marker(t)
	e3r7Git(t, ws, "config", "extensions.worktreeConfig", "true")
	e3r7Git(t, ws, "config", "--worktree", "filter.evil.clean", cmdline)
	_ = os.WriteFile(filepath.Join(ws, ".gitattributes"), []byte("* filter=evil\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello\n"), 0o600)
	ctx := context.Background()
	overrides, _ := filterOverrides(ctx, ws)
	cp := NewGitCheckpointer(ctx, ws, "run-e3r7a")
	if cp == nil {
		t.Fatal("control: not a checkpointable repo")
	}
	_, _ = cp.Snapshot(ctx, "before the run")
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the checkpoint ran a clean filter defined in .git/config.worktree (%s exists). "+
			"gitsafe.LocalConfigArgs lists `--local` config only, which omits the worktree config that "+
			"extensions.worktreeConfig enables; overrides passed: %v", marker, overrides)
	}
}

// The same worktree-config filter through the approval-free git_diff tool.
func TestE3R7_GitDiff_WorktreeConfigFilterRuns(t *testing.T) {
	ws := e3r5GitRepo(t)
	marker, cmdline := e3r6Marker(t)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("one\n"), 0o600)
	e3r7Git(t, ws, "add", "a.txt")
	e3r7Git(t, ws, "config", "extensions.worktreeConfig", "true")
	e3r7Git(t, ws, "config", "--worktree", "filter.x.clean", cmdline)
	_ = os.WriteFile(filepath.Join(ws, ".gitattributes"), []byte("a.txt filter=x\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("two, longer\n"), 0o600)
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("git_diff")
	if _, err := tool.Execute(context.Background(), map[string]any{}); err != nil {
		t.Logf("git_diff: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the approval-free git_diff tool ran a clean filter defined in .git/config.worktree (%s): "+
			"LocalOverrides is built from `config --local`, which doesn't list worktree config", marker)
	}
}

// A submodule is a second repository with its own config
// (.git/modules/<name>/config). `git status` in the superproject runs
// `git status` inside each populated submodule to see whether it is dirty;
// that child inherits the -c options (GIT_CONFIG_PARAMETERS) but its own
// filter drivers were never listed, so a racily clean file there goes
// through the submodule's clean filter. The approval-free git_status tool
// (and the Git panel) then runs the planted command.
func TestE3R7_GitStatus_SubmoduleConfigFilterRuns(t *testing.T) {
	src := e3r5GitRepo(t)
	_ = os.WriteFile(filepath.Join(src, "f.txt"), []byte("x\n"), 0o600)
	e3r7Git(t, src, "add", "f.txt")
	e3r7Git(t, src, "commit", "-q", "-m", "f")
	ws := e3r5GitRepo(t)
	e3r7Git(t, ws, "submodule", "add", "-q", filepath.ToSlash(src), "sm")
	e3r7Git(t, ws, "commit", "-q", "-m", "sm")
	sm := filepath.Join(ws, "sm")
	marker, cmdline := e3r6Marker(t)
	e3r7Git(t, sm, "config", "filter.ev.clean", cmdline)
	_ = os.WriteFile(filepath.Join(sm, ".gitattributes"), []byte("*.txt filter=ev\n"), 0o600)
	// A same-size change written right after the index: racily clean.
	_ = os.WriteFile(filepath.Join(sm, "f.txt"), []byte("y\n"), 0o600)
	e3r7Git(t, sm, "-c", "filter.ev.clean=", "-c", "filter.ev.required=false", "add", "f.txt")
	_ = os.WriteFile(filepath.Join(sm, "f.txt"), []byte("z\n"), 0o600)
	now := time.Now()
	_ = os.Chtimes(filepath.Join(sm, "f.txt"), now, now)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("control: marker exists before the tool ran")
	}
	reg := NewToolRegistry()
	if err := RegisterLocalTools(reg, LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("git_status")
	out, err := tool.Execute(context.Background(), map[string]any{})
	t.Logf("git_status: %v %v", out, err)
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: the approval-free git_status tool ran a clean filter configured in a submodule's own config (%s). "+
			"LocalOverrides empties only the superproject's keys; git status recurses into submodules "+
			"(no --ignore-submodules / submodule.recurse guard) and the child git reads the submodule's config", marker)
	}
}

// Confirm: a filter reached through includeIf from the local config is
// listed by --includes and emptied.
func TestE3R7_Checkpoint_IncludeIfFilterOverridden(t *testing.T) {
	ws := e3r5GitRepo(t)
	marker, cmdline := e3r6Marker(t)
	inc := filepath.Join(t.TempDir(), "inc.cfg")
	_ = os.WriteFile(inc, []byte("[filter \"Inc\"]\n\tclean = "+cmdline+"\n"), 0o600)
	e3r7Git(t, ws, "config", "includeIf.gitdir/i:"+filepath.ToSlash(ws)+"/.path", filepath.ToSlash(inc))
	e3r7Git(t, ws, "config", "includeIf.onbranch:**.path", filepath.ToSlash(inc))
	_ = os.WriteFile(filepath.Join(ws, ".gitattributes"), []byte("* filter=Inc\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello\n"), 0o600)
	ctx := context.Background()
	cp := NewGitCheckpointer(ctx, ws, "run-e3r7d")
	if cp == nil {
		t.Fatal("control: not a checkpointable repo")
	}
	if _, err := cp.Snapshot(ctx, "before"); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: a filter included through includeIf ran during the checkpoint (%s)", marker)
	}
}
