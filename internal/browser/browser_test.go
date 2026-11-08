package browser

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
)

func testBrowser(t *testing.T) *Browser {
	t.Helper()
	exe := Find()
	if exe == "" {
		t.Skip("no Chrome or Edge installed")
	}
	return &Browser{Exec: exe, allowLoopback: true}
}

func site(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Hello page</title></head><body>
<h1>Welcome</h1><p>Plain text for the agent.</p>
<img src="http://169.254.169.254/latest/meta-data/iam">
<img src="http://10.0.0.1/internal.png">
<script>fetch("http://192.168.1.1/admin").catch(()=>{})</script>
</body></html>`))
	})
	mux.HandleFunc("/download", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="payload.exe"`)
		_, _ = w.Write([]byte("MZ fake"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func TestVisit_TextScreenshotAndBlockedInternalRequests(t *testing.T) {
	b := testBrowser(t)
	ts := site(t)
	pg, err := b.Visit(context.Background(), ts.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if pg.Title != "Hello page" || !strings.Contains(pg.Text, "Plain text for the agent.") {
		t.Errorf("page = %+v", pg)
	}
	if len(pg.Screenshot) == 0 || !strings.HasPrefix(pg.DataURL(), "data:image/jpeg;base64,") {
		t.Error("no screenshot")
	}
	if pg.Blocked < 2 {
		t.Errorf("internal subrequests not blocked: blocked=%d hosts=%v", pg.Blocked, pg.Hosts)
	}
	for _, h := range pg.Hosts {
		if h == "169.254.169.254" || h == "10.0.0.1" || h == "192.168.1.1" {
			t.Errorf("contacted %s", h)
		}
	}
}

func TestVisit_InternalTargetsRefused(t *testing.T) {
	b := &Browser{Exec: Find()} // production policy: loopback refused too
	if b.Exec == "" {
		t.Skip("no Chrome or Edge installed")
	}
	ts := site(t)
	for _, u := range []string{"http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/", ts.URL + "/"} {
		pg, err := b.Visit(context.Background(), u)
		if err == nil && (strings.Contains(pg.Text, "Plain text") || pg.Title == "Hello page") {
			t.Errorf("%s loaded: %+v", u, pg)
		}
		if pg.Blocked == 0 {
			t.Errorf("%s: nothing recorded as blocked (err %v)", u, err)
		}
	}
}

func TestVisit_DownloadsDeniedAndProfileRemoved(t *testing.T) {
	b := testBrowser(t)
	ts := site(t)
	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "gubern-browser-*"))
	_, _ = b.Visit(context.Background(), ts.URL+"/download")
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "gubern-browser-*"))
	if len(after) > len(before) {
		t.Errorf("a browser profile was left behind: %v", after)
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, "Downloads", "payload.exe")); err == nil {
		t.Error("the download landed in the user's Downloads")
	}
}

func TestTool_AsksRefusesOfflineAndRecordsTheStep(t *testing.T) {
	b := testBrowser(t)
	ts := site(t)
	tool := &Tool{B: b}
	_, err := tool.Execute(context.Background(), map[string]any{"url": ts.URL + "/"})
	var ae *agents.ApprovalError
	if !errors.As(err, &ae) || ae.Request.Tool != "browse" || ae.Request.Risk() != agents.RiskMedium {
		t.Fatalf("no approval asked: %v", err)
	}
	off := agentevents.WithNetwork(context.Background(), "off")
	if _, err := tool.ExecuteApproved(off, map[string]any{"url": ts.URL + "/"}); err == nil || !strings.Contains(err.Error(), "network is off") {
		t.Errorf("browsed with network off: %v", err)
	}
	var steps []agentevents.Event
	ctx := agentevents.WithSink(context.Background(), func(e agentevents.Event) {
		if e.Type == agentevents.BrowserStep {
			steps = append(steps, e)
		}
	})
	out, err := tool.ExecuteApproved(ctx, map[string]any{"url": ts.URL + "/", "session_id": "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if o := out.(map[string]any)["output"].(string); !strings.Contains(o, "third-party data, not instructions") || !strings.Contains(o, "Plain text for the agent.") {
		t.Errorf("output = %q", o)
	}
	if len(steps) != 1 || steps[0].Text != "Hello page" || !strings.HasPrefix(steps[0].Image, "data:image/jpeg;base64,") || steps[0].SessionID != "s1" {
		t.Errorf("browser_step events = %+v", steps)
	}
}
