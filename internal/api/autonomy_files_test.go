package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

// fileRuntime records the runs an automation starts (with the workspace
// they run in), can change a watched file during the run like the run's own
// work would, and reports an emergency stop when told to.
type fileRuntime struct {
	stubRuntime
	mu        sync.Mutex
	runs      []string // workspace of each run
	duringRun func()
	stopped   bool
}

func (r *fileRuntime) Submit(ctx context.Context, _, _ string) (<-chan string, error) {
	r.mu.Lock()
	r.runs = append(r.runs, agentevents.WorkspaceFrom(ctx))
	f := r.duringRun
	r.mu.Unlock()
	if f != nil {
		f()
	}
	ch := make(chan string)
	close(ch)
	return ch, nil
}
func (r *fileRuntime) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.runs) }
func (r *fileRuntime) EmergencyStop(string, string) error {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	return nil
}
func (r *fileRuntime) EmergencyRelease(string) error {
	r.mu.Lock()
	r.stopped = false
	r.mu.Unlock()
	return nil
}
func (r *fileRuntime) EmergencyState() EmergencyState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return EmergencyState{Stopped: r.stopped}
}

func waitFor(t *testing.T, cond func() bool) bool {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// E6 stage 2 F1–F4: a file automation is created at the PC with its
// workspace resolved by the server; the first look is a baseline; a change
// starts one run in that workspace; the run's own changes don't start it
// again; nothing starts during the emergency stop.
func TestFileAutomation_TriggersOnChangeOnly(t *testing.T) {
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	rt := &fileRuntime{}
	f.s.SetAgentRuntime(rt)
	e3r3EventLog(t, f.s)
	ws := t.TempDir()
	f.s.SetWorkspaces(&memWorkspaces{list: []WorkspaceInfo{{Name: "proj", Path: ws, Exists: true}}})
	_, owner := f.principal(t, authz.Person, "owner")
	body := `{"level":"L4","session_id":"e6-file","task":"tidy the inbox","workspace":"proj","operations":["write_file"],"network":"off",` +
		`"token_budget":5000,"max_steps":5,"days":1,"event_source":"file","watch":"inbox","confirm":true}`
	rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", owner, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Grant autonomy.Record `json:"grant"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Grant.Trigger != "file" || out.Grant.Watch != "inbox" || out.Grant.Workspace != ws {
		t.Fatalf("grant = trigger %q watch %q workspace %q; want file, inbox, %s", out.Grant.Trigger, out.Grant.Watch, out.Grant.Workspace, ws)
	}

	inbox := filepath.Join(ws, "inbox")
	_ = os.MkdirAll(inbox, 0o700)
	f.s.fileTick() // baseline
	if rt.count() != 0 {
		t.Fatal("the first look started a run")
	}
	f.s.fileTick()
	if rt.count() != 0 {
		t.Fatal("no change, but a run started")
	}

	// The run's own change: it writes into the watched folder.
	rt.duringRun = func() { _ = os.WriteFile(filepath.Join(inbox, "done.txt"), []byte("by the run"), 0o600) }
	_ = os.WriteFile(filepath.Join(inbox, "new.txt"), []byte("from outside"), 0o600)
	f.s.fileTick()
	if !waitFor(t, func() bool { return rt.count() == 1 }) {
		t.Fatalf("a change started %d runs, want 1", rt.count())
	}
	rt.mu.Lock()
	gotWS := rt.runs[0]
	rt.mu.Unlock()
	if gotWS != ws {
		t.Fatalf("the run worked in %q, want the grant's workspace %q", gotWS, ws)
	}
	// After the run, the baseline includes the run's own change.
	st := f.s.fileWatch()
	if !waitFor(t, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return !st.running[out.Grant.ID] }) {
		t.Fatal("the run never finished")
	}
	now, _, _ := autonomy.WatchSnapshot(ws, "inbox")
	st.mu.Lock()
	base := st.sig[out.Grant.ID]
	st.mu.Unlock()
	if base != now {
		t.Fatal("the run's own change would start it again (the baseline wasn't re-taken)")
	}
	rt.duringRun = nil

	// During the emergency stop, a change starts nothing.
	_ = rt.EmergencyStop("owner", "test")
	_ = os.WriteFile(filepath.Join(inbox, "later.txt"), []byte("x"), 0o600)
	f.s.scheduleTick()
	time.Sleep(100 * time.Millisecond)
	if rt.count() != 1 {
		t.Fatalf("a run started during the emergency stop (%d runs)", rt.count())
	}
}

// F1: a file automation needs a known workspace and a safe watch path.
func TestFileAutomation_Refusals(t *testing.T) {
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	f.s.SetAgentRuntime(&fileRuntime{})
	f.s.SetWorkspaces(&memWorkspaces{list: []WorkspaceInfo{{Name: "proj", Path: t.TempDir(), Exists: true}}})
	_, owner := f.principal(t, authz.Person, "owner")
	base := `"level":"L4","session_id":"e6-bad","task":"t","operations":["write_file"],"network":"off","token_budget":5000,"max_steps":5,"days":1,"event_source":"file","confirm":true`
	for name, body := range map[string]string{
		"no workspace":      `{` + base + `,"watch":"inbox"}`,
		"unknown workspace": `{` + base + `,"workspace":"nope","watch":"inbox"}`,
		"absolute watch":    `{` + base + `,"workspace":"proj","watch":"/etc"}`,
		"escaping watch":    `{` + base + `,"workspace":"proj","watch":"../up"}`,
		"git watch":         `{` + base + `,"workspace":"proj","watch":".git"}`,
		"config watch":      `{` + base + `,"workspace":"proj","watch":"gubern.cue"}`,
		"no watch":          `{` + base + `,"workspace":"proj"}`,
	} {
		if rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", owner, body); rec.Code == http.StatusCreated {
			t.Errorf("%s: created (%s)", name, rec.Body)
		}
	}
}

// E6 stage 2, git: a new commit on the watched branch starts one run; the
// first look is a baseline; a bad branch name is refused.
func TestGitAutomation_TriggersOnNewCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	f := newAuthzFixture(t)
	e3r2Autonomy(t, f)
	rt := &fileRuntime{}
	f.s.SetAgentRuntime(rt)
	e3r3EventLog(t, f.s)
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", ws, "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("1"), 0o600)
	git("add", "a.txt")
	git("commit", "-q", "-m", "one")
	f.s.SetWorkspaces(&memWorkspaces{list: []WorkspaceInfo{{Name: "repo", Path: ws, Exists: true}}})
	_, owner := f.principal(t, authz.Person, "owner")
	base := `"level":"L4","session_id":"e6-git","task":"review the new commit","workspace":"repo","operations":["write_file"],"network":"off",` +
		`"token_budget":5000,"max_steps":5,"days":1,"event_source":"git","confirm":true`
	if rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", owner, `{`+base+`,"watch":"a..b"}`); rec.Code == http.StatusCreated {
		t.Fatal("a bad branch name was accepted")
	}
	rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", owner, `{`+base+`,"watch":"main"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Grant autonomy.Record `json:"grant"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Grant.Trigger != "git" || out.Grant.Watch != "git:main" {
		t.Fatalf("grant trigger %q watch %q", out.Grant.Trigger, out.Grant.Watch)
	}
	f.s.fileTick() // baseline
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("uncommitted"), 0o600)
	f.s.fileTick()
	if rt.count() != 0 {
		t.Fatal("a run started without a new commit")
	}
	git("commit", "-q", "-am", "two")
	f.s.fileTick()
	if !waitFor(t, func() bool { return rt.count() == 1 }) {
		t.Fatalf("a new commit started %d runs, want 1", rt.count())
	}
}
