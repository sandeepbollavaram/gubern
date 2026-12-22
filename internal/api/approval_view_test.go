package api

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// Approvals carry the machine they run on (R2; the phone's approval summary
// shows it). The record's own fields stay where clients read them.
func TestApprovalView_AddsMachineKeepsFields(t *testing.T) {
	s := &Server{mgmtTLS: &ManagementTLS{Listen: "127.0.0.1:9443", Fingerprint: "ab12", NotAfter: time.Now()}}
	b, err := json.Marshal(s.viewApproval(approvals.Approval{ID: "a1", Tool: "run_terminal", Command: "go test ./...", Risk: "HIGH"}))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "tool", "command", "risk", "action_hash", "status"} {
		if _, ok := got[k]; !ok {
			t.Errorf("field %q moved or vanished: %s", k, b)
		}
	}
	m, _ := got["machine"].(map[string]any)
	host, _ := os.Hostname()
	if m == nil || m["name"] != host {
		t.Fatalf("machine.name = %v, want %q: %s", m, host, b)
	}
	if tlsInfo, _ := m["tls"].(map[string]any); tlsInfo == nil || tlsInfo["fingerprint"] != "ab12" {
		t.Fatalf("machine.tls.fingerprint missing: %s", b)
	}
}
