package nodes

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// openToOthers lets another group read path, the way an inherited folder
// permission would.
func openToOthers(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// BUILTIN\Users, by SID so the test works in any language.
		if out, err := exec.Command("icacls", path, "/grant", "*S-1-5-32-545:(R)").CombinedOutput(); err != nil {
			t.Fatalf("icacls: %v %s", err, out)
		}
		return
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// E10-3: a node starts only with private state, and the control plane only
// with a private grant key.
func TestPrivateFiles_RefusedWhenOpenToOthers(t *testing.T) {
	for _, which := range []string{"folder", "node.json", "ledger"} {
		state, ws := t.TempDir(), t.TempDir()
		if err := SaveState(state, State{Server: "http://127.0.0.1:1", Cluster: "c", NodeID: "n-1", Key: "k", GrantKey: hexKey(make([]byte, 32))}); err != nil {
			t.Fatal(err)
		}
		opts := AgentOptions{StateDir: state, Workspace: ws, Box: fakeBox{}, Info: sandbox.Info{Level: sandbox.LevelIsolated}}
		a, err := NewAgent(opts)
		if err != nil {
			t.Fatalf("%s control: %v", which, err)
		}
		_ = a.ledger.Close()
		path := state
		if which != "folder" {
			path = filepath.Join(state, which)
		}
		openToOthers(t, path)
		if a, err := NewAgent(opts); !errors.Is(err, ErrExposed) {
			if err == nil {
				_ = a.ledger.Close()
			}
			t.Errorf("%s open to others: %v", which, err)
		}
	}

	dir := t.TempDir()
	if _, err := Open(dir, "c", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "c", nil); err != nil {
		t.Fatalf("control: %v", err)
	}
	openToOthers(t, filepath.Join(dir, keyFile))
	if _, err := Open(dir, "c", nil); !errors.Is(err, ErrExposed) {
		t.Errorf("an exposed grant key: %v", err)
	}
}

// A state folder that already holds something is never taken over: its
// permissions would be replaced.
func TestPrepareStateDir_OnlyNewOrEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mine.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareStateDir(dir); err == nil {
		t.Fatal("a folder with files in it was taken")
	}
	if err := PrepareStateDir(filepath.Join(dir, "new")); err != nil {
		t.Fatal(err)
	}
}

// E10-1: only a late result for a call this node really had is worth a
// record, and only once.
func TestHub_LateResultOnce(t *testing.T) {
	h := testHub(t, nil)
	online(h)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := h.Dispatch(ctx, "n-1", Call{Command: "echo"}); done <- err }()
	m := h.Poll(context.Background(), "n-1", 2*time.Second)
	if m.Grant == nil {
		t.Fatalf("poll: %+v", m)
	}
	g, err := Verify(h.PublicKey(), *m.Grant, "c", "n-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("dispatch: %v", err)
	}
	ok := Result{Status: "done"}
	if err := h.Complete("n-1", "madeup", ok); !errors.Is(err, ErrBadCall) {
		t.Errorf("an id never issued: %v", err)
	}
	if err := h.Complete("n-1", g.ID, ok); !errors.Is(err, ErrNoCall) {
		t.Errorf("the late result: %v", err)
	}
	if err := h.Complete("n-1", g.ID, ok); !errors.Is(err, ErrBadCall) {
		t.Errorf("the late result again: %v", err)
	}
}

// The node bounds a grant itself, whatever signed it.
func TestGrant_Limits(t *testing.T) {
	h := testHub(t, nil)
	for name, c := range map[string]Call{
		"no command": {TimeoutSeconds: 5}, "no limit": {Command: "echo"},
		"too long a limit": {Command: "echo", TimeoutSeconds: maxTimeout + 1},
	} {
		now := time.Now()
		sg, err := Sign(h.key, Grant{Version: ProtocolVersion, Cluster: "c", ID: "x", Node: "n-1", CallHash: c.Hash(), Call: c,
			IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Minute).UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Verify(h.PublicKey(), sg, "c", "n-1", now); !errors.Is(err, ErrLimits) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
