package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type fakeBrowser struct {
	owner  string
	closed int
	ended  []string
}

func (f *fakeBrowser) List(p string) (any, map[string]any) {
	if p != f.owner {
		return []any{}, nil
	}
	return []any{map[string]string{"id": "bs_1"}}, map[string]any{"max_sessions": 3}
}
func (f *fakeBrowser) Detail(id, p string) (any, error) {
	if id != "bs_1" || p != f.owner {
		return nil, ErrBrowserNoSession
	}
	return map[string]string{"id": "bs_1", "state": "ready"}, nil
}
func (f *fakeBrowser) View(_ context.Context, id, p string) ([]byte, error) {
	if _, err := f.Detail(id, p); err != nil {
		return nil, err
	}
	return []byte{0xff, 0xd8, 0xff}, nil
}
func (f *fakeBrowser) Close(id, p, _ string) (bool, error) {
	if _, err := f.Detail(id, p); err != nil {
		return false, err
	}
	f.closed++
	return true, nil
}
func (f *fakeBrowser) RunEnded(run, status string) { f.ended = append(f.ended, run+":"+status) }

// The dashboard sees and closes only its own browser sessions.
func TestBrowserRoutes_OwnSessionsOnly(t *testing.T) {
	f := newAuthzFixture(t)
	ownerID, ownerKey := f.principal(t, authz.Person, "owner")
	_, otherKey := f.principal(t, authz.Person, "owner")
	fb := &fakeBrowser{owner: ownerID}
	f.s.SetBrowser(fb)
	get := func(path, key string) (int, string) {
		rec := f.raw(http.MethodGet, path, "", reqOpt{bearer: key, remote: "127.0.0.1:1", host: "127.0.0.1:9090"})
		return rec.Code, rec.Body.String()
	}
	if c, b := get("/api/browser/sessions", ownerKey); c != 200 || !strings.Contains(b, "bs_1") {
		t.Fatalf("list: %d %s", c, b)
	}
	if c, b := get("/api/browser/sessions", otherKey); c != 200 || strings.Contains(b, "bs_1") {
		t.Fatalf("another user sees the session: %d %s", c, b)
	}
	if c, _ := get("/api/browser/sessions/bs_1", otherKey); c != http.StatusNotFound {
		t.Fatalf("another user's detail: %d", c)
	}
	if c, _ := get("/api/browser/sessions/bs_1/view", ownerKey); c != 200 {
		t.Fatalf("view: %d", c)
	}
	post := func(key string) int {
		return f.raw(http.MethodPost, "/api/browser/sessions/bs_1/close", "{}", reqOpt{bearer: key, remote: "127.0.0.1:1", host: "127.0.0.1:9090"}).Code
	}
	if c := post(otherKey); c != http.StatusNotFound || fb.closed != 0 {
		t.Fatalf("another user closed it: %d", c)
	}
	if c := post(ownerKey); c != 200 || fb.closed != 1 {
		t.Fatalf("close: %d", c)
	}
	// Run ends reach the runtime.
	f.s.runFinished("run-9", "cancelled")
	if len(fb.ended) != 1 || fb.ended[0] != "run-9:cancelled" {
		t.Fatalf("run end: %v", fb.ended)
	}
}
