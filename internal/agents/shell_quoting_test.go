package agents

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A command runs as the approval showed it, quotes included (E10 review,
// E10-10): on Windows they used to reach cmd.exe as \" and broke it.
func TestRunTerminal_QuotedCommandsRunAsShown(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "my file.txt"), []byte("quoted-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := RunTerminalTool{cfg: LocalFSConfig{Root: dir}, approved: true}
	run := func(command string) string {
		t.Helper()
		out, err := tool.Execute(context.Background(), map[string]any{"command": command})
		if err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		m := out.(map[string]any)
		return m["stdout"].(string) + m["stderr"].(string)
	}
	read := `cat "my file.txt"`
	if runtime.GOOS == "windows" {
		read = `type "my file.txt"`
	}
	if got := run(read); !strings.Contains(got, "quoted-content") {
		t.Errorf("%s = %q", read, got)
	}
	for command, want := range map[string]string{
		`echo "a b"`:              `a b`,
		`echo one && echo "two"`:  `two`,
		`echo "x & y"`:            `x & y`,
		`echo before "mid" after`: `after`,
	} {
		got := run(command)
		if !strings.Contains(got, want) || strings.Contains(got, `\"`) {
			t.Errorf("%s = %q", command, got)
		}
	}
}
