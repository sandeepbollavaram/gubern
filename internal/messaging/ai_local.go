package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/models"
)

// Local model management (E5a stage 2): the configured local Ollama
// server's models. Listing is a read. Pulling and removing change the
// machine (a pull downloads from the internet), so callers run them only
// for an approved request (internal/cmd); these functions do the call.

// LocalModel is one model on the local server.
type LocalModel struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size_bytes"`
	Modified time.Time `json:"modified"`
}

// Errors (shared with the API through internal/models).
var (
	ErrNoLocalServer = models.ErrNoLocalServer
	ErrBadModelName  = models.ErrBadLocalName
)

var localModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\-/:]{0,199}$`)

// ValidLocalModelName reports a name safe to send to the local server.
func ValidLocalModelName(name string) bool {
	return localModelName.MatchString(name) && !strings.Contains(name, "..")
}

// LocalServer is the configured local Ollama endpoint, or "".
func (g *AIGateway) LocalServer() string {
	for _, p := range g.cfg.Providers {
		if p.Name == ProviderOllama && providerIsLocal(p) {
			if p.Endpoint == "" {
				return "http://localhost:11434"
			}
			return strings.TrimRight(p.Endpoint, "/")
		}
	}
	return ""
}

// LocalModels lists the local server's models.
func (g *AIGateway) LocalModels(ctx context.Context) ([]LocalModel, error) {
	base := g.LocalServer()
	if base == "" {
		return nil, ErrNoLocalServer
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the local server answered %d", resp.StatusCode)
	}
	var tags struct {
		Models []struct {
			Name       string    `json:"name"`
			Size       int64     `json:"size"`
			ModifiedAt time.Time `json:"modified_at"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&tags); err != nil {
		return nil, fmt.Errorf("unreadable answer: %w", err)
	}
	out := make([]LocalModel, 0, len(tags.Models))
	for _, m := range tags.Models {
		out = append(out, LocalModel{Name: m.Name, Size: m.Size, Modified: m.ModifiedAt})
	}
	return out, nil
}

// PullLocal asks the local server to download name (it fetches from its
// registry on the internet). Run only for an approved request.
func (g *AIGateway) PullLocal(ctx context.Context, name string) error {
	return g.localCall(ctx, http.MethodPost, "/api/pull", name, 2*time.Hour)
}

// RemoveLocal asks the local server to delete name. Run only for an
// approved request.
func (g *AIGateway) RemoveLocal(ctx context.Context, name string) error {
	return g.localCall(ctx, http.MethodDelete, "/api/delete", name, time.Minute)
}

func (g *AIGateway) localCall(ctx context.Context, method, path, name string, limit time.Duration) error {
	if !ValidLocalModelName(name) {
		return ErrBadModelName
	}
	base := g.LocalServer()
	if base == "" {
		return ErrNoLocalServer
	}
	body, _ := json.Marshal(map[string]any{"model": name, "stream": false})
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.streamClient.Do(req) // no client timeout: a pull can be long
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("the local server answered %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return nil
}
