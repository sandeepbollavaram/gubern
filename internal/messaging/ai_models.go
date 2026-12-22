package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/llm"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// Model registry, role models and strict offline (E5a stage 1). The policy
// only narrows which providers and models a call may use; the network half
// of strict offline is models.OfflineGuard on the gateway's transport.

// modelState is the gateway's registry state: what local servers reported
// and what this machine measured, per "provider/model".
type modelState struct {
	mu     sync.Mutex
	set    models.Settings
	probes map[string]models.Probe
	stats  map[string]*modelStat
	evals  map[string]models.Evaluation
	// evaluating admits one evaluation at a time.
	evaluating sync.Mutex
}

type modelStat struct {
	calls, failures int
	totalMs         int64
	at              time.Time
}

// SetModelSettings applies the owner's model policy (roles, strict
// offline). It takes effect for the next call.
func (g *AIGateway) SetModelSettings(s models.Settings) {
	g.models.mu.Lock()
	g.models.set = s
	g.models.mu.Unlock()
}

// ModelSettings returns the policy in force.
func (g *AIGateway) ModelSettings() models.Settings {
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	return g.models.set
}

func (g *AIGateway) offlineOn() bool {
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	return g.models.set.Offline
}

// providerIsLocal reports a provider whose endpoint is on this machine or
// its private network: Ollama by default (localhost:11434), or any
// provider whose configured endpoint is a local address.
func providerIsLocal(p AIProvider) bool {
	if p.Endpoint == "" {
		return p.Name == ProviderOllama
	}
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Host == "" {
		return false
	}
	return models.LocalEndpoint(u.Host)
}

// allowedProvider: under strict offline only local providers may be called.
func (g *AIGateway) allowedProvider(p AIProvider) bool {
	return !g.offlineOn() || providerIsLocal(p)
}

func modelID(p AIProvider, model string) string { return p.Name + "/" + model }

// toolCandidates is the ordered list of provider+model a tool-calling call
// for ctx's role may use: the role's models (each on its provider), else
// the providers' configured order; under strict offline only local ones;
// never a model whose server said it can't call tools. reasons says why a
// listed model was left out.
func (g *AIGateway) toolCandidates(ctx context.Context) (out []AIProvider, reasons []string) {
	set := g.ModelSettings()
	var listed []AIProvider
	if ids := set.Candidates(llm.RoleFrom(ctx)); len(ids) > 0 {
		for _, id := range ids {
			name, model, _ := strings.Cut(id, "/")
			p, ok := g.providerNamed(name)
			if !ok {
				reasons = append(reasons, id+": its provider isn't configured")
				continue
			}
			p.Models = []string{model}
			listed = append(listed, p)
		}
	} else {
		listed = append(listed, g.cfg.Providers...)
	}
	for _, p := range listed {
		id := modelID(p, g.modelOf(p))
		switch {
		case !SupportsNativeTools(p):
			reasons = append(reasons, id+": the provider can't call tools")
		case set.Offline && !providerIsLocal(p):
			reasons = append(reasons, id+": strict offline (a cloud model)")
		case g.probedNoTools(id):
			reasons = append(reasons, id+": its server says it can't call tools")
		case g.failedToolCalls(id):
			reasons = append(reasons, id+": it failed the tool-calling evaluation on this machine")
		default:
			out = append(out, p)
		}
	}
	return out, reasons
}

// textCandidates is the ordered provider+model list a plain completion for
// ctx's role uses: the role's models, else the providers' order (the
// offline filter is applied by the caller).
func (g *AIGateway) textCandidates(ctx context.Context) []AIProvider {
	ids := g.ModelSettings().Candidates(llm.RoleFrom(ctx))
	if len(ids) == 0 {
		return g.cfg.Providers
	}
	var out []AIProvider
	for _, id := range ids {
		name, model, _ := strings.Cut(id, "/")
		if p, ok := g.providerNamed(name); ok {
			p.Models = []string{model}
			out = append(out, p)
		}
	}
	return out
}

func (g *AIGateway) providerNamed(name string) (AIProvider, bool) {
	for _, p := range g.cfg.Providers {
		if p.Name == name {
			return p, true
		}
	}
	return AIProvider{}, false
}

func (g *AIGateway) probedNoTools(id string) bool {
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	pr, ok := g.models.probes[id]
	return ok && pr.Tools != nil && !*pr.Tools
}

// ToolContextWindow is the context window, in tokens, a tool-calling turn
// for ctx's role can count on: the smallest one known (probed) among the
// models ChatWithTools would try for it, in order, right now. The prompt is
// built before the call and failover sends that same prompt to the next
// candidate, so it must fit whichever candidate ends up answering; read per
// turn, it follows a role switched or a model probed mid-run. 0: no
// candidate's window is known.
func (g *AIGateway) ToolContextWindow(ctx context.Context) int {
	cands, _ := g.toolCandidates(ctx)
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	smallest := 0
	for _, p := range cands {
		if n := g.models.probes[modelID(p, g.modelOf(p))].Context; n > 0 && (smallest == 0 || n < smallest) {
			smallest = n
		}
	}
	return smallest
}

// noCompatible is the error when no candidate is left: the run stops with
// the reason instead of using a model that can't do the work (G-MOD-2).
func noCompatible(reasons []string) error {
	if len(reasons) == 0 {
		return models.ErrNoCompatible
	}
	return fmt.Errorf("%w: %s", models.ErrNoCompatible, strings.Join(reasons, "; "))
}

// recordModelCall measures one call to a model.
func (g *AIGateway) recordModelCall(id string, d time.Duration, err error) {
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	if g.models.stats == nil {
		g.models.stats = map[string]*modelStat{}
	}
	st := g.models.stats[id]
	if st == nil {
		st = &modelStat{}
		g.models.stats[id] = st
	}
	st.at = g.now()
	if err != nil {
		st.failures++
		return
	}
	st.calls++
	st.totalMs += d.Milliseconds()
}

// Registry lists every configured model with evidence-labelled facts
// (G-MOD-1): declared from configuration and the provider adapter, probed
// from a local server, measured on this machine; unknown otherwise.
func (g *AIGateway) Registry() []models.Entry {
	seen := map[string]bool{}
	var out []models.Entry
	add := func(p AIProvider, model string, src string) {
		id := modelID(p, model)
		if model == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, g.entry(p, model, src))
	}
	for _, p := range g.cfg.Providers {
		for _, m := range p.Models {
			add(p, m, "configured models")
		}
		if len(p.Models) == 0 {
			add(p, g.cfg.DefaultModel, "the default model")
		}
	}
	// Models a role names on a configured provider.
	set := g.ModelSettings()
	for _, ids := range set.Roles {
		for _, id := range ids {
			name, model, _ := strings.Cut(id, "/")
			if p, ok := g.providerNamed(name); ok {
				add(p, model, "a role")
			}
		}
	}
	models.SortEntries(out)
	return out
}

func (g *AIGateway) entry(p AIProvider, model, src string) models.Entry {
	id := modelID(p, model)
	e := models.Entry{ID: id, Provider: p.Name, Model: model,
		Local:  models.Fact{Value: providerIsLocal(p), Evidence: models.Declared, Source: "the provider's endpoint (" + src + ")"},
		Tools:  models.Fact{Value: SupportsNativeTools(p), Evidence: models.Declared, Source: "the " + p.Name + " adapter"},
		Vision: models.UnknownFact(), Context: models.UnknownFact(),
		Latency: models.UnknownFact(), Calls: models.UnknownFact(), Failures: models.UnknownFact(),
		AgentCapable: models.UnknownFact(),
	}
	g.models.mu.Lock()
	pr, probed := g.models.probes[id]
	st := g.models.stats[id]
	ev, evaluated := g.models.evals[id]
	g.models.mu.Unlock()
	if evaluated {
		e.AgentCapable = models.Fact{Value: ev.Passed == ev.Total && ev.Total > 0, Evidence: models.Measured, At: ev.At,
			Source: fmt.Sprintf("tool-calling evaluation on this machine: %d of %d cases passed", ev.Passed, ev.Total)}
		e.Evaluation = &ev
	}
	if probed {
		if pr.Tools != nil {
			e.Tools = models.Fact{Value: *pr.Tools && SupportsNativeTools(p), Evidence: models.Probed, At: pr.At, Source: pr.Source}
		}
		if pr.Vision != nil {
			e.Vision = models.Fact{Value: *pr.Vision, Evidence: models.Probed, At: pr.At, Source: pr.Source}
		}
		if pr.Context > 0 {
			e.Context = models.Fact{Value: pr.Context, Evidence: models.Probed, At: pr.At, Source: pr.Source}
		}
	}
	if st != nil {
		src := "calls through this gateway since it started"
		e.Calls = models.Fact{Value: st.calls, Evidence: models.Measured, At: st.at, Source: src}
		e.Failures = models.Fact{Value: st.failures, Evidence: models.Measured, At: st.at, Source: src}
		if st.calls > 0 {
			e.Latency = models.Fact{Value: st.totalMs / int64(st.calls), Evidence: models.Measured, At: st.at, Source: "average over " + fmt.Sprint(st.calls) + " calls"}
		}
	}
	return e
}

// ProbeLocal asks each local model server what its models can do (Ollama
// /api/show). Cloud providers are never probed: that would send a request
// (and a key) off the machine. It returns how many models answered.
func (g *AIGateway) ProbeLocal(ctx context.Context) (int, error) {
	n := 0
	var errs []string
	for _, e := range g.Registry() {
		p, ok := g.providerNamed(e.Provider)
		if !ok || p.Name != ProviderOllama || !providerIsLocal(p) {
			continue
		}
		pr, err := g.probeOllama(ctx, p, e.Model)
		if err != nil {
			errs = append(errs, e.ID+": "+err.Error())
			continue
		}
		g.models.mu.Lock()
		if g.models.probes == nil {
			g.models.probes = map[string]models.Probe{}
		}
		g.models.probes[e.ID] = pr
		g.models.mu.Unlock()
		n++
	}
	if len(errs) > 0 {
		return n, errors.New(strings.Join(errs, "; "))
	}
	return n, nil
}

func (g *AIGateway) probeOllama(ctx context.Context, p AIProvider, model string) (models.Probe, error) {
	base := strings.TrimRight(p.Endpoint, "/")
	if base == "" {
		base = "http://localhost:11434"
	}
	body, _ := json.Marshal(map[string]string{"model": model})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/show", bytes.NewReader(body))
	if err != nil {
		return models.Probe{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return models.Probe{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return models.Probe{}, fmt.Errorf("the server answered %d", resp.StatusCode)
	}
	var show struct {
		Capabilities []string       `json:"capabilities"`
		ModelInfo    map[string]any `json:"model_info"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&show); err != nil {
		return models.Probe{}, fmt.Errorf("unreadable answer: %w", err)
	}
	pr := models.Probe{At: g.now(), Source: "ollama /api/show"}
	if show.Capabilities != nil {
		has := func(c string) *bool {
			v := false
			for _, x := range show.Capabilities {
				if x == c {
					v = true
				}
			}
			return &v
		}
		pr.Tools, pr.Vision = has("tools"), has("vision")
	}
	keys := make([]string, 0, len(show.ModelInfo))
	for k := range show.ModelInfo {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.HasSuffix(k, ".context_length") {
			if f, ok := show.ModelInfo[k].(float64); ok && f > 0 {
				pr.Context = int(f)
				break
			}
		}
	}
	return pr, nil
}
