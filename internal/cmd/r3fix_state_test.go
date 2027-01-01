package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/config"
	"github.com/sandeepbollavaram/vortex/internal/pathguard"
)

// R3-1: directory-kind state relocated to an existing folder is protected as
// that folder (reads denied, writes refused), and its sibling, an ordinary
// project folder, is not.
func TestRelocatedStateDirs_DirectoryStateIsItsOwnFolder(t *testing.T) {
	base := t.TempDir()
	store := filepath.Join(base, "secret-store")
	raft := filepath.Join(base, "raft-data") // not created yet
	project := filepath.Join(base, "project")
	for _, d := range []string{store, project} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	inStore := filepath.Join(store, "entry.enc")
	inProject := filepath.Join(project, "main.go")
	for _, p := range []string{inStore, inProject} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GUBERN_SECRET_STORE", store)
	t.Setenv("GUBERN_RAFT_DIR", raft)
	protected := pathguard.CanonicalAll(relocatedStateDirs())
	g := pathguard.NewReadGuard(protected)
	if !pathguard.Covers(protected, inStore) || !g.Denied(inStore) {
		t.Errorf("a file in the relocated secret store is not protected")
	}
	if !pathguard.Covers(protected, filepath.Join(raft, "log.db")) {
		t.Errorf("the relocated raft folder (not yet created) is not protected")
	}
	if pathguard.Covers(protected, inProject) || g.Denied(inProject) {
		t.Errorf("a folder beside the relocated secret store was protected too")
	}
}

// R3-2: with no --config, both config names in the working folder are
// protected, whichever is active; an explicit --config protects only it.
func TestProtectedSystemFiles_BothConfigNames(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, p := range []string{"", config.DefaultPath} {
		set := protectedSystemFiles(p)
		for _, name := range []string{config.DefaultPath, config.LegacyPath} {
			abs, _ := filepath.Abs(name)
			if !pathguard.Covers(pathguard.CanonicalAll(set), abs) {
				t.Errorf("protectedSystemFiles(%q) leaves %s unprotected", p, name)
			}
		}
	}
	explicit := filepath.Join(dir, "custom.cue")
	set := pathguard.CanonicalAll(protectedSystemFiles(explicit))
	if !pathguard.Covers(set, explicit) {
		t.Error("the explicit config is not protected")
	}
}
