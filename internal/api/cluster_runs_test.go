package api

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
)

// capturingRuntime records what a resumed run was started with.
type capturingRuntime struct {
	stubRuntime
	mu      sync.Mutex
	message string
	session string
	resume  string
	runID   string
	ws      string
}

func (c *capturingRuntime) Submit(ctx context.Context, message, session string) (<-chan string, error) {
	c.mu.Lock()
	c.message, c.session = message, session
	c.resume, c.runID, c.ws = agentevents.ResumeFrom(ctx), agentevents.RunIDFrom(ctx), agentevents.WorkspaceFrom(ctx)
	c.mu.Unlock()
	ch := make(chan string)
	close(ch)
	return ch, nil
}

// A run whose node left is continued here from the replicated checkpoint,
// exactly like a manual resume: same session, the checkpoint's task and
// workspace, the old run id as the resume point, and the cluster hooks see
// the new run start and finish.
func TestResumeDetached_ContinuesFromTheReplicatedCheckpoint(t *testing.T) {
	rt := &capturingRuntime{}
	s, _ := newAuthedAgentServer(t, rt)
	el, err := eventlog.Open(filepath.Join(t.TempDir(), "events.db"), eventlog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = el.Close() })
	s.SetEventLog(el)
	started, finished := make(chan string, 1), make(chan string, 1)
	s.SetRunHooks(RunHooks{
		Started:  func(_ context.Context, id, session, _, _ string) { started <- id + "|" + session },
		Finished: func(_ context.Context, id, status string) { finished <- id + "|" + status },
	})

	cp := []byte(`{"session":"deploy-fix-2241","task":"deploy the fix","check":"make test","workspace":"/srv/app","state":{"step":3}}`)
	// The recorded person must still exist and be active (E3 round 4, R4-4):
	// the test key's own person.
	ps, err := s.identity.Principals()
	if err != nil || len(ps) == 0 {
		t.Fatalf("no test person: %v", err)
	}
	newID, err := s.ResumeDetached(context.Background(), "run-on-dead-node", ps[0].ID, cp)
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	got := struct{ message, session, resume, runID, ws string }{rt.message, rt.session, rt.resume, rt.runID, rt.ws}
	rt.mu.Unlock()
	if got.session != "deploy-fix-2241" || got.message != `/agent --check "make test" deploy the fix` {
		t.Errorf("submitted %q in %q", got.message, got.session)
	}
	if got.resume != "run-on-dead-node" || got.runID != newID || got.ws != "/srv/app" {
		t.Errorf("context: resume %q, run %q (new %q), workspace %q", got.resume, got.runID, newID, got.ws)
	}
	for name, ch := range map[string]chan string{"started": started, "finished": finished} {
		select {
		case v := <-ch:
			if v[:len(newID)] != newID {
				t.Errorf("%s hook for %q, want %q", name, v, newID)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s hook", name)
		}
	}
	if run, err := el.Get(newID); err != nil || run.SessionID != "deploy-fix-2241" {
		t.Errorf("event log run: %+v, %v", run, err)
	}

	if _, err := s.ResumeDetached(context.Background(), "x", "sandy", []byte(`{"task":""}`)); err == nil {
		t.Error("an unreadable checkpoint was resumed")
	}
}
