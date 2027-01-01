package studio

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type dirAudit struct {
	mu   sync.Mutex
	dirs []string
	n    int
}

func (a *dirAudit) Append(_ context.Context, _, action, _ string, d map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	if action == "studio.terminal.start" {
		dir, _ := d["dir"].(string)
		a.dirs = append(a.dirs, dir)
	}
	return nil
}

// rawUpgrade sends a WebSocket handshake for path and returns the status line.
func rawUpgrade(t *testing.T, serverURL, path string) (string, net.Conn) {
	t.Helper()
	host := strings.TrimPrefix(serverURL, "http://")
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: " + host + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + wsKey() + "\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, _ := bufio.NewReader(conn).ReadString('\n')
	return line, conn
}

// E12 stage 1: the Studio page opens the terminal in a registered
// workspace; an unknown one is refused before any shell starts, and the
// start record names the folder.
func TestTerminal_StartsInTheChosenWorkspace(t *testing.T) {
	rec := &dirAudit{}
	ws := t.TempDir()
	m := NewTerminalManager(TerminalConfig{
		Logger: discardLogger(), AuditLog: rec, Shell: sleepShell(), WorkDir: t.TempDir(),
		WorkDirFor: func(r *http.Request) (string, error) { return pick(r.URL.Query().Get("workspace"), ws) },
	})
	srv := httptest.NewServer(asPrincipal(m.Handler(), "owner-1"))
	defer srv.Close()

	line, c := rawUpgrade(t, srv.URL, "/studio/terminal?workspace=nope")
	_ = c.Close()
	if !strings.Contains(line, "404") {
		t.Fatalf("unknown workspace: %q", line)
	}
	if rec.n != 0 {
		t.Fatalf("an unknown workspace reached the audit (%d records): a shell may have started", rec.n)
	}

	line, c = rawUpgrade(t, srv.URL, "/studio/terminal?workspace=app")
	defer func() { _ = c.Close() }()
	if !strings.Contains(line, "101") {
		t.Fatalf("known workspace: %q", line)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		got := append([]string(nil), rec.dirs...)
		rec.mu.Unlock()
		if len(got) > 0 {
			if got[0] != ws {
				t.Fatalf("started in %q, want %q", got[0], ws)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no start record")
}

func pick(name, dir string) (string, error) {
	if name == "app" {
		return dir, nil
	}
	return "", errors.New("unknown workspace")
}
