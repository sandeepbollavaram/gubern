//go:build windows

package nodes

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// E10 independent review: SaveState says the node's state is "readable by its
// user only". On Windows a 0600 mode sets no access list; the files take the
// folder's. The folder here is a new one the node creates itself, on this
// machine's data drive.
func TestE10_NodeKeyReadableByItsUserOnly(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if err := SaveState(state, State{Server: "http://127.0.0.1:1", Cluster: "c", NodeID: "n-1", Name: "lab", Key: "k", GrantKey: "00"}); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLedger(filepath.Join(state, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var open []string
	for _, f := range []string{"node.json", "ledger"} {
		out, err := exec.Command("icacls", filepath.Join(state, f)).CombinedOutput()
		if err != nil {
			t.Fatalf("icacls: %v %s", err, out)
		}
		t.Logf("%s", out)
		for _, line := range strings.Split(string(out), "\n") {
			for _, who := range []string{`Authenticated Users:`, `BUILTIN\Users:`, `Everyone:`} {
				if strings.Contains(line, who) {
					if i := strings.Index(line, who); i >= 0 {
						open = append(open, f+" "+strings.TrimSpace(line[i:]))
					}
				}
			}
		}
	}
	if len(open) > 0 {
		t.Fatalf("FINDING: other local users have access to the node's key, pinned control-plane key and ledger: %v", open)
	}
}
