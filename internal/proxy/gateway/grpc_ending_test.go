package proxygateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	proxyhttp "github.com/sandeepbollavaram/vortex/internal/proxy/http"
)

// However a call ends, a caller that has its stream open and is only waiting
// gets the status at once, and nothing of the call is left behind.
func TestGRPC_EveryEndingReachesAQuietCaller(t *testing.T) {
	open := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/grpc")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
	}
	cases := []struct {
		name    string
		idle    time.Duration
		timeout string
		want    string
		backend func(w http.ResponseWriter, r *http.Request, be func() *httptest.Server)
	}{
		{"the backend refuses at once", 0, "", "7", func(w http.ResponseWriter, _ *http.Request, _ func() *httptest.Server) {
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Grpc-Status", "7")
			w.WriteHeader(http.StatusOK)
		}},
		{"the backend finishes first", 0, "", "0", func(w http.ResponseWriter, _ *http.Request, _ func() *httptest.Server) {
			open(w)
			w.Header().Set(http.TrailerPrefix+"Grpc-Status", "0")
		}},
		{"the backend dies after its headers", 0, "", grpcStatusUnavailable, func(w http.ResponseWriter, r *http.Request, be func() *httptest.Server) {
			open(w)
			time.Sleep(100 * time.Millisecond)
			go be().CloseClientConnections()
			<-r.Context().Done()
		}},
		{"the backend dies before its headers", 0, "", grpcStatusUnavailable, func(_ http.ResponseWriter, r *http.Request, be func() *httptest.Server) {
			go be().CloseClientConnections()
			<-r.Context().Done()
		}},
		{"the caller's deadline", 0, "500m", grpcStatusDeadlineExceeded, func(w http.ResponseWriter, r *http.Request, _ func() *httptest.Server) {
			open(w)
			<-r.Context().Done()
		}},
		{"nothing sent for too long", 500 * time.Millisecond, "", grpcStatusUnavailable, func(w http.ResponseWriter, r *http.Request, _ func() *httptest.Server) {
			open(w)
			<-r.Context().Done()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			told := make(chan struct{}, 8)
			var be *httptest.Server
			ready := make(chan struct{})
			be = h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-ready
				c.backend(w, r, func() *httptest.Server { return be })
				told <- struct{}{}
			}))
			close(ready)
			defer be.Close()
			p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}, IdleTimeout: c.idle})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			protocols := new(http.Protocols)
			protocols.SetUnencryptedHTTP2(true)
			front := httptest.NewUnstartedServer(p)
			front.Config.Protocols = protocols
			front.Start()
			defer front.Close()
			client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
			defer client.CloseIdleConnections()

			quiet, w := io.Pipe() // never written to while the call runs
			defer func() { _ = w.Close() }()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, front.URL+"/s/M", quiet)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/grpc")
			if c.timeout != "" {
				req.Header.Set("Grpc-Timeout", c.timeout)
			}
			start := time.Now()
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			status := resp.Header.Get("Grpc-Status")
			if status == "" {
				status = resp.Trailer.Get("Grpc-Status")
			}
			if took := time.Since(start); status != c.want || took > 4*time.Second {
				t.Errorf("status %q after %v, want %q at once", status, took, c.want)
			}
			select {
			case <-told:
			case <-time.After(4 * time.Second):
				t.Error("the backend's call is still open")
			}
			for end := time.Now().Add(4 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				p.open.mu.Lock()
				left := p.open.all
				p.open.mu.Unlock()
				if left == 0 {
					return
				}
				if time.Now().After(end) {
					t.Fatalf("%d call still counted as open", left)
				}
			}
		})
	}
}
