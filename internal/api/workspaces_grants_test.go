package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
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

type workspaceRetirer struct {
	workspaceRevoker
	retired, admitted []string
}

func (b *workspaceRetirer) RetireWorkspace(path string) error {
	b.retired = append(b.retired, path)
	return nil
}

func (b *workspaceRetirer) AdmitWorkspace(path string) { b.admitted = append(b.admitted, path) }

type listedWorkspaces struct {
	WorkspacesBackend
	list []WorkspaceInfo
}

func (m *listedWorkspaces) List() ([]WorkspaceInfo, error) { return m.list, nil }
func (m *listedWorkspaces) Add(name, path string) (WorkspaceInfo, error) {
	ws := WorkspaceInfo{Name: name, Path: path}
	m.list = append(m.list, ws)
	return ws, nil
}
func (m *listedWorkspaces) Remove(name string) error {
	m.list = slices.DeleteFunc(slices.Clone(m.list), func(w WorkspaceInfo) bool { return w.Name == name })
	return nil
}

// Removing a workspace closes its folder, unless another workspace (here the
// default one) is the same folder; adding it again opens it.
func TestWorkspaceRemoveRetiresTheFolder(t *testing.T) {
	dir, home := filepath.Join(t.TempDir(), "app"), filepath.Join(t.TempDir(), "home")
	store := &listedWorkspaces{list: []WorkspaceInfo{{Name: "default", Path: home, Default: true}}}
	box := &workspaceRetirer{}
	b := WithWorkspaceSandbox(store, box).(*revokingWorkspaces)
	for name, path := range map[string]string{"app": dir, "alias": home} {
		if _, err := b.Add(name, path); err != nil {
			t.Fatal(err)
		}
		if rerr, gerr := b.removeAndRevoke(name); rerr != nil || gerr != nil {
			t.Fatal(rerr, gerr)
		}
	}
	if !slices.Equal(box.retired, []string{dir}) || !slices.Equal(box.paths, []string{home}) {
		t.Errorf("retired %v, only revoked %v", box.retired, box.paths)
	}
	if len(box.admitted) != 2 {
		t.Errorf("admitted %v", box.admitted)
	}
}

// A schedule keeps the folder it was approved for, so removing the workspace
// ends it. Grants for other folders, or for a folder that is another
// workspace too, go on.
func TestWorkspaceRemoveEndsItsSchedules(t *testing.T) {
	s := newTestServer(t)
	log, err := audit.NewLog(filepath.Join(t.TempDir(), "test.log"), []byte("test"))
	if err != nil {
		t.Fatal(err)
	}
	s.SetAuditLog(log)
	grants, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = grants.Close() })
	s.SetAutonomyStore(grants)
	app, other := t.TempDir(), t.TempDir()
	s.SetWorkspaces(&listedWorkspaces{list: []WorkspaceInfo{{Name: "app", Path: app}, {Name: "other", Path: other}, {Name: "alias", Path: other}}})
	ids := map[string]string{}
	for name, dir := range map[string]string{"app": app, "other": other, "none": ""} {
		rec, err := grants.CreateGrant(autonomy.GrantRequest{Grant: agentevents.Grant{
			Level: agentevents.LevelL4, SessionID: "s", PrincipalID: "p", Task: "t", Workspace: dir, Operations: []string{"read_file"},
			Network: "off", TokenBudget: 5000, MaxSteps: 5,
		}, IntervalMin: 60, Window: 24 * time.Hour}, "p", func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = rec.ID
	}
	remove := func(name string) {
		req := httptest.NewRequest(http.MethodDelete, "/api/workspaces/"+name, nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		s.handleWorkspaceRemove(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("remove %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	remove("app")
	remove("alias")
	for name, want := range map[string]error{"app": autonomy.ErrRevoked, "other": nil, "none": nil} {
		if err := grants.CheckGrant(ids[name]); !errors.Is(err, want) {
			t.Errorf("grant for %s: %v, want %v", name, err, want)
		}
	}
	remove("other")
	if err := grants.CheckGrant(ids["other"]); !errors.Is(err, autonomy.ErrRevoked) {
		t.Errorf("the last entry for the folder is gone, but its grant is %v", err)
	}
}
