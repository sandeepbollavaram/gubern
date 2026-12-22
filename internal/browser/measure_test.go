package browser

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Resource measurements (doc 37 §5.8). Only with BROWSER_MEASURE=1: it opens
// MaxSessions real browsers and reports timings and memory.
func TestRuntime_Measure(t *testing.T) {
	if os.Getenv("BROWSER_MEASURE") != "1" {
		t.Skip("set BROWSER_MEASURE=1")
	}
	m := testManager(t)
	st := newSites(t)
	ctx := context.Background()
	var sessions []*Session
	for i := 0; i < MaxSessionsPerPrincipal; i++ {
		t0 := time.Now()
		s := openAt(t, m, Binding{Principal: "owner", RunID: "m" + strconv.Itoa(i)}, st.a.URL+"/")
		t.Logf("session %d: start + first page %v", i, time.Since(t0).Round(time.Millisecond))
		sessions = append(sessions, s)
	}
	s := sessions[0]
	t0 := time.Now()
	sn, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot: %v, %d elements, screenshot %d bytes, text %d bytes", time.Since(t0).Round(time.Millisecond), len(sn.Elements), len(sn.Screenshot), len(sn.Text))
	t0 = time.Now()
	p := prepare(t, s, Action{Kind: KindClick, Button: "left", Count: 1}, find(t, sn, "Show").Ref)
	t.Logf("prepare (preview): %v, preview %d bytes", time.Since(t0).Round(time.Millisecond), len(p.Preview))
	t0 = time.Now()
	if _, err := s.Execute(ctx, bound(p)); err != nil {
		t.Fatal(err)
	}
	t.Logf("execute (stale check + click + settle + screenshot): %v", time.Since(t0).Round(time.Millisecond))
	if runtime.GOOS == "windows" {
		var pids []string
		for _, x := range sessions {
			pids = append(pids, strconv.Itoa(x.pid))
		}
		// Working set of each browser and its helpers.
		script := `$ids=@(` + strings.Join(pids, ",") + `); foreach($b in $ids){ $all=@($b); $q=@($b); while($q.Count){ $p=$q[0]; $q=$q[1..$q.Count]; $c=@(Get-CimInstance Win32_Process -Filter "ParentProcessId=$p" | % ProcessId); $all+=$c; $q+=$c }; $ws=(Get-Process -Id $all -ErrorAction SilentlyContinue | Measure-Object WorkingSet64 -Sum).Sum; "browser $b processes $($all.Count) working-set-MB $([math]::Round($ws/1MB))" }`
		out, err := exec.Command("powershell", "-NoProfile", "-Command", script).CombinedOutput()
		if err == nil {
			for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				t.Log(strings.TrimSpace(l))
			}
		}
	}
	m.reapIdle() // the monitoring pass
	for _, x := range sessions {
		in := x.Info(false)
		t.Logf("monitor: session %s private %d MiB in %d processes (limit %d MiB)", x.ID[:8], in.MemoryMiB, in.Processes, MaxSessionMemory>>20)
	}
	t0 = time.Now()
	m.CloseAll("measure")
	t.Logf("close all %d (verified cleanup): %v", len(sessions), time.Since(t0).Round(time.Millisecond))
	for _, x := range sessions {
		if !x.ProcessGone() || !x.ProfileGone() {
			t.Fatal("cleanup not verified")
		}
	}
}
