package proxygateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	proxyhttp "github.com/sandeepbollavaram/vortex/internal/proxy/http"
)

// A caller that takes the answer's headers and then reads nothing leaves the
// edge blocked in a write, which the idle timer does not interrupt.
func TestP05b_NonReadingCallerOutlivesIdleTimeout(t *testing.T) {
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		chunk := make([]byte, 64<<10)
		for r.Context().Err() == nil {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}, IdleTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewUnstartedServer(p)
	front.Config.Protocols = new(http.Protocols)
	front.Config.Protocols.SetUnencryptedHTTP2(true)
	front.Start()
	defer be.CloseClientConnections()
	defer front.CloseClientConnections()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, front.URL+"/s/M", pr)
	req.Header.Set("Content-Type", "application/grpc")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.Sleep(6 * time.Second) // never read
	p.open.mu.Lock()
	open := p.open.all
	p.open.mu.Unlock()
	if open != 0 {
		t.Errorf("FINDING: %d call still held six idle periods after the caller stopped reading", open)
	}
}

// The same for a caller whose stream is open and who sends nothing.
func TestP05b_SilentCallerOutlivesIdleTimeout(t *testing.T) {
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}, IdleTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewUnstartedServer(p)
	front.Config.Protocols = new(http.Protocols)
	front.Config.Protocols.SetUnencryptedHTTP2(true)
	front.Start()
	defer be.CloseClientConnections()
	defer front.CloseClientConnections()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, front.URL+"/s/M", pr)
	req.Header.Set("Content-Type", "application/grpc")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.Sleep(6 * time.Second)
	p.open.mu.Lock()
	open := p.open.all
	p.open.mu.Unlock()
	if open != 0 {
		t.Errorf("FINDING: %d silent call still held six idle periods later", open)
	}
}
