package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/audit"
)

// brokenAudit wires an audit log that can no longer be written (its file is
// read-only), as when the disk fills up or the volume goes read-only.
func brokenAudit(t *testing.T, s *Server) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(path, []byte("test-key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := al.Append(t.Context(), "test", "setup", "x", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if err := al.Append(t.Context(), "test", "probe", "x", nil); err == nil {
		t.Skip("this platform still lets the process write a read-only file")
	}
	s.SetAuditLog(al)
}

func auditReason(t *testing.T, body string) string {
	t.Helper()
	var m map[string]string
	_ = json.Unmarshal([]byte(body), &m)
	return m["reason"]
}

// Decision D19: a consequential operator action is refused, and doesn't run,
// when its audit record can't be written.
func TestRequireAudit_FileWriteRefusedWhenAuditIsDown(t *testing.T) {
	f := newFilesFixture(t)
	if code := f.setMode(t, f.ownerKey, "write"); code != http.StatusOK {
		t.Fatalf("turning PC files on: %d", code)
	}
	brokenAudit(t, f.s)
	target := filepath.Join(f.pc, "new.txt")
	w := f.raw(http.MethodPut, "/api/files/content?path="+q(target), f.phone, "data")
	if w.Code != http.StatusServiceUnavailable || auditReason(t, w.Body.String()) != "audit-unavailable" {
		t.Fatalf("write: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("the unrecorded write happened")
	}
	del := filepath.Join(f.pc, "keep.txt")
	_ = os.WriteFile(del, []byte("x"), 0o644)
	if w := f.raw(http.MethodDelete, "/api/files/content?path="+q(del), f.phone, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(del); err != nil {
		t.Fatal("the unrecorded delete happened")
	}
}

// Narrowing authority never waits on the audit: PC files can always be
// turned off; turning them on fails closed.
func TestRequireAudit_SwitchOffAlwaysWorksOnFailsClosed(t *testing.T) {
	f := newFilesFixture(t)
	if code := f.setMode(t, f.ownerKey, "read"); code != http.StatusOK {
		t.Fatalf("turning PC files on: %d", code)
	}
	cookie := f.atPCSession(t, f.ownerKey) // signing in is recorded too: before the audit breaks
	brokenAudit(t, f.s)
	if code := f.setMode(t, f.phone, "off"); code != http.StatusOK {
		t.Fatalf("turning PC files off with the audit down: %d", code)
	}
	w := f.atPCWith(cookie, http.MethodPut, "/api/files/access", `{"mode":"write","via":"dashboard"}`) // on: at the PC only
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "audit-unavailable") {
		t.Fatalf("turning PC files on with the audit down: %d %s", w.Code, w.Body.String())
	}
	if got := f.s.pcFiles.Get().Mode; got != "off" {
		t.Errorf("mode = %s after a refused change, want off", got)
	}
}
