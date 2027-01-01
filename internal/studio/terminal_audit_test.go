package studio

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type actorAudit struct {
	mu    sync.Mutex
	calls []string // actor|action
	fail  bool
}

func (a *actorAudit) Append(_ context.Context, actor, action, _ string, _ map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return errors.New("disk full")
	}
	a.calls = append(a.calls, actor+"|"+action)
	return nil
}

func (a *actorAudit) find(action string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if actor, act, _ := strings.Cut(c, "|"); act == action {
			return actor, true
		}
	}
	return "", false
}

// asPrincipal serves h as the API does after authorizing a Studio request.
func asPrincipal(h http.Handler, id string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(authz.WithPrincipal(r.Context(), id)))
	})
}

// R3 G-8: a terminal session's audit entries name the authorized person.
func TestTerminal_AuditNamesThePrincipal(t *testing.T) {
	rec := &actorAudit{}
	m := NewTerminalManager(TerminalConfig{Logger: discardLogger(), AuditLog: rec, Shell: sleepShell()})
	srv := httptest.NewServer(asPrincipal(m.Handler(), "owner-1"))
	defer srv.Close()

	conn := dialWS(t, srv.URL)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := rec.find("studio.terminal.start"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if actor, ok := rec.find("studio.terminal.start"); !ok || actor != "owner-1" {
		t.Fatalf("start entry actor = %q (found %v), want owner-1", actor, ok)
	}
	_ = conn.Close()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := rec.find("studio.terminal.end"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if actor, ok := rec.find("studio.terminal.end"); !ok || actor != "owner-1" {
		t.Errorf("end entry actor = %q (found %v), want owner-1", actor, ok)
	}
}

// Decision D19: when the session's audit record can't be written, no shell
// starts and the person is told why.
func TestTerminal_RefusedWhenTheAuditCantBeWritten(t *testing.T) {
	rec := &actorAudit{fail: true}
	m := NewTerminalManager(TerminalConfig{Logger: discardLogger(), AuditLog: rec, Shell: sleepShell()})
	srv := httptest.NewServer(asPrincipal(m.Handler(), "owner-1"))
	defer srv.Close()

	conn := dialWS(t, srv.URL)
	defer func() { _ = conn.Close() }()
	_ = conn.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	msg, err := conn.ReadText()
	if err != nil || !strings.Contains(string(msg), "audit log can't be written") {
		t.Fatalf("message = %q err = %v", msg, err)
	}
	if n := m.SessionCount(); n != 0 {
		t.Errorf("%d session(s) open after a refused start", n)
	}
}

func TestStudioActor(t *testing.T) {
	if got := studioActor(context.Background()); got != "studio" {
		t.Errorf("no principal: %q", got)
	}
	if got := studioActor(authz.WithPrincipal(context.Background(), "p1")); got != "p1" {
		t.Errorf("principal: %q", got)
	}
}
