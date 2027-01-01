package cmd

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The local model is one the server has installed, unless the owner names one.
func TestOllamaModel_UsesAnInstalledModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"name":"nomic-embed-text:latest"},{"name":"llama3.1:8b"}]}`))
	}))
	defer srv.Close()
	t.Setenv("GUBERN_OLLAMA_MODEL", "")
	if got := ollamaModel(srv.URL, nil); got != "llama3.1:8b" {
		t.Errorf("chose %q", got)
	}
	t.Setenv("GUBERN_OLLAMA_MODEL", "qwen2.5:7b")
	if got := ollamaModel(srv.URL, nil); got != "qwen2.5:7b" {
		t.Errorf("override ignored: %q", got)
	}
	t.Setenv("GUBERN_OLLAMA_MODEL", "")
	if got := ollamaModel("http://127.0.0.1:1", nil); got != fallbackOllamaModel {
		t.Errorf("unreachable server: %q", got)
	}
}

// FG-8: a non-local server isn't asked; a redirect or a non-200 answer gives
// no models (the fallback is used).
func TestOllamaInstalled_LocalOnlyAndStrict(t *testing.T) {
	if _, err := ollamaInstalled("http://example.com:11434"); err == nil {
		t.Error("a non-local server was asked for its models")
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/api/tags", http.StatusFound)
	}))
	defer redirect.Close()
	if got, err := ollamaInstalled(redirect.URL); err == nil {
		t.Errorf("a redirect was followed or accepted: %v", got)
	}
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"models":[{"name":"x"}]}`))
	}))
	defer fail.Close()
	if got, err := ollamaInstalled(fail.URL); err == nil {
		t.Errorf("a 500 answer was read as a model list: %v", got)
	}
}
