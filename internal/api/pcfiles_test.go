package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/pcfiles"
)

type filesFixture struct {
	*authzFixture
	pc        string // a stand-in for the computer's disk
	protected string // Gubern's data dir
	ownerKey  string
	phone     string // a phone paired with the default scopes
	oldPhone  string // a phone paired before files existed (no files scopes)
}

func newFilesFixture(t *testing.T) *filesFixture {
	t.Helper()
	f := newAuthzFixture(t)
	pc := t.TempDir()
	protected := filepath.Join(pc, "gubern-data")
	_ = os.MkdirAll(protected, 0o700)
	_ = os.WriteFile(filepath.Join(protected, "audit.log"), []byte("chain"), 0o600)
	pf, err := pcfiles.Open(filepath.Join(protected, "pc-files.json"), []string{protected})
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetPCFiles(pf)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, p := f.pair(t, ownerKey, `{"purpose":"device","label":"new phone"}`)
	_, phone := f.redeem(t, p.Code)
	_, p2 := f.pair(t, ownerKey, `{"purpose":"device","label":"old phone","scopes":["approvals:read","approvals:decide"]}`)
	_, old := f.redeem(t, p2.Code)
	if phone.Secret == "" || old.Secret == "" {
		t.Fatal("pairing failed")
	}
	return &filesFixture{authzFixture: f, pc: pc, protected: protected, ownerKey: ownerKey, phone: phone.Secret, oldPhone: old.Secret}
}

func q(p string) string { return url.QueryEscape(p) }

func (f *filesFixture) setMode(t *testing.T, key, mode string) int {
	t.Helper()
	body := fmt.Sprintf(`{"mode":%q,"via":"dashboard"}`, mode)
	// Turning files on is at the PC only (E3 review F4): a person's key
	// goes through the dashboard session on this machine. Phones and
	// turning off use the key as before.
	if mode != "off" && key != f.phone && key != f.oldPhone {
		return f.atPCDo(t, http.MethodPut, "/api/files/access", key, body).Code
	}
	return f.do(http.MethodPut, "/api/files/access", key, body).Code
}

func (f *filesFixture) raw(method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:5555"
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/octet-stream")
	return serve(f.s, req)
}

// D-FILES1: off by default; on only at the PC by the owner; a phone reads
// and writes while it's on and can turn it off.
func TestPCFiles_SwitchAndPhoneAccess(t *testing.T) {
	f := newFilesFixture(t)
	_ = os.WriteFile(filepath.Join(f.pc, "notes.txt"), []byte("hello from the PC"), 0o644)
	list := "/api/files/list?path=" + q(f.pc)

	// Off: nothing is reachable, from the PC or the phone.
	if rec := f.do(http.MethodGet, list, f.phone, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "files-off") {
		t.Fatalf("list while off = %d %s", rec.Code, rec.Body)
	}
	// A phone can't turn it on, nor can a person without the owner's rights.
	if c := f.setMode(t, f.phone, "write"); c != http.StatusForbidden {
		t.Fatalf("phone turned it on: %d", c)
	}
	_, operatorKey := f.principal(t, authz.Person, "operator")
	if c := f.setMode(t, operatorKey, "read"); c != http.StatusForbidden {
		t.Fatalf("operator turned it on: %d", c)
	}

	// Read-only, from the PC.
	if c := f.setMode(t, f.ownerKey, "read"); c != http.StatusOK {
		t.Fatalf("owner read-only = %d", c)
	}
	rec := f.do(http.MethodGet, list, f.phone, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "notes.txt") {
		t.Fatalf("phone list = %d %s", rec.Code, rec.Body)
	}
	rec = f.do(http.MethodGet, "/api/files/content?path="+q(filepath.Join(f.pc, "notes.txt")), f.phone, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "hello from the PC" {
		t.Fatalf("phone read = %d %q", rec.Code, rec.Body)
	}
	// A file from disk never renders as a page on this origin.
	h := rec.Header()
	if h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("download headers: %v", h)
	}
	if rec := f.raw(http.MethodPut, "/api/files/content?path="+q(filepath.Join(f.pc, "new.txt")), f.phone, "x"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "files-read-only") {
		t.Fatalf("write while read-only = %d %s", rec.Code, rec.Body)
	}

	// Read and write.
	if c := f.setMode(t, f.ownerKey, "write"); c != http.StatusOK {
		t.Fatalf("owner read-write = %d", c)
	}
	target := filepath.Join(f.pc, "from-phone.txt")
	if rec := f.raw(http.MethodPut, "/api/files/content?path="+q(target), f.phone, "written on the phone"); rec.Code != http.StatusOK {
		t.Fatalf("phone write = %d %s", rec.Code, rec.Body)
	}
	if b, _ := os.ReadFile(target); string(b) != "written on the phone" {
		t.Fatalf("on disk: %q", b)
	}
	if rec := f.do(http.MethodPost, "/api/files/mkdir", f.phone, fmt.Sprintf(`{"path":%q}`, filepath.Join(f.pc, "made"))); rec.Code != http.StatusCreated {
		t.Fatalf("mkdir = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodPost, "/api/files/rename", f.phone, fmt.Sprintf(`{"from":%q,"to":%q}`, target, filepath.Join(f.pc, "made", "moved.txt"))); rec.Code != http.StatusOK {
		t.Fatalf("rename = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodDelete, "/api/files/content?path="+q(filepath.Join(f.pc, "made", "moved.txt")), f.phone, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}

	// Gubern's own state is refused, and the refusal is audited.
	if rec := f.do(http.MethodGet, "/api/files/content?path="+q(filepath.Join(f.protected, "audit.log")), f.phone, ""); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "protected") {
		t.Fatalf("protected read = %d %s", rec.Code, rec.Body)
	}

	// A phone paired before files existed has no files scopes.
	if rec := f.do(http.MethodGet, list, f.oldPhone, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("old phone list = %d", rec.Code)
	}

	// The phone turns it off.
	if c := f.setMode(t, f.phone, "off"); c != http.StatusOK {
		t.Fatalf("phone turning it off = %d", c)
	}
	var v pcFilesView
	_ = json.Unmarshal(f.do(http.MethodGet, "/api/files/access", f.ownerKey, "").Body.Bytes(), &v)
	if v.Mode != pcfiles.Off || v.ChangedVia != "mobile" {
		t.Fatalf("after the phone turned it off: %+v", v)
	}
	if rec := f.do(http.MethodGet, list, f.phone, ""); rec.Code != http.StatusConflict {
		t.Fatalf("list after off = %d", rec.Code)
	}
}

func TestPCFiles_NotWired(t *testing.T) {
	f := newAuthzFixture(t)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	var v pcFilesView
	_ = json.Unmarshal(f.do(http.MethodGet, "/api/files/access", ownerKey, "").Body.Bytes(), &v)
	if v.Available || v.Mode != pcfiles.Off {
		t.Fatalf("unwired: %+v", v)
	}
	if rec := f.do(http.MethodGet, "/api/files/roots", ownerKey, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired roots = %d", rec.Code)
	}
}

// New phones get the files scopes by default; the switch still gates them.
func TestPCFiles_DefaultDeviceScopesIncludeFiles(t *testing.T) {
	has := map[authz.Scope]bool{}
	for _, s := range DefaultDeviceScopes {
		has[s] = true
	}
	if !has[authz.FilesRead] || !has[authz.FilesWrite] {
		t.Fatalf("default device scopes %v lack files:read/files:write", DefaultDeviceScopes)
	}
}

type memWorkspaces struct{ list []WorkspaceInfo }

func (m *memWorkspaces) List() ([]WorkspaceInfo, error) { return m.list, nil }
func (m *memWorkspaces) Resolve(name string) (string, error) {
	for _, w := range m.list {
		if w.Name == name {
			return w.Path, nil
		}
	}
	return "", ErrWorkspaceNotFound
}
func (m *memWorkspaces) Add(name, path string) (WorkspaceInfo, error) {
	if name == "" {
		name = filepath.Base(path)
	}
	w := WorkspaceInfo{Name: name, Path: path, Exists: true}
	m.list = append(m.list, w)
	return w, nil
}
func (m *memWorkspaces) Remove(string) error { return nil }

// "Work here with an agent": a phone turns a PC folder into a workspace,
// only with read-and-write access, never a protected folder, once per folder.
func TestPCFiles_WorkHereMakesAWorkspace(t *testing.T) {
	f := newFilesFixture(t)
	ws := &memWorkspaces{}
	f.s.SetWorkspaces(ws)
	proj := filepath.Join(f.pc, "my-app")
	_ = os.MkdirAll(proj, 0o755)
	body := fmt.Sprintf(`{"path":%q}`, proj)

	if c := f.setMode(t, f.ownerKey, "read"); c != http.StatusOK {
		t.Fatal(c)
	}
	if rec := f.do(http.MethodPost, "/api/files/workspace", f.phone, body); rec.Code != http.StatusForbidden {
		t.Fatalf("read-only mode made a workspace: %d %s", rec.Code, rec.Body)
	}
	if c := f.setMode(t, f.ownerKey, "write"); c != http.StatusOK {
		t.Fatal(c)
	}
	rec := f.do(http.MethodPost, "/api/files/workspace", f.phone, body)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"my-app"`) {
		t.Fatalf("work here = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodPost, "/api/files/workspace", f.phone, body); rec.Code != http.StatusOK || len(ws.list) != 1 {
		t.Fatalf("second time = %d, %d workspaces; want the same one reused", rec.Code, len(ws.list))
	}
	if rec := f.do(http.MethodPost, "/api/files/workspace", f.phone, fmt.Sprintf(`{"path":%q}`, f.protected)); rec.Code != http.StatusForbidden {
		t.Fatalf("protected folder = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/files/workspace", f.oldPhone, body); rec.Code != http.StatusForbidden {
		t.Fatalf("phone without files scopes = %d", rec.Code)
	}
}
