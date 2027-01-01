package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// symlinkOrSkip makes link → target, skipping where the OS doesn't let this
// user create links (Windows without Developer Mode).
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("can't create a symlink here: %v", err)
	}
}

// Audit 19, F-1: deleting a link removes the link, never the file it points at.
func TestDeleteFile_RemovesTheLinkNotItsTarget(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	actual := filepath.Join(dir, "real.txt")
	put(t, actual, "keep me")
	link := filepath.Join(dir, "alias.txt")
	symlinkOrSkip(t, actual, link)

	tl := DeleteFileTool{cfg: cfg}
	req := wantApproval(t, func() error {
		_, err := tl.Execute(context.Background(), map[string]any{"path": "alias.txt"})
		return err
	}())
	if !strings.Contains(req.Description, "link") || !strings.Contains(req.Preview, "(kept)") {
		t.Errorf("approval doesn't say it's a link: %+v", req)
	}
	tl.approved = true
	if _, err := tl.Execute(context.Background(), map[string]any{"path": "alias.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("link still there: %v", err)
	}
	if readStr(t, actual) != "keep me" {
		t.Error("the link's target was changed")
	}
}

// Audit 19, F-1: moving a link moves the link; the target stays put.
func TestMoveFile_MovesTheLinkNotItsTarget(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	actual := filepath.Join(dir, "real.txt")
	put(t, actual, "data")
	symlinkOrSkip(t, actual, filepath.Join(dir, "alias.txt"))

	tl := MoveFileTool{cfg: cfg} // no approval required in this config
	if _, err := tl.Execute(context.Background(), map[string]any{"from": "alias.txt", "to": "sub/moved.txt"}); err != nil {
		t.Fatal(err)
	}
	if readStr(t, actual) != "data" {
		t.Fatal("target moved or changed")
	}
	fi, err := os.Lstat(filepath.Join(dir, "sub", "moved.txt"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("moved entry isn't the link: %v %v", fi, err)
	}
}

// A link whose target leaves the workspace is refused for every entry
// operation (conservative: the link isn't touched).
func TestEntryTools_RefuseLinksLeavingTheWorkspace(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	put(t, outside, "outside")
	symlinkOrSkip(t, outside, filepath.Join(dir, "escape.txt"))

	del := DeleteFileTool{cfg: cfg, approved: true}
	if _, err := del.Execute(context.Background(), map[string]any{"path": "escape.txt"}); err == nil {
		t.Error("delete of an escaping link was allowed")
	}
	if _, err := (MoveFileTool{cfg: cfg}).Execute(context.Background(), map[string]any{"from": "escape.txt", "to": "x.txt"}); err == nil {
		t.Error("move of an escaping link was allowed")
	}
	if readStr(t, outside) != "outside" {
		t.Error("outside file changed")
	}
}

// Audit 19, F-2: a folder delete says it can't be undone and how much it holds.
func TestDeleteFile_FolderApprovalSaysItCantBeUndone(t *testing.T) {
	dir, cfg := fsWorkspace(t)
	put(t, filepath.Join(dir, "build", "a.txt"), "a")
	put(t, filepath.Join(dir, "build", "deep", "b.txt"), "b")
	_, err := DeleteFileTool{cfg: cfg}.Execute(context.Background(), map[string]any{"path": "build", "recursive": true})
	req := wantApproval(t, err)
	if !strings.Contains(req.Preview, "can't be undone") || !strings.Contains(req.Preview, "2 file(s) in 1 folder(s)") {
		t.Errorf("preview = %q", req.Preview)
	}
}

func TestEntryTools_RefuseNamelessPaths(t *testing.T) {
	_, cfg := fsWorkspace(t)
	for _, p := range []string{".", "..", "sub/.."} {
		if _, err := (DeleteFileTool{cfg: cfg, approved: true}).Execute(context.Background(), map[string]any{"path": p, "recursive": true}); err == nil {
			t.Errorf("delete %q was allowed", p)
		}
	}
}
