package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type fakeLSP struct{ dir, file string }

func (f *fakeLSP) Diagnose(_ context.Context, dir, file string) (map[string]any, error) {
	f.dir, f.file = dir, file
	if strings.Contains(file, "..") {
		return nil, fmt.Errorf("%w: %s", ErrOutsideWorkspace, file)
	}
	return map[string]any{"diagnostics": []any{map[string]any{"message": "x declared and not used"}}, "count": 1}, nil
}

func (f *fakeLSP) Navigate(_ context.Context, dir, file, what string, line, col int) (map[string]any, error) {
	f.dir, f.file = dir, file
	if strings.Contains(file, "..") {
		return nil, fmt.Errorf("%w: %s", ErrOutsideWorkspace, file)
	}
	return map[string]any{"locations": []any{map[string]any{"file": "a.go", "line": line, "col": col}}, "what": what}, nil
}

// Code navigation for Studio (E12 stage 2): the read scope, a checked query,
// confined to the workspace.
func TestWorkspaceSymbol(t *testing.T) {
	f := newAuthzFixture(t)
	dir := t.TempDir()
	f.s.SetWorkspaces(&memWorkspaces{list: []WorkspaceInfo{{Name: "app", Path: dir, Exists: true}}})
	_, owner := f.principal(t, authz.Person, "owner")
	f.s.SetLSP(&fakeLSP{})
	ok := "/api/workspaces/app/symbol?file=a.go&line=3&col=5&what=definition"
	if rec := f.do(http.MethodGet, ok, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a credential = %d", rec.Code)
	}
	_, readonly := f.principal(t, authz.Person, "readonly")
	if rec := f.do(http.MethodGet, ok, readonly, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("without agents:read = %d", rec.Code)
	}
	if rec := f.do(http.MethodGet, ok, owner, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"line":3`) {
		t.Fatalf("symbol = %d %s", rec.Code, rec.Body)
	}
	for name, q := range map[string]string{
		"no what": "file=a.go&line=1&col=1", "bad what": "file=a.go&line=1&col=1&what=rename",
		"zero line": "file=a.go&line=0&col=1&what=hover", "no col": "file=a.go&line=1&what=hover",
		"no file": "line=1&col=1&what=hover", "outside": "file=..%2Fx.go&line=1&col=1&what=hover",
	} {
		if rec := f.do(http.MethodGet, "/api/workspaces/app/symbol?"+q, owner, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d", name, rec.Code)
		}
	}
}

// The Studio editor's diagnostics (E12 stage 1): a workspace's file, read
// scope, confined; honest when unavailable.
func TestWorkspaceDiagnostics(t *testing.T) {
	f := newAuthzFixture(t)
	dir := t.TempDir()
	f.s.SetWorkspaces(&memWorkspaces{list: []WorkspaceInfo{{Name: "app", Path: dir, Exists: true}}})
	_, ownerKey := f.principal(t, authz.Person, "owner")

	if rec := f.do(http.MethodGet, "/api/workspaces/app/diagnostics?file=main.go", ownerKey, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without language servers = %d", rec.Code)
	}
	l := &fakeLSP{}
	f.s.SetLSP(l)
	if rec := f.do(http.MethodGet, "/api/workspaces/app/diagnostics?file=main.go", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a credential = %d", rec.Code)
	}
	rec := f.do(http.MethodGet, "/api/workspaces/app/diagnostics?file=main.go", ownerKey, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "declared and not used") || l.dir != dir || l.file != "main.go" {
		t.Fatalf("diagnostics = %d %s (dir %q file %q)", rec.Code, rec.Body, l.dir, l.file)
	}
	if rec := f.do(http.MethodGet, "/api/workspaces/app/diagnostics?file=..%2F..%2Fsecret.go", ownerKey, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "outside-workspace") {
		t.Fatalf("outside the workspace = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodGet, "/api/workspaces/app/diagnostics", ownerKey, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("no file = %d", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/workspaces/nope/diagnostics?file=a.go", ownerKey, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown workspace = %d", rec.Code)
	}
	if routeScopes["GET /api/workspaces/{name}/diagnostics"] != authz.AgentsRead {
		t.Fatal("diagnostics must need the read scope")
	}
}
