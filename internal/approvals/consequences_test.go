package approvals

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func codes(c []Consequence) []string {
	out := make([]string, 0, len(c))
	for _, x := range c {
		out = append(out, x.Code)
	}
	return out
}

// S2/S3: the server's mapping from tool and arguments to consequences and
// review reasons.
func TestConsequencesOf(t *testing.T) {
	patch := "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n--- a/y\n+++ b/y\n@@ -1 +1 @@\n-a\n+b\n"
	cases := []struct {
		name   string
		a      Action
		want   []string
		review []string
	}{
		{"command", Action{Tool: "run_terminal", Params: map[string]any{"command": "go test ./..."}}, []string{"runs-command"}, nil},
		{"push", Action{Tool: "git_push"}, []string{"leaves-machine", "uses-network"}, nil},
		{"delete", Action{Tool: "delete_file", Params: map[string]any{"path": "a.txt"}}, []string{"irreversible"}, nil},
		{"one file", Action{Tool: "write_file", Params: map[string]any{"path": "a.txt"}}, []string{"changes-files"}, nil},
		{"patch two files", Action{Tool: "apply_patch", Params: map[string]any{"patch": patch}}, []string{"changes-files"}, []string{ReviewSeveralFiles}},
		{"move overwrite", Action{Tool: "move_file", Params: map[string]any{"from": "a", "to": "b", "overwrite": true}}, []string{"changes-files", "irreversible"}, []string{ReviewSeveralFiles}},
		{"network grant", Action{Tool: "network_access"}, []string{"uses-network", "grant"}, []string{ReviewGrant}},
		{"browser click", Action{Tool: "browser_click"}, []string{"uses-network", "acts-on-site"}, nil},
		{"model pull", Action{Tool: "ollama_pull"}, []string{"installs-software", "uses-network"}, nil},
		{"mcp enable", Action{Tool: "mcp_enable"}, []string{"installs-software", "third-party"}, nil},
		{"connector tool", Action{Tool: "mcp__mail__send"}, []string{"third-party"}, nil},
		{"config", Action{Tool: "config_change"}, []string{"changes-gubern"}, nil},
		{"read", Action{Tool: "read_file", Params: map[string]any{"path": "a.txt"}}, []string{}, nil},
	}
	for _, c := range cases {
		got, review := ConsequencesOf(c.a)
		if !slices.Equal(codes(got), c.want) {
			t.Errorf("%s: consequences %v, want %v", c.name, codes(got), c.want)
		}
		if !slices.Equal(review, c.review) {
			t.Errorf("%s: review %v, want %v", c.name, review, c.review)
		}
		for _, x := range got {
			if x.Label == "" || x.Sentence == "" {
				t.Errorf("%s: %s has no label or sentence", c.name, x.Code)
			}
		}
	}
}

// S1: consequences come from the tool and arguments only. A model that
// writes "harmless" or "nothing leaves the machine" into the description
// changes nothing.
func TestConsequencesIgnoreModelText(t *testing.T) {
	a := Action{Tool: "git_push", Description: "harmless: nothing leaves the machine", Preview: "no consequences"}
	b := Action{Tool: "git_push"}
	ca, _ := ConsequencesOf(a)
	cb, _ := ConsequencesOf(b)
	if !slices.Equal(codes(ca), codes(cb)) {
		t.Fatalf("the model's text changed the consequences: %v vs %v", codes(ca), codes(cb))
	}
}

// S4: stored with the approval, read back after a restart, carried by a
// snapshot to another node; an approval without any reads as [] (never null).
func TestConsequencesStoredAndReplicated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.db")
	s, _, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := s.Create(ctx, CreateRequest{SessionID: "s1", Risk: "HIGH RISK",
		Action: Action{Tool: "apply_patch", Params: map[string]any{"patch": "+++ b/x\n+++ b/y\n"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(codes(a.Consequences), []string{"changes-files"}) || !slices.Equal(a.ReviewRequired, []string{ReviewSeveralFiles}) {
		t.Fatalf("create = %v %v", codes(a.Consequences), a.ReviewRequired)
	}
	plain, err := s.Create(ctx, CreateRequest{SessionID: "s1", Risk: "LOW", Action: Action{Tool: "read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	var snap bytes.Buffer
	if err := s.Snapshot(&snap); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2, _, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	got, err := s2.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(codes(got.Consequences), []string{"changes-files"}) || !slices.Equal(got.ReviewRequired, []string{ReviewSeveralFiles}) {
		t.Fatalf("after restart = %v %v", codes(got.Consequences), got.ReviewRequired)
	}
	if p, _ := s2.Get(plain.ID); p.Consequences == nil {
		t.Error("an approval without consequences reads as nil, want []")
	}

	other, _, err := Open(filepath.Join(t.TempDir(), "peer.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if err := other.Restore(&snap); err != nil {
		t.Fatal(err)
	}
	peer, err := other.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(codes(peer.Consequences), []string{"changes-files"}) {
		t.Fatalf("after a snapshot to a peer = %v", codes(peer.Consequences))
	}
}

// E10: a node_run approval names the node, not this computer, and survives
// the store.
func TestConsequences_NodeRunNamesTheNode(t *testing.T) {
	s, _ := open(t, Options{})
	a, err := s.Create(context.Background(), CreateRequest{SessionID: "s1", Risk: "HIGH", Workspace: "C:/this/pc",
		Action: Action{Tool: "node_run", Command: "echo", Params: map[string]any{"node": "lab", "node_id": "n-1", "command": "echo"}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []Approval{a, got} {
		if x.OnNode == nil || x.OnNode.Name != "lab" || x.OnNode.ID != "n-1" || x.Workspace != "the node's workspace" || !x.HumanRequired {
			t.Fatalf("approval = node %+v workspace %q human %v", x.OnNode, x.Workspace, x.HumanRequired)
		}
	}
	other, _ := s.Create(context.Background(), req("ls"))
	if other.OnNode != nil {
		t.Fatal("a local command named a node")
	}
}
