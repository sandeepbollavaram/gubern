package browser

// Re-review 8 (independent), real Chrome: WebSocket records.
//
//   - review 7 N1 throttled refusal records (status blocked or refused); a
//     same-origin WebSocket is recorded as "opened", which isn't throttled,
//     and a page can open as many as it likes;
//   - "every attempt recorded": a same-origin WebSocket over plain HTTP.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/audit"
)

func TestRR8_SameOriginWebSocketFloodIsNotThrottled(t *testing.T) {
	m := testManager(t)
	ca := newTestCA(t)
	m.upstreamRoots = ca.pool
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(path, []byte("rr8-test-key-0123456789abcdef0123"))
	if err != nil {
		t.Fatal(err)
	}
	var opened, total atomic.Int64
	m.OnEvent = func(s *Session, e HistoryEntry) {
		total.Add(1)
		if e.Kind == "websocket" && e.Status == "opened" {
			opened.Add(1)
		}
		_ = al.Append(context.Background(), "owner", "browser."+e.Kind+"."+e.Status, s.ID,
			map[string]any{"run": s.Binding.RunID, "action_id": e.ActionID, "origin": e.Origin, "detail": e.Detail})
	}
	probe := func(n int) time.Duration {
		var worst time.Duration
		for i := 0; i < n; i++ {
			t0 := time.Now()
			_ = al.Append(context.Background(), "owner", "agent.intent", "probe", map[string]any{"i": i})
			if d := time.Since(t0); d > worst {
				worst = d
			}
			time.Sleep(50 * time.Millisecond)
		}
		return worst
	}
	quiet := probe(10)
	site := newTLSSite(t, ca, map[string]string{"/p": `<!doctype html><title>ws flood</title><script>
const t0 = Date.now();
function burst() {
  if (Date.now() - t0 > 6000) return;
  for (let k = 0; k < 20; k++) {
    try { const w = new WebSocket('wss://' + location.host + '/ws'); w.onopen = () => w.close(); w.onerror = () => {}; } catch (e) {}
  }
  setTimeout(burst, 10);
}
burst();
</script>`})
	_ = rr4Open(t, m, site.srv.URL+"/p")
	busy := probe(80)
	time.Sleep(500 * time.Millisecond)
	t.Logf("records: %d (websocket.opened %d); an unrelated Append's worst latency: quiet %v, during the flood %v",
		total.Load(), opened.Load(), quiet.Round(time.Microsecond), busy.Round(time.Millisecond))
	if opened.Load() > 2*refusalsPerMinute {
		t.Errorf("FINDING: one page wrote %d signed audit records (\"websocket.opened\") in ~6 s; the refusal throttle (review 7 N1) "+
			"doesn't apply to them because their status isn't blocked/refused. An unrelated Append's worst latency went from %v to %v.",
			opened.Load(), quiet.Round(time.Microsecond), busy.Round(time.Millisecond))
	}
}

func TestRR8_PlainHTTPSameOriginWebSocketRecorded(t *testing.T) {
	m := testManager(t)
	var mu sync.Mutex
	var recs []string
	m.OnEvent = func(_ *Session, e HistoryEntry) {
		mu.Lock()
		recs = append(recs, e.Kind+"."+e.Status+" "+e.Detail)
		mu.Unlock()
	}
	a := newRR4(t)
	a.pages["/w"] = `<!doctype html><title>ws</title><script>
const w = new WebSocket('ws://' + location.host + '/ws');
w.onopen = () => { w.send('hello-rr8'); document.title = 'open'; };
</script>`
	_ = rr4Open(t, m, a.srv.URL+"/w")
	time.Sleep(2 * time.Second)
	a.mu.Lock()
	frames := append([]string(nil), a.ws...)
	a.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	ws := 0
	for _, r := range recs {
		if strings.HasPrefix(r, "websocket.") {
			ws++
		}
	}
	t.Logf("server got frames %q; websocket records %d; all records %q", frames, ws, recs)
	if len(frames) > 0 && ws == 0 {
		t.Errorf("FINDING: a same-origin WebSocket over plain HTTP was opened and carried a frame (%q) but left no record "+
			"(the plain-HTTP proxy path records only refused WebSockets; owner policy: every attempt recorded)", frames)
	}
}
