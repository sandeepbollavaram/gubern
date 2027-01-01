package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/models"
)

// fallbackOllamaModel is used when the local server can't be asked.
const fallbackOllamaModel = "llama3"

// ollamaModel picks the model for the local Ollama server at base: the one
// GUBERN_OLLAMA_MODEL names, else one the server has installed. Naming a
// model that isn't installed made every first run fail (found 2026-12-14
// with llama3.1:8b installed and "llama3" configured).
func ollamaModel(base string, log *slog.Logger) string {
	if m := strings.TrimSpace(os.Getenv("GUBERN_OLLAMA_MODEL")); m != "" {
		return m
	}
	installed, err := ollamaInstalled(base)
	if err != nil || len(installed) == 0 {
		if log != nil {
			log.Warn("couldn't list the local model server's models; set GUBERN_OLLAMA_MODEL to choose one", "model", fallbackOllamaModel, "err", err)
		}
		return fallbackOllamaModel
	}
	m := chooseOllamaModel(installed)
	if log != nil {
		log.Info("local model chosen from the server's installed models (GUBERN_OLLAMA_MODEL overrides)", "model", m, "installed", len(installed))
	}
	return m
}

// ollamaInstalled lists the server's installed model names. It asks only a
// server on this machine or the local network, never follows a redirect, and
// accepts only a 200 answer (FG-8): the listing runs before the gateway and
// its offline guard exist, so it mustn't reach out anywhere they would refuse.
func ollamaInstalled(base string) ([]string, error) {
	u, err := url.Parse(strings.TrimRight(base, "/") + "/api/tags")
	if err != nil {
		return nil, err
	}
	if u.Host == "" || !models.LocalEndpoint(u.Host) {
		return nil, fmt.Errorf("not listing models of a non-local server %s", u.Host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	// No proxy: it would carry a request meant for this network off it.
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model server answered %d", resp.StatusCode)
	}
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tags); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range tags.Models {
		if m.Name != "" {
			out = append(out, m.Name)
		}
	}
	return out, nil
}

// chooseOllamaModel prefers a chat model over an embedding-only one.
func chooseOllamaModel(installed []string) string {
	for _, m := range installed {
		if l := strings.ToLower(m); !strings.Contains(l, "embed") && !strings.Contains(l, "bge-") && !strings.Contains(l, "minilm") {
			return m
		}
	}
	return installed[0]
}
