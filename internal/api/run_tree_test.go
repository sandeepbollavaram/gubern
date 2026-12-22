package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
)

// The run tree comes only from stored records: nested and parallel child
// runs, each with figures from its own events; a child's timeline is the
// root's log filtered to it; another person can't read it.
func TestRunTree(t *testing.T) {
	f, _, _ := autonomyFixture(t)
	el, err := eventlog.Open(filepath.Join(t.TempDir(), "events.db"), eventlog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = el.Close() })
	f.s.SetEventLog(el)
	ownerID, key := f.principal(t, authz.Person, "operator")
	_, other := f.principal(t, authz.Person, "operator")
	f.do(http.MethodPost, "/api/agents/submit", key, `{"message":"hi","session_id":"tree-1"}`) // claims the chat

	root, _, _, err := el.StartRun(context.Background(), "tree-1", ownerID, "")
	if err != nil {
		t.Fatal(err)
	}
	ev := func(e agentevents.Event) { _, _ = el.Append(root.ID, e) }
	ev(agentevents.Event{Type: agentevents.ModelTurnFinished, Tokens: 100})
	for _, c := range [][2]string{{"c-1", root.ID}, {"c-2", root.ID}, {"c-3", "c-1"}} {
		if err := el.StartChild(c[0], c[1], "task "+c[0]); err != nil {
			t.Fatal(err)
		}
	}
	ev(agentevents.Event{Type: agentevents.ModelTurnFinished, Tokens: 40, ChildRunID: "c-1", ParentRunID: root.ID})
	ev(agentevents.Event{Type: agentevents.ToolStart, ChildRunID: "c-1", ParentRunID: root.ID})
	ev(agentevents.Event{Type: agentevents.ApprovalRequired, ChildRunID: "c-3", ParentRunID: "c-1"})
	ev(agentevents.Event{Type: agentevents.ModelTurnFinished, Tokens: 7, ChildRunID: "c-2", ParentRunID: root.ID})
	_ = el.FinishChild("c-2", eventlog.StatusDone)

	rec := f.do(http.MethodGet, "/api/runs/"+root.ID+"/tree", key, "")
	var out struct {
		Tree runNode `json:"tree"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out.Tree.Tokens != 100 || len(out.Tree.Children) != 2 {
		t.Fatalf("tree = %d %+v", rec.Code, out.Tree)
	}
	c1 := out.Tree.Children[0]
	if c1.ID != "c-1" || c1.Tokens != 40 || c1.Steps != 1 || len(c1.Children) != 1 || c1.Children[0].ID != "c-3" || c1.Children[0].Approvals != 1 {
		t.Fatalf("c-1 = %+v", c1)
	}
	if c2 := out.Tree.Children[1]; c2.Status != eventlog.StatusDone || c2.Tokens != 7 {
		t.Fatalf("c-2 = %+v", c2)
	}
	// A grandchild's own timeline.
	rec = f.do(http.MethodGet, "/api/runs/c-3/events", key, "")
	var tl struct {
		Events []agentevents.Event `json:"events"`
		RootID string              `json:"root_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tl)
	if rec.Code != http.StatusOK || tl.RootID != root.ID || len(tl.Events) != 1 || tl.Events[0].Type != agentevents.ApprovalRequired {
		t.Fatalf("c-3 timeline = %d %+v", rec.Code, tl)
	}
	// The top-level list never shows children on their own.
	rec = f.do(http.MethodGet, "/api/runs?session_id=tree-1", key, "")
	var list struct {
		Runs []eventlog.Run `json:"runs"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	for _, r := range list.Runs {
		if r.ParentID != "" {
			t.Fatalf("a child run listed at the top level: %+v", r)
		}
	}
	// Someone else's tree.
	if rec := f.do(http.MethodGet, "/api/runs/"+root.ID+"/tree", other, ""); rec.Code == http.StatusOK {
		t.Fatal("another person read the tree")
	}
}
