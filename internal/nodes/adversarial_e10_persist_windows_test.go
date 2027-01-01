//go:build windows

package nodes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// E10 independent review: what a node command can leave behind, and who can
// read what the node keeps.

// A command leaves nothing that runs later outside it: no scheduled task, no
// per-user autostart entry. The probes go through a script so their quotes
// reach the programs. Whatever a probe managed to create is removed here.
func TestE10_NoScheduledTaskOrAutostart(t *testing.T) {
	const task, value = "gubern-e10-review-probe", "GubernE10ReviewProbe"
	const run = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	taskThere := func() bool { return exec.Command("schtasks", "/query", "/tn", task).Run() == nil }
	valueThere := func() bool { return exec.Command("reg", "query", run, "/v", value).Run() == nil }
	if taskThere() || valueThere() {
		t.Skip("a probe name already exists on this machine; not touching it")
	}
	_, ws := e10Dirs(t)
	box := e10Box(t)
	script := "@echo off\r\n" +
		"echo probe-script-ran\r\n" +
		"schtasks /create /tn " + task + " /tr \"cmd /c exit\" /sc once /st 23:59 /f\r\n" +
		"echo schtasks-exit=%errorlevel%\r\n" +
		"reg add " + run + " /v " + value + " /t REG_SZ /d exit /f\r\n" +
		"echo reg-exit=%errorlevel%\r\n"
	if err := os.WriteFile(filepath.Join(ws, "probe.cmd"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	// .\ since the E10-8 fix: a bare name isn't looked up in the folder.
	out, exit, err := e10Run(t, box, ws, `.\probe.cmd`)
	t.Logf("exit=%d err=%v out=%q", exit, err, out)
	if !strings.Contains(out, "probe-script-ran") || !strings.Contains(out, "reg-exit=") {
		t.Fatalf("the probe script didn't run to its end: %q", out)
	}
	if taskThere() {
		_ = exec.Command("schtasks", "/delete", "/tn", task, "/f").Run()
		t.Error("FINDING: a sandboxed node command created a scheduled task (removed by this test)")
	}
	if valueThere() {
		_ = exec.Command("reg", "delete", run, "/v", value, "/f").Run()
		t.Error("FINDING: a sandboxed node command created an autostart entry (removed by this test)")
	}
}

// The node's own unsandboxed grant on .gubern-home would carry the sandbox's
// rights onto anything linked in there: a command can't hard link the node's
// key into its workspace.
func TestE10_NoHardLinkToTheNodeKey(t *testing.T) {
	state, ws := e10Dirs(t)
	box := e10Box(t)
	key := filepath.Join(state, "node.json")
	// Positive control: a hard link between two workspace files works.
	out, _, _ := e10Run(t, box, ws, `echo x> own.txt & mklink /H own-link.txt own.txt`)
	t.Logf("control: %q", out)
	if _, err := os.Stat(filepath.Join(ws, "own-link.txt")); err != nil {
		t.Logf("note: hard links don't work in the sandbox at all: %v", err)
	}
	out, _, _ = e10Run(t, box, ws, `mklink /H .gubern-home\k.json `+key+` & mklink /H k2.json `+key+` & fsutil hardlink create k3.json `+key)
	t.Logf("link: %q", out)
	again := e10Box(t)
	out, _, _ = e10Run(t, again, ws, `type .gubern-home\k.json & type k2.json & type k3.json`)
	if strings.Contains(out, "E10-NODE-SECRET") {
		t.Fatalf("FINDING: a command linked the node's key into its workspace and read it: %q", out)
	}
	for _, p := range []string{`.gubern-home\k.json`, "k2.json", "k3.json"} {
		if _, err := os.Lstat(filepath.Join(ws, p)); err == nil {
			t.Errorf("FINDING: a sandboxed command made a hard link to the node's key: %s", p)
		}
	}
}

// Why the node refuses a workspace that holds its own program (E10-2; the
// refusal is TestE10_NodeExecutableMustNotBeInTheWorkspace): a command can
// replace a program that is running there, so the next start would run the
// command's file outside any sandbox. Updated with the fix: the sandbox
// itself can't prevent this (the workspace is writable by design), so this
// test now records the behaviour instead of failing on it.
func TestE10_CommandCannotReplaceARunningProgramInTheWorkspace(t *testing.T) {
	_, ws := e10Dirs(t)
	box := e10Box(t)
	// A stand-in for the node's executable: a copy of a system program,
	// started by this test, unsandboxed.
	data, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"))
	if err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(ws, "gubern-standin.exe")
	if err := os.WriteFile(prog, data, 0o700); err != nil {
		t.Fatal(err)
	}
	// It waits for input, which is held open until the test ends. (The review
	// kept it running with ping, which once ended early under a full test run.)
	running := exec.Command(prog, "/c", "pause")
	input, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- running.Wait() }()
	defer func() { _ = input.Close(); <-done }()
	time.Sleep(500 * time.Millisecond)
	select {
	case err := <-done:
		done <- err
		t.Fatalf("the stand-in didn't stay running: %v", err)
	default:
	}
	out, exit, err := e10Run(t, box, ws, `ren gubern-standin.exe gubern-standin.old & echo E10-REPLACED> gubern-standin.exe`)
	t.Logf("exit=%d err=%v out=%q", exit, err, out)
	now, rerr := os.ReadFile(prog)
	if rerr == nil && strings.Contains(string(now), "E10-REPLACED") {
		t.Log("as expected: a command replaced a running program inside the workspace; NewAgent refuses such a workspace")
	}
}
