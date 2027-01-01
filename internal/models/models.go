// Package models is the model registry's data and policy (E5a stage 1,
// doc 25 P3): evidence-labelled facts about each configured model, role
// models (which models a kind of work uses, in order), and strict offline
// (no model call leaves this machine or its private network; INV-9).
//
// It has no dependency on the providers: internal/messaging builds the
// registry from its providers and applies the policy, and the API and the
// dashboard show it. Nothing here grants a model anything; it only narrows
// which models may be used.
package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Evidence says where a fact comes from (G-MOD-1). Every field the
// dashboard shows carries one, with a date.
type Evidence string

const (
	// Declared: from configuration or the provider adapter's own contract,
	// not from the model.
	Declared Evidence = "declared"
	// Probed: the model's server said so when asked (a local server only).
	Probed Evidence = "probed"
	// Measured: observed on this machine (calls, latency).
	Measured Evidence = "measured"
	// Unknown: nobody has said; never assumed.
	Unknown Evidence = "unknown"
)

// Fact is one registry field with its evidence.
type Fact struct {
	Value    any       `json:"value"`
	Evidence Evidence  `json:"evidence"`
	At       time.Time `json:"at,omitzero"`
	Source   string    `json:"source,omitempty"`
}

// UnknownFact is a field nobody has reported.
func UnknownFact() Fact { return Fact{Evidence: Unknown} }

// Known reports a fact with a value from some evidence.
func (f Fact) Known() bool { return f.Evidence != Unknown && f.Value != nil }

// Bool is the fact's value as a bool, and whether it is known.
func (f Fact) Bool() (bool, bool) {
	b, ok := f.Value.(bool)
	return b, ok && f.Known()
}

// Entry is one model in the registry.
type Entry struct {
	// ID is "provider/model", the name roles use.
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Local    Fact   `json:"local"`
	Tools    Fact   `json:"tools"`
	Vision   Fact   `json:"vision"`
	Context  Fact   `json:"context_window"`
	Latency  Fact   `json:"latency_ms"`
	Calls    Fact   `json:"calls"`
	Failures Fact   `json:"failures"`
	// AgentCapable is measured: every tool-calling case passed on this
	// machine (E5b). Unknown until evaluated.
	AgentCapable Fact `json:"agent_capable"`
	// Evaluation is the last evaluation's cases, if there was one.
	Evaluation *Evaluation `json:"evaluation,omitempty"`
}

// CaseResult is one evaluation case.
type CaseResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Reason string `json:"reason,omitempty"`
}

// Evaluation is a tool-calling evaluation of one model.
type Evaluation struct {
	Passed int `json:"passed"`
	Total  int `json:"total"`
	// ToolCallsOK: every case that needs a tool call passed. A model
	// without it is never used for a run that needs tools.
	ToolCallsOK bool         `json:"tool_calls_ok"`
	Cases       []CaseResult `json:"cases"`
	At          time.Time    `json:"at"`
}

// Probe is what a local model server reported about one model.
type Probe struct {
	Tools   *bool
	Vision  *bool
	Context int
	At      time.Time
	Source  string
}

// Roles a run can ask for. "default" is every run that names no other.
const (
	RoleDefault   = "default"
	RoleCode      = "code"
	RoleResearch  = "research"
	RoleSummarize = "summarize"
)

// KnownRoles lists the roles, in display order.
var KnownRoles = []string{RoleDefault, RoleCode, RoleResearch, RoleSummarize}

// Settings is the owner's model policy. The zero value is today's
// behaviour: no roles (the providers' configured order) and online.
type Settings struct {
	// Roles maps a role to model IDs ("provider/model") in the order they
	// are tried. A role with no list uses the default role's, then the
	// providers' order.
	Roles map[string][]string `json:"roles,omitempty"`
	// Offline: strict offline. Every model call goes to a local model or
	// is refused (provider and network level).
	Offline bool `json:"offline,omitempty"`
	// Since and By record the last change.
	Since time.Time `json:"since,omitzero"`
	By    string    `json:"by,omitempty"`
}

// Errors.
var (
	ErrUnknownRole  = errors.New("models: unknown role")
	ErrBadModelID   = errors.New(`models: a model is named "provider/model"`)
	ErrOffline      = errors.New("models: strict offline is on: this model call would leave this machine's network")
	ErrNoCompatible = errors.New("models: no compatible model is available for this run")
	// Evaluation (E5b).
	ErrUnknownModel = errors.New("models: no such model in the registry")
	ErrNotLocal     = errors.New("models: only a model on this machine or its private network is evaluated")
	ErrEvaluating   = errors.New("models: an evaluation is already running")
	// Local model management (E5a stage 2).
	ErrNoLocalServer = errors.New("no local model server (Ollama) is configured")
	ErrBadLocalName  = errors.New("not a valid local model name")
)

// ValidateRoles checks role names and model IDs (not that the models
// exist: a role may name a model whose provider isn't configured yet; the
// registry shows it as unavailable).
func ValidateRoles(roles map[string][]string) error {
	for role, ids := range roles {
		if !knownRole(role) {
			return fmt.Errorf("%w %q (roles: %s)", ErrUnknownRole, role, strings.Join(KnownRoles, ", "))
		}
		if len(ids) > 8 {
			return fmt.Errorf("models: role %q lists more than 8 models", role)
		}
		seen := map[string]bool{}
		for _, id := range ids {
			p, m, ok := strings.Cut(id, "/")
			if !ok || p == "" || m == "" || strings.ContainsAny(id, " \t\r\n") || len(id) > 200 {
				return fmt.Errorf("%w: %q", ErrBadModelID, id)
			}
			if seen[id] {
				return fmt.Errorf("models: role %q lists %s twice", role, id)
			}
			seen[id] = true
		}
	}
	return nil
}

func knownRole(r string) bool {
	for _, k := range KnownRoles {
		if k == r {
			return true
		}
	}
	return false
}

// Candidates is the ordered model list for role: its own list, else the
// default role's (nil: the providers' configured order).
func (s Settings) Candidates(role string) []string {
	if ids := s.Roles[role]; len(ids) > 0 {
		return ids
	}
	return s.Roles[RoleDefault]
}

// Store persists Settings as JSON (in Gubern's own data folder, inside the
// protected boundary: agent and PC-file tools can't change it).
type Store struct {
	path string
	mu   sync.Mutex
	cur  Settings
}

// Open loads the settings at path (missing: the defaults). A file that
// can't be read refuses to start rather than silently going back online.
func Open(path string) (*Store, error) {
	st := &Store{path: path}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, fmt.Errorf("models: read settings: %w", err)
	}
	if err := json.Unmarshal(b, &st.cur); err != nil {
		return nil, fmt.Errorf("models: settings file %s is damaged: %w", path, err)
	}
	if err := ValidateRoles(st.cur.Roles); err != nil {
		return nil, fmt.Errorf("models: settings file %s: %w", path, err)
	}
	return st, nil
}

// Get returns the current settings.
func (st *Store) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	return clone(st.cur)
}

// Update applies fn to a copy, validates and writes it (atomically), then
// makes it current.
func (st *Store) Update(by string, fn func(*Settings)) (Settings, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	next := clone(st.cur)
	fn(&next)
	if err := ValidateRoles(next.Roles); err != nil {
		return st.cur, err
	}
	next.Since, next.By = time.Now().UTC(), by
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return st.cur, err
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
		return st.cur, err
	}
	tmp := st.path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return st.cur, err
	}
	if err := os.Rename(tmp, st.path); err != nil {
		_ = os.Remove(tmp)
		return st.cur, err
	}
	st.cur = next
	return clone(next), nil
}

func clone(s Settings) Settings {
	out := s
	if s.Roles != nil {
		out.Roles = make(map[string][]string, len(s.Roles))
		for k, v := range s.Roles {
			if len(v) > 0 {
				out.Roles[k] = append([]string(nil), v...)
			}
		}
	}
	return out
}

// SortEntries orders a registry: local first, then by ID.
func SortEntries(es []Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		li, _ := es[i].Local.Bool()
		lj, _ := es[j].Local.Bool()
		if li != lj {
			return li
		}
		return es[i].ID < es[j].ID
	})
}
