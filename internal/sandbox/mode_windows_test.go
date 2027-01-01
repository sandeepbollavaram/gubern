//go:build windows

package sandbox

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsJobModes(t *testing.T) {
	for _, mode := range []Mode{"", ModeAuto, ModeRequired} {
		box, info, err := New(Config{Mode: mode})
		if err != nil || box == nil || info.Adapter != "job-object" || info.Level != LevelContained {
			t.Fatalf("mode %q: got %+v, %v", mode, info, err)
		}
	}
	box, _, err := New(Config{Mode: ModeIsolated, Windows: "job"})
	if box != nil || err == nil || !strings.Contains(err.Error(), "contained") ||
		!strings.Contains(err.Error(), `windows: "appcontainer"`) {
		t.Fatalf("isolated with job: got %v, %v", box, err)
	}
}

func TestIsolatedAppContainer(t *testing.T) {
	// The grant journal in a temp folder, never the account's real cache.
	cfg := Config{Mode: ModeAuto, Windows: "appcontainer", GrantLog: filepath.Join(t.TempDir(), "appcontainer-grants.log")}
	available, info, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireSandbox(t, available != nil, info.Reason)
	cfg.Mode = ModeIsolated
	box, info, err := New(cfg)
	if err != nil || box == nil || info.Adapter != "appcontainer" || info.Level != LevelIsolated || info.Mode != ModeIsolated {
		t.Fatalf("isolated with AppContainer: got %+v, %v", info, err)
	}
}
