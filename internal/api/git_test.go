package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type fakePusher struct{ dir, session string }

func (p *fakePusher) RequestPush(_ context.Context, dir, _, session, _ string) (string, error) {
	p.dir, p.session = dir, session
	return "ap-push-1", nil
}

func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// The Git panel: status, diff and commit for a workspace; a push only
// returns an approval, in a session the caller owns.
func TestGitPanel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	f := newAuthzFixture(t)
	dir := t.TempDir()
	gitT(t, dir, "init", "-q", "-b", "main")
	gitT(t, dir, "config", "user.email", "t@example.com")
	gitT(t, dir, "config", "user.name", "T")
	gitT(t, dir, "config", "commit.gpgsign", "false")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644)
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-q", "-m", "first")
	remote := t.TempDir()
	gitT(t, remote, "init", "-q", "--bare", "-b", "main")
	gitT(t, dir, "remote", "add", "origin", remote)
	gitT(t, dir, "push", "-q", "-u", "origin", "main")
	f.s.SetWorkspaces(&memWorkspaces{list: []WorkspaceInfo{{Name: "app", Path: dir, Exists: true}}})
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, viewerKey := f.principal(t, authz.Person, "viewer")

	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644)
	rec := f.do(http.MethodGet, "/api/workspaces/app/git", ownerKey, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"path":"a.txt"`) || !strings.Contains(rec.Body.String(), `"branch":"main"`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	rec = f.do(http.MethodGet, "/api/workspaces/app/git/diff?file=a.txt", ownerKey, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "+two") {
		t.Fatalf("diff = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodGet, "/api/workspaces/app/git/diff?file=--output%3Dx", ownerKey, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("option as a path = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/workspaces/app/git/commit", viewerKey, `{"message":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer commit = %d", rec.Code)
	}
	rec = f.do(http.MethodPost, "/api/workspaces/app/git/commit", ownerKey, `{"message":"update a"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("commit = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodPost, "/api/workspaces/app/git/commit", ownerKey, `{"message":"again"}`); rec.Code != http.StatusConflict {
		t.Fatalf("nothing to commit = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/workspaces/app/git/push", ownerKey, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("push without approvals = %d", rec.Code)
	}
	p := &fakePusher{}
	f.s.SetGitPusher(p)
	rec = f.do(http.MethodPost, "/api/workspaces/app/git/push", ownerKey, "")
	var out struct {
		ApprovalID string `json:"approval_id"`
		SessionID  string `json:"session_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusAccepted || out.ApprovalID != "ap-push-1" || p.dir != dir || p.session != out.SessionID {
		t.Fatalf("push = %d %+v %+v", rec.Code, out, p)
	}
	if owner, _ := f.st.Owner("session", out.SessionID); owner == "" {
		t.Fatal("the push approval's session has no owner, so nobody could decide it")
	}
	if rec := f.do(http.MethodGet, "/api/workspaces/nope/git", ownerKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown workspace = %d", rec.Code)
	}
}
