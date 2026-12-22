package studio

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type recAudit struct {
	mu   sync.Mutex
	fail bool
	recs []string
}

func (a *recAudit) Append(_ context.Context, actor, action, _ string, _ map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return errors.New("disk full")
	}
	a.recs = append(a.recs, actor+" "+action)
	return nil
}

func headOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// Decision D19: a commit or push from the Studio git panel is audited
// before it runs, naming the person, and refused when its audit record
// can't be written.
func TestGitPanel_AuditBeforeActing(t *testing.T) {
	dir := initRepo(t)
	au := &recAudit{fail: true}
	gp, err := NewGitPanel(GitPanelConfig{RepoPath: dir, AuditLog: au, Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	h := gp.Handler()
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("changed\n"), 0o600)
	before := headOf(t, dir)

	if rec := gitReq(t, h, http.MethodPost, "/studio/git/commit", `{"message":"x"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("commit with a failing audit = %d %s", rec.Code, rec.Body)
	}
	if headOf(t, dir) != before {
		t.Fatal("a commit ran although its audit record couldn't be written")
	}
	if out, _ := exec.Command("git", "-C", dir, "diff", "--cached", "--name-only").Output(); len(strings.TrimSpace(string(out))) != 0 {
		t.Fatalf("files were staged without an audit record: %s", out)
	}
	if rec := gitReq(t, h, http.MethodPost, "/studio/git/push", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("push with a failing audit = %d %s", rec.Code, rec.Body)
	}

	// With the audit working: the intent comes first and names the person.
	au.fail = false
	r, _ := http.NewRequest(http.MethodPost, "/studio/git/commit", strings.NewReader(`{"message":"y"}`))
	r = r.WithContext(authz.WithPrincipal(r.Context(), "owner-1"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || headOf(t, dir) == before {
		t.Fatalf("commit = %d %s", rec.Code, rec.Body)
	}
	if len(au.recs) < 2 || !strings.HasSuffix(au.recs[0], "studio.git.commit.intent") || !strings.HasSuffix(au.recs[1], "studio.git.commit") {
		t.Fatalf("audit order %v", au.recs)
	}
	if !strings.Contains(au.recs[0], "owner-1") {
		t.Fatalf("the audit record doesn't name the person: %v", au.recs)
	}
}
