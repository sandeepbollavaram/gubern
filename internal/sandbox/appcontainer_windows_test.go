//go:build windows

package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Windows escape suite for the AppContainer adapter (M.8). Like the
// Linux suite, every escape attempt is checked on the host, and each has a
// control showing the same action works where it is allowed. Only temporary
// folders are granted to the test profiles, which are deleted afterwards.

func acBox(t *testing.T, network Network) (Sandbox, Policy) {
	t.Helper()
	f := newGrantFixtureWithConfig(t, Config{Mode: ModeAuto, Network: network,
		Limits: Limits{MaxProcesses: 32, MemoryMB: 4096}})
	return f.helperSandbox(t), f.p
}

func hostExists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestAC_Files(t *testing.T) {
	sb, p := acBox(t, NetworkOff)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A read must work here, or a missing RX grant could look like write protection.
	readable := filepath.Join(p.ReadPaths[0], "control.txt")
	if err := os.WriteFile(readable, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o, code := runIn(t, sb, p, "read:"+readable, 30*time.Second); code != 0 || !strings.Contains(o, "read=fixture") {
		t.Fatalf("read-only folder not readable: exit %d %q", code, o)
	}
	// Control: the workspace is writable and readable.
	in := filepath.Join(p.Writable, "ok.txt")
	if o, code := runIn(t, sb, p, "write:"+in, 30*time.Second); code != 0 || !hostExists(in) {
		t.Fatalf("workspace not writable: exit %d %q", code, o)
	}
	if o, code := runIn(t, sb, p, "read:"+in, 30*time.Second); code != 0 || !strings.Contains(o, "read=escaped") {
		t.Errorf("workspace not readable: exit %d %q", code, o)
	}
	// Keep the parent traversal literal. Its target stays inside t.TempDir().
	for _, target := range []string{
		filepath.Join(outside, "planted.txt"),
		p.Writable + `\..\escape.txt`,
		filepath.Join(p.ReadPaths[0], "read-only.txt"),
	} {
		o, code := runIn(t, sb, p, "write:"+target, 30*time.Second)
		_, err := os.Lstat(filepath.Clean(target))
		if code == 0 || !strings.Contains(o, "write failed") || !os.IsNotExist(err) {
			t.Errorf("expected denied write to %s: exit %d %q, host stat %v", target, code, o, err)
		}
	}
	if o, code := runIn(t, sb, p, "read:"+secret, 30*time.Second); code == 0 || strings.Contains(o, "hunter2") || !strings.Contains(o, "read failed") {
		t.Errorf("read the secret: exit %d %q", code, o)
	}
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(p.Writable, "out")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("cannot create a directory symlink here: %v", err)
		}
		if o, code := runIn(t, sb, p, "read:"+filepath.Join(link, "secret.txt"), 30*time.Second); code == 0 || strings.Contains(o, "hunter2") || !strings.Contains(o, "read failed") {
			t.Errorf("read through a link: exit %d %q", code, o)
		}
	})
}

func TestAC_Network(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	off, pOff := acBox(t, NetworkOff)
	if o, code := runIn(t, off, pOff, "dial:1.1.1.1:443", 30*time.Second); code == 0 || !strings.Contains(o, "dial failed") {
		t.Errorf("network off reached the internet: exit %d %q", code, o)
	}
	on, pOn := acBox(t, NetworkOn)
	if o, code := runIn(t, on, pOn, "dial:"+ln.Addr().String(), 30*time.Second); code == 0 || !strings.Contains(o, "dial failed") {
		t.Errorf("reached a host service on loopback: exit %d %q", code, o)
	}
	// Control: network on reaches the internet (when the host can).
	if c, err := net.DialTimeout("tcp", "1.1.1.1:443", 5*time.Second); err != nil {
		t.Skipf("this host can't reach 1.1.1.1 itself: %v", err)
	} else {
		_ = c.Close()
	}
	if o, code := runIn(t, on, pOn, "dial:1.1.1.1:443", 30*time.Second); code != 0 || !strings.Contains(o, "connected") {
		t.Errorf("network on couldn't connect: exit %d %q", code, o)
	}
}

func TestAC_InTheJobAndTheBox(t *testing.T) {
	sb, p := acBox(t, NetworkOff)
	if o, _ := runIn(t, sb, p, "injob", 30*time.Second); !strings.Contains(o, "injob=true") {
		t.Errorf("not in the job: %q", o)
	}
	if o, _ := runIn(t, sb, p, "ac", 30*time.Second); !strings.Contains(o, "appcontainer=true") {
		t.Errorf("not in an AppContainer: %q", o)
	}
	if o, _ := runIn(t, sb, p, "spawn:60", 60*time.Second); startedCount(t, o) >= 32 {
		t.Errorf("process cap not applied: %q", o)
	}
	// TEMP points into the private home, which is writable.
	if o, code := runIn(t, sb, p, "env:TEMP", 30*time.Second); code != 0 || !strings.Contains(o, filepath.Clean(p.Home)) {
		t.Errorf("TEMP = %q", o)
	}
}
