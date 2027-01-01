package approvals

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// R3 G-18: an approval that only a person may decide is refused to the
// automatic channel at the one place every decision passes, whatever the
// authorizer allows (allowAll here).
func TestHumanRequired_AutomaticChannelRefused(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	esc, err := s.Create(ctx, CreateRequest{SessionID: "s", HumanRequired: true, Action: Action{Tool: "write_file", Description: "after web content"}})
	if err != nil {
		t.Fatal(err)
	}
	if !esc.HumanRequired {
		t.Fatal("created approval lost human_required")
	}
	for _, approve := range []bool{true, false} {
		_, err := s.Decide(ctx, esc.ID, Decision{Approve: approve, Decider: Decider{PrincipalID: "owner", Channel: AutomaticChannel}})
		if !errors.Is(err, ErrHumanRequired) || !errors.Is(err, ErrForbidden) {
			t.Fatalf("approve=%v by auto: err = %v", approve, err)
		}
	}
	if a, _ := s.Get(esc.ID); a.Status != Pending {
		t.Fatalf("status after automatic attempts = %s", a.Status)
	}
	// A person decides it normally.
	a, err := s.Decide(ctx, esc.ID, Decision{Approve: true, ActionHash: esc.ActionHash, Decider: Decider{PrincipalID: "owner", Channel: "dashboard"}})
	if err != nil || a.Status != Approved {
		t.Fatalf("person's decision: %v %s", err, a.Status)
	}

	// An ordinary approval is unaffected: the automatic channel may decide it.
	plain, _ := s.Create(ctx, CreateRequest{SessionID: "s", Action: Action{Tool: "write_file"}})
	if a, err := s.Decide(ctx, plain.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "owner", Channel: AutomaticChannel}}); err != nil || a.Status != Approved {
		t.Fatalf("plain approval by auto: %v %s", err, a.Status)
	}
}

// The flag is stored: it holds after a restart (and is replicated, being
// part of the record).
func TestHumanRequired_Persists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.db")
	s, _, err := Open(path, Options{Authorizer: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Create(context.Background(), CreateRequest{SessionID: "s", HumanRequired: true, Action: Action{Tool: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	// Reopening cancels what the previous process left pending; the record
	// keeps its flag.
	s2, _, err := Open(path, Options{Authorizer: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	got, err := s2.Get(a.ID)
	if err != nil || !got.HumanRequired {
		t.Fatalf("after reopen: %+v %v", got, err)
	}
	list, _ := s2.List(Filter{})
	if len(list) != 1 || !list[0].HumanRequired {
		t.Fatalf("listed after reopen: %+v", list)
	}
}
