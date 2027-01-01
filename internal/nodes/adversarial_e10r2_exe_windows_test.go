//go:build windows

package nodes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// E10 scoped re-review: the workspace must not hold the node's program, under
// any spelling of a folder that contains it.
func TestE10R2_WorkspaceHoldingTheProgramIsRefusedUnderEverySpelling(t *testing.T) {
	n := e10Setup(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(exe)
	var spellings []string
	for d := dir; ; d = filepath.Dir(d) {
		spellings = append(spellings, d, strings.ToUpper(d), strings.ToLower(d), d+`\.`, d+`\`, `\\?\`+d)
		if filepath.Dir(d) == d {
			break
		}
	}
	// 8.3 short names of each level.
	for d := dir; filepath.Dir(d) != d; d = filepath.Dir(d) {
		in, _ := windows.UTF16PtrFromString(d)
		buf := make([]uint16, 520)
		if k, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf))); err == nil && k > 0 {
			spellings = append(spellings, windows.UTF16ToString(buf[:k]))
		}
	}
	// A junction to a folder that holds it, and to the folder above, and a chain of two.
	base := t.TempDir()
	for i, target := range []string{dir, filepath.Dir(dir), filepath.VolumeName(dir) + `\`} {
		link := filepath.Join(base, "j"+string(rune('a'+i)))
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Logf("junction to %s: %v %s", target, err, out)
			continue
		}
		spellings = append(spellings, link)
		chain := filepath.Join(base, "c"+string(rune('a'+i)))
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", chain, link).CombinedOutput(); err == nil {
			spellings = append(spellings, chain)
		} else {
			t.Logf("chain: %v %s", err, out)
		}
	}
	// Control: an unrelated workspace is accepted.
	if _, err := e10Agent(t, n.state, n.ws); err != nil {
		t.Fatalf("control: %v", err)
	}
	// The state folder is the same each time; close the earlier agent's ledger lock first.
	refused := 0
	for _, ws := range spellings {
		a, err := e10Agent(t, n.state, ws)
		if err == nil {
			_ = a.ledger.Close()
			t.Errorf("FINDING: a workspace spelled %q (it holds %s) was accepted", ws, exe)
			continue
		}
		refused++
		// For the exe's own folder, the reason must be the program check, not
		// an accident of where the state folder happens to be.
		if (strings.EqualFold(strings.TrimRight(strings.TrimPrefix(ws, `\\?\`), `\.`), dir) || strings.HasSuffix(ws, "ja")) && !strings.Contains(err.Error(), "Gubern program") {
			t.Errorf("FINDING: %q was refused for another reason than holding the program: %v", ws, err)
		}
	}
	t.Logf("%d spellings refused", refused)
}
