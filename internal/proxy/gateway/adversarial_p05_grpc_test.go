package proxygateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	proxyhttp "github.com/sandeepbollavaram/vortex/internal/proxy/http"
)

// A caller that names no deadline and sends nothing keeps the stream (edge and
// backend) for as long as it likes, past the server's own timeouts.
func TestP05_IdleStreamOutlivesServerTimeouts(t *testing.T) {
	ended := make(chan struct{})
	be := h2cServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		w.Header().Set("Content-Type", "application/grpc")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	// The server's timeouts are lifted on purpose (a stream may be long); the
	// idle limit, 15 minutes unless set, is what ends a silent one.
	p, err := NewGRPCProxy(GRPCProxyConfig{Backends: []proxyhttp.BackendAddr{beAddr(t, be)}, IdleTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	// The edge's listener with short timeouts (h2c here; TLS adds nothing to this).
	srv := httptest.NewUnstartedServer(p)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = time.Second, time.Second
	srv.Start()
	ctx := t.Context()
	pr, pw := io.Pipe()
	defer be.CloseClientConnections()
	defer pw.Close()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/s/M", pr)
	req.Header.Set("Content-Type", "application/grpc")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-ended:
		t.Log("the edge ended the idle stream")
	case <-time.After(6 * time.Second):
		t.Error("FINDING: a silent stream with no grpc-timeout is still open after six times the server's read and write timeouts; nothing bounds how long or how many")
	}
}
