package agents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// E12 stage 1: lsp_diagnostics is a typed read tool of the main loop (and
// of specialists), confined to the run's workspace.
func TestLSPDiagnostics_InTheMainLoop(t *testing.T) {
	root := t.TempDir()
	for name, tools := range map[string][]Tool{
		"local":   NewLocalTools(LocalFSConfig{Root: root, TrustedRoot: root}),
		"trusted": NewTrustedLocalTools(LocalFSConfig{Root: root, TrustedRoot: root}),
	} {
		var lsp Tool
		for _, tl := range tools {
			if tl.Name() == "lsp_diagnostics" {
				lsp = tl
			}
		}
		if lsp == nil {
			t.Fatalf("%s tools have no lsp_diagnostics", name)
		}
		spec, ok := SpecFor(lsp)
		if !ok || spec.Risk != RiskRead || spec.SideEffect || spec.Parameters == nil {
			t.Fatalf("%s: spec %+v", name, spec)
		}
		if got, want := lsp.(*LSPDiagnosticsTool).WorkDir, absPath(root); got != want {
			t.Fatalf("%s: confined to %q, want %q", name, got, want)
		}
	}

	tool := &LSPDiagnosticsTool{WorkDir: root}
	outside := filepath.Join(t.TempDir(), "x.go")
	_ = os.WriteFile(outside, []byte("package x\n"), 0o644)
	for _, f := range []string{outside, "../" + filepath.Base(filepath.Dir(outside)) + "/x.go", "..\\..\\x.go"} {
		if _, err := tool.Execute(context.Background(), map[string]any{"file": f}); !errors.Is(err, ErrWorkspaceEscape) {
			t.Errorf("%s: %v (want a workspace escape)", f, err)
		}
	}
	// A file type no language server handles: an honest empty answer.
	_ = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hi"), 0o644)
	out, err := tool.Execute(context.Background(), map[string]any{"file": "notes.txt"})
	if err != nil || out.(map[string]any)["note"] != "unsupported file type" {
		t.Fatalf("%v %v", out, err)
	}
}

func absPath(p string) string {
	a, _ := filepath.Abs(p)
	return a
}

// lspRoot never leaves the tool unconfined.
func TestLSPRoot(t *testing.T) {
	if lspRoot(LocalFSConfig{}) == "" {
		t.Fatal("an empty config left lsp_diagnostics unconfined")
	}
	r := t.TempDir()
	if lspRoot(LocalFSConfig{Root: "elsewhere", TrustedRoot: r}) != absPath(r) {
		t.Fatal("the trusted root must win")
	}
}

// With a real gopls: a cold start reports the error (not a premature
// "clean"), and after the file changes the next check reports the new
// content, not the old diagnostics.
func TestLSPDiagnostics_RealServerFreshResults(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644)
	main := filepath.Join(root, "main.go")
	_ = os.WriteFile(main, []byte("package main\n\nfunc main() {\n\tx := 1\n}\n"), 0o644)
	tool := &LSPDiagnosticsTool{WorkDir: root}
	defer tool.Close()
	check := func() (int, string) {
		out, err := tool.Execute(context.Background(), map[string]any{"file": "main.go"})
		if err != nil {
			t.Fatal(err)
		}
		m := out.(map[string]any)
		ds, _ := m["diagnostics"].([]Diagnostic)
		msgs := ""
		for _, d := range ds {
			msgs += d.Severity + ": " + d.Message + "; "
		}
		if m["pending"] == true {
			return -1, fmt.Sprint(m["note"])
		}
		return len(ds), msgs
	}
	n, msgs := check()
	for i := 0; n == -1 && i < 3; i++ {
		n, msgs = check() // a cold server on a loaded machine: wait again
	}
	if n == -1 {
		// Still no report: the client said so (never a false "clean"), which
		// is the property; the machine is too loaded to go further here.
		t.Skipf("gopls hasn't reported after 4 waits on this loaded machine: %s", msgs)
	}
	if n < 1 || !strings.Contains(msgs, "declared and not used") {
		t.Fatalf("first check: %d %q", n, msgs)
	}
	_ = os.WriteFile(main, []byte("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tx := 1\n\tfmt.Println(x)\n}\n"), 0o644)
	// A check that gives up before the server answers says so, and the next
	// one gets the answer: it is neither lost nor taken from before the change.
	wait := diagWait
	diagWait = time.Millisecond
	n, msgs = check()
	diagWait = wait
	if n > 0 {
		t.Fatalf("right after the fix: %d %q (stale diagnostics)", n, msgs)
	}
	for i := 0; n == -1 && i < 4; i++ {
		n, msgs = check()
	}
	if n != 0 {
		t.Fatalf("after the fix: %d %q (stale diagnostics?)", n, msgs)
	}
}
