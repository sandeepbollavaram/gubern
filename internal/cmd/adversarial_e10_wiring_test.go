package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/config"
)

// E10 stage 1, independent review: the server's wiring.

// With nodes off nothing is created and nothing else is touched (the runtime
// and API arguments are nil: using either would panic).
func TestE10_DisabledNodesCreateNothing(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Cluster.Name = "c"
	wireNodes(cfg, nil, nil, filepath.Join(dir, "apikeys.json"), nil, quietLogger())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("FINDING: nodes off, yet the state folder holds %v", entries)
	}
}

// Without an audit log the switch stays off (D19).
func TestE10_NodesNeedTheAuditLog(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Cluster.Name = "c"
	cfg.Nodes.Enabled = true
	wireNodes(cfg, nil, nil, filepath.Join(dir, "apikeys.json"), nil, quietLogger())
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("FINDING: nodes started without an audit log: %v", entries)
	}
}

// The grant signing key and the registry are in the protected boundary: the
// agent's file tools can neither read nor write them (D18).
func TestE10_GrantKeyIsProtectedFromAgentFileTools(t *testing.T) {
	state, ws := t.TempDir(), t.TempDir()
	keyStore := filepath.Join(state, "apikeys.json")
	for _, name := range []string{"node-grant.key", "nodes.json"} {
		if err := os.WriteFile(filepath.Join(state, name), []byte("E10-SECRET-SEED"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	agents.SetProtectedSystemPaths(pcFilesProtected(keyStore))
	t.Cleanup(func() { agents.SetProtectedSystemPaths(nil) })
	reg := agents.NewToolRegistry()
	if err := agents.RegisterLocalTools(reg, agents.LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"node-grant.key", "nodes.json"} {
		p := filepath.Join(state, name)
		for tool, params := range map[string]map[string]any{
			"read_file":   {"path": p},
			"write_file":  {"path": p, "content": "x"},
			"delete_file": {"path": p},
		} {
			tl, err := reg.Get(tool)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tl.Execute(context.Background(), params); err == nil {
				t.Errorf("FINDING: %s on %s succeeded", tool, name)
			} else {
				t.Logf("%s %s: %v", tool, name, err)
			}
		}
		if b, err := os.ReadFile(p); err != nil || string(b) != "E10-SECRET-SEED" {
			t.Errorf("FINDING: %s changed", name)
		}
	}
}
