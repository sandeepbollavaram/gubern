package gitops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/gitsafe"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.email", "test@example.com")
	git(t, dir, "config", "user.name", "Test")
	git(t, dir, "config", "commit.gpgsign", "false")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "first")
	return dir
}

func TestReadDiffCommit(t *testing.T) {
	ctx := context.Background()
	dir := repo(t)
	st, err := Read(ctx, dir)
	if err != nil || st.Branch != "main" || !st.Clean || st.LastSubject != "first" {
		t.Fatalf("clean = %+v %v", st, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "src", "new.go"), []byte("package src\n"), 0o644)
	st, _ = Read(ctx, dir)
	got := map[string]string{}
	for _, f := range st.Files {
		got[f.Path] = f.Status
	}
	if st.Clean || got["a.txt"] != " M" || got["src/new.go"] != "??" {
		t.Fatalf("changed = %+v", st.Files)
	}
	d, err := Diff(ctx, dir, "a.txt")
	if err != nil || !strings.Contains(d, "-one") || !strings.Contains(d, "+two") {
		t.Fatalf("diff = %q %v", d, err)
	}
	if d, _ := Diff(ctx, dir, "src/new.go"); !strings.Contains(d, "+package src") {
		t.Fatalf("untracked diff = %q", d)
	}
	// Commit just one file.
	h, err := Commit(ctx, dir, "update a", []string{"a.txt"})
	if err != nil || h == "" {
		t.Fatalf("commit = %q %v", h, err)
	}
	st, _ = Read(ctx, dir)
	if len(st.Files) != 1 || st.Files[0].Path != "src/new.go" || st.LastSubject != "update a" {
		t.Fatalf("after commit = %+v", st)
	}
	if git(t, dir, "log", "-1", "--format=%an") != "Test" {
		t.Error("committed as someone other than the repository's author")
	}
	if _, err := Commit(ctx, dir, "  ", nil); !errors.Is(err, ErrMessage) {
		t.Errorf("empty message: %v", err)
	}
	if _, err := Commit(ctx, dir, "all", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, dir, "again", nil); !errors.Is(err, ErrNothing) {
		t.Errorf("nothing to commit: %v", err)
	}
}

func TestPathsCantBeOptionsOrEscape(t *testing.T) {
	ctx := context.Background()
	dir := repo(t)
	for _, p := range []string{"--output=/tmp/x", "../outside", "/etc/passwd", "C:\\x"} {
		if _, err := Diff(ctx, dir, p); !errors.Is(err, ErrBadPath) {
			t.Errorf("diff %q: %v", p, err)
		}
		if _, err := Commit(ctx, dir, "m", []string{p}); !errors.Is(err, ErrBadPath) {
			t.Errorf("commit %q: %v", p, err)
		}
	}
}

func TestAheadBehindAndPushNeedsUpstream(t *testing.T) {
	ctx := context.Background()
	remote := t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	git(t, remote, "init", "-q", "--bare", "-b", "main")
	dir := repo(t)
	if _, err := Push(ctx, dir); !errors.Is(err, ErrNoRemote) {
		t.Fatalf("push without upstream: %v", err)
	}
	git(t, dir, "remote", "add", "origin", remote)
	git(t, dir, "push", "-q", "-u", "origin", "main")
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	if _, err := Commit(ctx, dir, "b", nil); err != nil {
		t.Fatal(err)
	}
	st, _ := Read(ctx, dir)
	if st.Upstream != "origin/main" || st.Ahead != 1 {
		t.Fatalf("status = %+v", st)
	}
	if _, err := Push(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if st, _ := Read(ctx, dir); st.Ahead != 0 {
		t.Fatalf("after push ahead = %d", st.Ahead)
	}
}

func TestNotARepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	if _, err := Read(context.Background(), t.TempDir()); !errors.Is(err, ErrNotRepo) {
		t.Fatalf("plain folder: %v", err)
	}
}
