package cmd

// Scoped re-review of the final-gate fixes (2026-12-14), FG-8: the start-up
// model listing (ollamaInstalled). A test that shows a real problem fails
// with "FINDING:".

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

// Only local hosts, no redirects, 200 only; and the answer is bounded.
func TestFGR_OllamaInstalledLocalOnlyNoRedirectOnly200(t *testing.T) {
	var hit atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit.Add(1)
		_, _ = w.Write([]byte(`{"models":[{"name":"llama3.1:8b"}]}`))
	}))
	defer target.Close()
	for name, mk := range map[string]func() *httptest.Server{
		"301": func() *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/api/tags", http.StatusMovedPermanently)
			}))
		},
		"307": func() *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/api/tags", http.StatusTemporaryRedirect)
			}))
		},
		"404": func() *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
		},
		"202 with models": func() *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"models":[{"name":"x"}]}`))
			}))
		},
	} {
		srv := mk()
		before := hit.Load()
		got, err := ollamaInstalled(srv.URL)
		srv.Close()
		if err == nil || len(got) != 0 {
			t.Errorf("FINDING: %s answer accepted: %v %v", name, got, err)
		}
		if hit.Load() != before {
			t.Errorf("FINDING: a %s redirect was followed", name)
		}
	}
	for _, base := range []string{
		"http://example.com:11434", "http://8.8.8.8:11434", "http://[::ffff:8.8.8.8]:11434", "http://127.0.0.1.nip.io:11434",
		"http://localhost.:11434", "http://0x7f000001:11434", "http://2130706433:11434", "http://user@8.8.8.8:11434", "http://127.0.0.1@8.8.8.8:11434", "",
	} {
		if _, err := ollamaInstalled(base); err == nil {
			t.Errorf("FINDING: %q was asked for its models", base)
		} else if base != "" && !strings.Contains(err.Error(), "non-local") && !strings.Contains(err.Error(), "parse") {
			t.Logf("%q: %v", base, err)
		}
	}
}

// The listing runs before the gateway's offline guard exists. The guard
// never uses a proxy ("it would carry the call off the machine"); the
// listing's client uses the default transport, which honours HTTP_PROXY for
// every host except loopback. A private-range server is "local" for
// LocalEndpoint, so its request would go to the proxy. Run in a subprocess:
// the proxy setting is read once per process.
func TestFGR_OllamaInstalledProxyHelper(t *testing.T) {
	if os.Getenv("FGR_OLLAMA_PROXY_HELPER") != "1" {
		t.Skip("helper for TestFGR_OllamaInstalledIgnoresProxy")
	}
	_, _ = ollamaInstalled("http://10.200.200.200:11434")
}

func TestFGR_OllamaInstalledIgnoresProxy(t *testing.T) {
	var proxied atomic.Int32
	var seen atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		seen.Store(r.Method + " " + r.URL.String())
		http.Error(w, "no", http.StatusBadGateway)
	}))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestFGR_OllamaInstalledProxyHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "FGR_OLLAMA_PROXY_HELPER=1", "HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if proxied.Load() > 0 {
		t.Errorf("FINDING: with HTTP_PROXY set, the start-up model listing sent its request for a private-network server to the proxy (%v); the offline guard never uses a proxy for this reason (models/guard.go) but ollamaInstalled's http.Client has no Transport (cmd/ollama_model.go)", seen.Load())
	}
}
