package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// The E10 review's E10-1 was a core weakness: other routes record request
// text too. The DevOps command route puts the server's name, up to the 1 MiB
// request limit, into the record (an operator holds devops:run). The log must
// stay one a server start can open and verify, with the request recorded.
func TestAuditBounds_HugeServerName(t *testing.T) {
	f := newAuthzFixture(t)
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(path, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetAuditLog(al)
	e3r2Autonomy(t, f)
	f.s.SetDevOpsProvider(func() []DevOpsServer { return nil },
		func(context.Context, string, string) (string, error) { return "", errors.New("no such server") })
	_, operator := f.principal(t, authz.Person, "operator")
	// The route needs L2; the operator raises their own level.
	if rec := f.do(http.MethodPut, "/api/autonomy", operator, `{"scope":"person","level":"L2"}`); rec.Code != http.StatusOK {
		t.Fatalf("raise level = %d %s", rec.Code, rec.Body)
	}
	body := `{"server":"` + strings.Repeat("<", 600_000) + `","command":"uptime"}`
	rec := f.do(http.MethodPost, "/api/devops/command", operator, body)
	t.Logf("command = %d (request %d bytes)", rec.Code, len(body))
	if err := al.Verify(); err != nil {
		t.Fatalf("verify: %v", err)
	}
	again, err := audit.NewLog(path, []byte("k"))
	if err != nil {
		t.Fatalf("a server start couldn't open the log: %v", err)
	}
	if err := again.Verify(); err != nil {
		t.Fatalf("verify after reopening: %v", err)
	}
	entries, err := al.Query(audit.QueryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		found = found || e.Action == "devops.command.intent"
	}
	if !found {
		t.Fatalf("the intent wasn't recorded (%d entries)", len(entries))
	}
}
