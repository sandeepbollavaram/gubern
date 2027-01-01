package api

import (
	"context"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/nodes"
)

// E10 stage 1, independent review: an enrolment that fails part way leaves no
// credential a caller could use. Two codes can be made for one name; the
// second enrolment fails at the registry, after its principal and key exist.
func TestE10_FailedEnrolmentLeavesNoUsableCredential(t *testing.T) {
	r := newNodeRig(t)
	first, second := r.code(t, "lab"), r.code(t, "lab")
	if _, err := nodes.Enroll(context.Background(), r.ts.URL, "", first); err != nil {
		t.Fatal(err)
	}
	if _, err := nodes.Enroll(context.Background(), r.ts.URL, "", second); err == nil {
		t.Fatal("FINDING: two nodes enrolled under one name")
	}
	if n := len(r.hub.List()); n != 1 {
		t.Fatalf("FINDING: %d nodes", n)
	}
	keep := r.hub.List()[0].PrincipalID
	list, err := r.f.st.Principals()
	if err != nil {
		t.Fatal(err)
	}
	orphans := 0
	for _, p := range list {
		sub, err := r.f.st.Subject(p.ID)
		if err != nil {
			t.Fatal(err)
		}
		node := false
		for _, g := range sub.Grants {
			node = node || g.Scope == authz.NodesConnect
		}
		if !node || p.ID == keep {
			continue
		}
		orphans++
		if sub.Active {
			t.Errorf("FINDING: the failed enrolment left principal %s active with nodes:connect", p.ID)
		}
		for _, k := range r.f.keys.All() {
			if k.UserID == p.ID {
				if _, live := r.f.keys.Lookup(k.ID); live {
					t.Errorf("FINDING: the failed enrolment left key %s usable", k.ID)
				}
			}
		}
	}
	if orphans != 1 {
		t.Fatalf("expected the one failed principal, found %d", orphans)
	}
}
