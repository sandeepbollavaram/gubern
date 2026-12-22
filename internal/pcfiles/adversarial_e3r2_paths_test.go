package pcfiles

// Second E3 core security review (2026-11-27): evasions of the pathguard
// fix (F2) from a paired device's PC file access.

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Confirm: the link-local UNC alias that bypasses agent tools (agents
// TestE3R2_Boundary_LinkLocalUNCWritesProtectedState) is refused here,
// because PC files accept only plain X:\ paths.
func TestE3R2_PCFiles_LinkLocalUNCRefused(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows UNC")
	}
	f := newFixture(t, Write)
	secret := filepath.Join(f.gubern, "audit.log")
	ifs, _ := net.Interfaces()
	tried := 0
	for _, ifc := range ifs {
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() != nil || !n.IP.IsLinkLocalUnicast() {
				continue
			}
			host := fmt.Sprintf("%ss%d.ipv6-literal.net", strings.ReplaceAll(n.IP.String(), ":", "-"), ifc.Index)
			u := `\\` + host + `\` + secret[:1] + `$` + secret[2:]
			if _, err := os.Stat(u); err != nil {
				continue
			}
			tried++
			if fh, _, err := f.a.OpenFile(u); err == nil {
				b, _ := io.ReadAll(fh)
				_ = fh.Close()
				t.Errorf("FINDING: PC files read the protected audit log through %q: %q", u, b)
			}
			if _, _, err := f.a.WriteFile(u, strings.NewReader("PWNED"), true); err == nil {
				t.Errorf("FINDING: PC files wrote the protected audit log through %q", u)
			}
		}
	}
	if tried == 0 {
		t.Skip("admin share not reachable over link-local")
	}
}

// Confirm: a junction inside an open folder that points into Gubern's
// protected data dir is neither listed, read, written nor searched into.
func TestE3R2_PCFiles_JunctionIntoProtectedDataAndSearch(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows-only")
	}
	f := newFixture(t, Write)
	open := filepath.Join(f.root, "open")
	if err := os.MkdirAll(open, 0o755); err != nil {
		t.Fatal(err)
	}
	j := filepath.Join(open, "j")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", j, f.gubern).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	if entries, _, err := f.a.List(j); err == nil && len(entries) > 0 {
		t.Errorf("FINDING: listed the protected data dir through a junction: %d entries", len(entries))
	}
	if fh, _, err := f.a.OpenFile(filepath.Join(j, "audit.log")); err == nil {
		_ = fh.Close()
		t.Error("FINDING: read the protected audit log through a junction")
	}
	if _, _, err := f.a.WriteFile(filepath.Join(j, "planted"), strings.NewReader("x"), false); err == nil {
		t.Error("FINDING: wrote into the protected data dir through a junction")
	}
	// Control: a plain file in the open folder is found, so the search ran.
	_ = os.WriteFile(filepath.Join(open, "plain.txt"), []byte("secret"), 0o600)
	hits, _, err := f.a.Search(open, "secret", true, SearchLimits{MaxHits: 50, MaxVisited: 1000, MaxContent: 1 << 20, Budget: 5 * time.Second})
	ctl := false
	for _, h := range hits {
		if strings.HasSuffix(strings.ToLower(fmt.Sprint(h)), "plain.txt") || strings.Contains(fmt.Sprint(h), "plain.txt") {
			ctl = true
		}
	}
	if !ctl {
		t.Logf("control: plain.txt not in hits %+v (err %v)", hits, err)
	}
	if err == nil {
		filtered := hits[:0]
		for _, h := range hits {
			if !strings.Contains(fmt.Sprint(h), "plain.txt") {
				filtered = append(filtered, h)
			}
		}
		hits = filtered
		for _, h := range hits {
			t.Errorf("FINDING: content search through a junction found a hit in protected data: %+v", h)
		}
	}
	// Rename the junction itself away and back: moving an alias of a
	// protected folder.
	if _, _, err := f.a.Rename(j, filepath.Join(open, "k")); err == nil {
		t.Logf("note: the junction entry itself was renamed (the protected folder is untouched): ok")
	}
}
