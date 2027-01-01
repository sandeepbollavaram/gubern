//go:build windows

package sandbox

import (
	"os"
	"strings"
	"testing"
)

// Execution nodes leave Home unset and supply their own grant log. Check
// the actual workspace SID and its operator record before fixture cleanup.
func TestE10_NodeSandboxGrantsAreRecorded(t *testing.T) {
	f := newGrantFixtureWithConfig(t, Config{Mode: ModeRequired, Network: NetworkOff, Limits: DefaultLimits})
	f.p.Limits = DefaultLimits
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	if _, count := grantACL(t, f.p.Writable, f.sid); count == 0 {
		t.Fatal("workspace ACL has no grant for the test profile")
	}
	logged, err := os.ReadFile(f.box.grantLog)
	if err != nil {
		t.Fatal(err)
	}
	want := f.sid.String() + "\tM\t" + f.p.Writable + "\n"
	if !strings.Contains(string(logged), want) {
		t.Fatalf("missing workspace grant %q in %q", want, logged)
	}
}
