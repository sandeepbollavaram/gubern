package cmd

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/devops"
)

// The typed DevOps adapter never runs a server-changing operation without the
// decision point's approval, and never falls back to another approval route.
func TestDevOpsOps_ChangesNeedTheDecisionPointsApproval(t *testing.T) {
	d := devopsOps{agent: devops.NewDevOpsAgent(nil, nil, func(string) bool { return true })}
	for op := range devopsMutating {
		_, err := d.DevOps(context.Background(), agents.DevOpsCall{Op: op, Args: map[string]string{
			"service": "nginx", "package": "curl", "domain": "example.com", "upstream": "http://localhost:3000",
			"email": "a@example.com", "command": "uptime",
		}})
		if !errors.Is(err, errDevOpsNotApproved) {
			t.Errorf("%s without approval: err = %v, want errDevOpsNotApproved", op, err)
		}
	}
	// Approved (and reads) reach the agent; with no server connected that
	// is ErrNoServer rather than a refusal.
	if _, err := d.DevOps(context.Background(), agents.DevOpsCall{Op: "devops_run_command", Args: map[string]string{"command": "uptime"}, Approved: true}); !errors.Is(err, devops.ErrNoServer) {
		t.Errorf("approved: err = %v, want ErrNoServer", err)
	}
	if _, err := d.DevOps(context.Background(), agents.DevOpsCall{Op: "devops_system_info"}); !errors.Is(err, devops.ErrNoServer) {
		t.Errorf("read: err = %v, want ErrNoServer", err)
	}
	if _, err := d.DevOps(context.Background(), agents.DevOpsCall{Op: "devops_format_disk", Approved: true}); err == nil {
		t.Error("unknown operation accepted")
	}
}

func TestDevOpsOps_EveryToolIsHandled(t *testing.T) {
	d := devopsOps{agent: devops.NewDevOpsAgent(nil, nil, nil)}
	for _, tl := range agents.NewDevOpsTools(d) {
		_, err := d.DevOps(context.Background(), agents.DevOpsCall{Op: tl.Name(), Approved: true, Args: map[string]string{}})
		if err != nil && !errors.Is(err, devops.ErrNoServer) {
			t.Errorf("%s: not handled by the adapter: %v", tl.Name(), err)
		}
		if mut := devopsMutating[tl.Name()]; mut != tl.(interface{ SideEffecting() bool }).SideEffecting() {
			t.Errorf("%s: adapter and tool disagree on whether it changes the server", tl.Name())
		}
	}
}

func TestLogLines(t *testing.T) {
	for in, want := range map[string]int{"": 100, "abc": 100, "0": 100, "-5": 100, "20": 20, "5000": 1000} {
		if got := logLines(in); got != want {
			t.Errorf("logLines(%q) = %d, want %d", in, got, want)
		}
	}
}

// Decision D18: the protected system files are the active config (absolute)
// and the running executable with its update rollback copy.
func TestProtectedSystemFiles(t *testing.T) {
	got := protectedSystemFiles("custom.cue")
	if len(got) != 6 {
		t.Fatalf("got %v, want config, config.bak, executable and its .bak, .old and .new", got)
	}
	if got[4] != got[2]+".old" || got[5] != got[2]+".new" {
		t.Errorf("update copies = %q %q (Windows .old restore path, staged .new)", got[4], got[5])
	}
	if !filepath.IsAbs(got[0]) || filepath.Base(got[0]) != "custom.cue" || got[1] != got[0]+".bak" {
		t.Errorf("config entries = %q, %q", got[0], got[1])
	}
	if got[3] != got[2]+".bak" {
		t.Errorf("rollback copy = %q, want %q", got[3], got[2]+".bak")
	}
	// No --config: the default config file is still protected, and so is
	// the other name the loader may pick in that folder, with its .bak
	// (third E3 review, R3-2: the old count of 6 left it writable).
	if def := protectedSystemFiles(""); len(def) != 8 || filepath.Base(def[0]) == "" {
		t.Errorf("default config: got %v", def)
	}
}
