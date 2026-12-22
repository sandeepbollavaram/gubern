package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

type removableWorkspaces struct{ memWorkspaces }

func (m *removableWorkspaces) Remove(name string) error {
	if len(m.list) == 0 || m.list[0].Name != name {
		return ErrWorkspaceNotFound
	}
	m.list = nil
	return nil
}

type workspaceRevoker struct {
	sandbox.Sandbox
	paths []string
	err   error
}

func (b *workspaceRevoker) RevokeWorkspace(path string) error {
	b.paths = append(b.paths, path)
	return b.err
}

func TestWorkspaceRemoveGrants(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"revoked", nil, http.StatusNoContent},
		{"cleanup failure", errors.New("identity mismatch"), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			log, err := audit.NewLog(filepath.Join(t.TempDir(), "test.log"), []byte("test"))
			if err != nil {
				t.Fatal(err)
			}
			s.SetAuditLog(log)
			store := &removableWorkspaces{}
			path := filepath.Join(t.TempDir(), "no-longer-present")
			store.list = []WorkspaceInfo{{Name: "app", Path: path}}
			box := &workspaceRevoker{err: tc.err}
			s.SetWorkspaces(WithWorkspaceSandbox(store, box))
			request := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodDelete, "/api/workspaces/app", nil)
				req.SetPathValue("name", "app")
				rec := httptest.NewRecorder()
				s.handleWorkspaceRemove(rec, req)
				return rec
			}
			rec := request()
			if rec.Code != tc.code || len(store.list) != 0 || len(box.paths) != 1 || box.paths[0] != path {
				t.Fatalf("response %d, remaining %+v, revoked %v", rec.Code, store.list, box.paths)
			}
			want := ""
			if tc.err != nil {
				want = tc.err.Error()
				var body map[string]any
				if json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["removed"] != true ||
					body["grants_revoked"] != false || body["error"] != want {
					t.Fatalf("response %s", rec.Body.String())
				}
			}
			entries, err := log.Query(audit.QueryFilter{Action: "workspace.removed"})
			if err != nil || len(entries) != 1 || entries[0].Detail["grants_revoked"] != (tc.err == nil) || entries[0].Detail["error"] != want {
				t.Fatalf("audit %+v, %v", entries, err)
			}
			if request().Code != http.StatusNotFound || len(box.paths) != 1 {
				t.Fatal("unexpected cleanup after failed removal")
			}
		})
	}
}
