package presence

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/presence/presencetest"
)

// Review 2026-11-15, finding 1: another program squatting [::1]:<port>
// would serve http://localhost:<port> (browsers try ::1 first). Bind holds
// both loopback addresses, and refuses to start when [::1] is taken.
func TestBindHoldsBothLoopbacksAndFailsClosedWhenSquatted(t *testing.T) {
	if probe, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skip("no IPv6 loopback on this machine")
	} else {
		_ = probe.Close()
	}
	f := newFx(t)
	// A squatter on [::1] at our port.
	sq, err := net.Listen("tcp6", "[::1]:"+strconv.Itoa(testPort))
	if err != nil {
		t.Skipf("port busy: %v", err)
	}
	if _, err := f.s.Bind("127.0.0.1:" + strconv.Itoa(testPort)); !errors.Is(err, ErrLoopbackTaken) {
		_ = sq.Close()
		t.Fatalf("started with [::1] squatted: %v", err)
	}
	_ = sq.Close()
	// Free: both addresses are ours, so nobody else can take either.
	b, err := f.s.Bind("127.0.0.1:" + strconv.Itoa(testPort))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if len(b.lns) != 2 {
		t.Fatalf("bound %d sockets", len(b.lns))
	}
	if l, err := net.Listen("tcp6", "[::1]:"+strconv.Itoa(testPort)); err == nil {
		_ = l.Close()
		t.Fatal("[::1] could still be squatted while running")
	}
}

// Finding 3: a credential revoked between verification and consumption
// doesn't authorize anything.
func TestConsumeAfterRevocationRefused(t *testing.T) {
	f, a := enrolled(t)
	b := presencetest.New(t)
	if _, err := f.enroll(b, "owner", "n1", a, false); err != nil {
		t.Fatal(err)
	}
	op := rotateOp("owner", "k0")
	info, err := f.confirm(a, op, "n2", presencetest.Bend{})
	if err != nil {
		t.Fatal(err)
	}
	// Revoke a (confirmed by b) before the rotation is consumed.
	creds := f.s.Credentials("owner")
	rop := RevokeOperation("owner", creds[0].ID, "", "lost")
	rinfo, err := f.confirm(b, rop, "n3", presencetest.Bend{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.s.Consume(rinfo.ID, "owner", "n3", rop.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Revoke(p, "owner", creds[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Consume(info.ID, "owner", "n2", op.Hash()); !errors.Is(err, ErrUnknownCredential) {
		t.Fatalf("a revoked credential's confirmation was consumed: %v", err)
	}
}

// Finding 6: invisible format characters and untrimmed control characters
// can't hide what the owner reads.
func TestOperationRefusesInvisibleText(t *testing.T) {
	for _, bad := range []string{"\nreason with a leading newline", "reason\t", "zero\u200bwidth", "word\u2060joiner", "bom\ufeff", "soft\u00adhyphen"} {
		o := rotateOp("owner", "k0")
		o.Reason = bad
		if err := o.Validate(); !errors.Is(err, ErrBadOperation) {
			t.Errorf("%q accepted", bad)
		}
		o = rotateOp("owner", "k0")
		o.Summary = strings.ReplaceAll(bad, "\n", "")
		if strings.ContainsAny(o.Summary, "\u200b\u2060\ufeff\u00ad") {
			if err := o.Validate(); !errors.Is(err, ErrBadOperation) {
				t.Errorf("summary %q accepted", o.Summary)
			}
		}
	}
}
