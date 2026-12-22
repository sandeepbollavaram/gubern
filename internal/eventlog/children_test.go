package eventlog

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// R3 G-2, durable run tree: a child run is recorded under its parent with
// the parent's session and principal, listed only under the parent, and
// its status survives a restart (a child left running is interrupted).
func TestChildren_RecordedUnderTheParent(t *testing.T) {
	l, path := openLog(t, Options{})
	parent, _, _, err := l.StartRun(context.Background(), "s1", "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.StartChild("c-1", parent.ID, "devops: check the server token=abcd1234secret"); err != nil {
		t.Fatal(err)
	}
	if err := l.StartChild("c-2", parent.ID, "research: docs"); err != nil {
		t.Fatal(err)
	}
	if err := l.StartChild("c-x", "no-such-run", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("child of an unknown run: %v", err)
	}
	if err := l.FinishChild("c-1", StatusDone); err != nil {
		t.Fatal(err)
	}
	kids, err := l.Children(parent.ID)
	if err != nil || len(kids) != 2 {
		t.Fatalf("children = %+v %v", kids, err)
	}
	c1 := kids[0]
	if c1.ID != "c-1" || c1.ParentID != parent.ID || c1.SessionID != "s1" || c1.PrincipalID != "owner" || c1.Status != StatusDone || c1.EndedAt == nil {
		t.Fatalf("child 1 = %+v", c1)
	}
	if strings.Contains(c1.Title, "abcd1234secret") {
		t.Fatalf("child title not redacted: %q", c1.Title)
	}
	top, _ := l.Runs("s1", 50)
	if len(top) != 1 || top[0].ID != parent.ID {
		t.Fatalf("top-level list = %+v, want only the parent", top)
	}

	// Restart: the child still running is interrupted, and a late finish
	// can't rewrite that.
	_ = l.Close()
	l2, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l2.Close() }()
	kids, _ = l2.Children(parent.ID)
	if len(kids) != 2 || kids[1].Status != StatusInterrupted || kids[0].Status != StatusDone {
		t.Fatalf("after restart = %+v", kids)
	}
	_ = l2.FinishChild("c-2", StatusDone)
	if kids, _ = l2.Children(parent.ID); kids[1].Status != StatusInterrupted {
		t.Fatalf("late finish rewrote an interrupted child: %s", kids[1].Status)
	}
}
