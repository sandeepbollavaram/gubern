package agents

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// E12 stage 2, S1: only the Go server starts unless the owner names others,
// and the refusal happens before anything runs, whatever the caller.
func TestLSPSafety_OnlyRestrictedServersByDefault(t *testing.T) {
	t.Cleanup(func() { AllowLSPProjectCode(nil) })
	dir := t.TempDir()
	for _, f := range []string{"a.rs", "a.py", "a.ts", "a.js"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tool := &LSPDiagnosticsTool{WorkDir: dir}
	defer tool.Close()
	for file, lang := range map[string]string{"a.rs": "rust", "a.py": "python", "a.ts": "typescript", "a.js": "typescript"} {
		for name, run := range map[string]func() (any, error){
			"diagnostics": func() (any, error) { return tool.Execute(t.Context(), map[string]any{"file": file}) },
			"navigate": func() (any, error) {
				return tool.Navigate(map[string]any{"file": file, "line": 1, "col": 1, "what": "hover"})
			},
		} {
			out, err := run()
			if err != nil {
				t.Fatalf("%s %s: %v", name, file, err)
			}
			note, _ := out.(map[string]any)["note"].(string)
			if !strings.Contains(note, "agents.lsp.project_code") || !strings.Contains(note, lang) {
				t.Errorf("%s %s: note %q", name, file, note)
			}
		}
		// A server command that would prove it started: it isn't reached.
		c, err := NewLSPClient(LSPConfig{Language: lang, ServerCmd: []string{os.Args[0]}})
		if c != nil || !errors.Is(err, ErrLSPProjectCode) {
			t.Errorf("%s: NewLSPClient = %v, %v", lang, c, err)
		}
	}
	tool.mu.Lock()
	n := len(tool.clients)
	tool.mu.Unlock()
	if n != 0 {
		t.Errorf("%d servers were tried", n)
	}
	AllowLSPProjectCode([]string{"python"})
	if !lspMayStart("python") || lspMayStart("rust") || !lspMayStart("go") {
		t.Error("the owner's list isn't what decides")
	}
}

// S2, S3: no server secrets; Go can't download, edit modules or run cgo.
func TestLSPSafety_Environment(t *testing.T) {
	t.Setenv("GUBERN_ANTHROPIC_KEY", "sk-secret")
	t.Setenv("OPENAI_API_KEY", "sk-other")
	t.Setenv("GOFLAGS", "-toolexec=evil")
	t.Setenv("GOPROXY", "https://proxy.example")
	for _, lang := range []string{"go", "python"} {
		env := lspEnv(lang)
		joined := strings.Join(env, "\n")
		if strings.Contains(joined, "sk-secret") || strings.Contains(joined, "sk-other") {
			t.Errorf("%s: a secret reached the language server", lang)
		}
	}
	// What the process actually sees: the last entry for a name.
	cmd := exec.Command("go", "env", "GOTOOLCHAIN", "GOPROXY", "GOFLAGS", "CGO_ENABLED")
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	cmd.Env = lspEnv("go")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r", "")), "\n")
	want := []string{"local", "off", "-mod=readonly -buildvcs=false", "0"}
	if !slices.Equal(got, want) {
		t.Errorf("go env = %q, want %q", got, want)
	}
}

// N1, N2 with the real server: definition, references and hover inside the
// workspace; a definition outside it is counted, not shown.
func TestLSPNavigate_RealServer(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/m\n\ngo 1.22\n")
	write("a.go", "package m\n\nimport \"strings\"\n\n// Greet says hello.\nfunc Greet(n string) string { return strings.ToUpper(n) }\n")
	write("b.go", "package m\n\nvar X = Greet(\"x\")\n")
	tool := &LSPDiagnosticsTool{WorkDir: dir}
	defer tool.Close()
	if _, err := tool.Execute(t.Context(), map[string]any{"file": "b.go"}); err != nil {
		t.Fatal(err)
	}
	nav := func(file, what string, line, col int) map[string]any {
		t.Helper()
		out, err := tool.Navigate(map[string]any{"file": file, "line": line, "col": col, "what": what})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return out
	}
	def := nav("b.go", "definition", 3, 10)
	if locs := def["locations"].([]Location); len(locs) != 1 || locs[0].File != "a.go" || locs[0].Line != 6 {
		t.Errorf("definition = %+v", def)
	}
	refs := nav("a.go", "references", 6, 7)
	if locs := refs["locations"].([]Location); len(locs) != 2 {
		t.Errorf("references = %+v", refs)
	}
	if h, _ := nav("b.go", "hover", 3, 10)["hover"].(string); !strings.Contains(h, "Greet says hello") {
		t.Errorf("hover = %q", h)
	}
	// strings.ToUpper is defined in the standard library: outside.
	std := nav("a.go", "definition", 6, 46)
	if locs := std["locations"].([]Location); len(locs) != 0 || std["hidden"] != 1 {
		t.Errorf("a definition outside the workspace = %+v", std)
	}
	if _, err := tool.Navigate(map[string]any{"file": "../x.go", "line": 1, "col": 1, "what": "hover"}); !errors.Is(err, ErrWorkspaceEscape) {
		t.Errorf("a file outside the workspace: %v", err)
	}
	for _, bad := range []map[string]any{{"file": "a.go", "line": 0, "col": 1, "what": "hover"}, {"file": "a.go", "line": 1, "col": 1, "what": "rename"}} {
		if _, err := tool.Navigate(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
