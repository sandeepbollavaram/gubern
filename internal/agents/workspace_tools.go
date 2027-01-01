package agents

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Per-run workspaces. An /agent run works in the server's default folder
// unless the API picked another of its configured workspaces for it; then
// relative paths, the skill catalog, the system prompt and the completion
// check all use that folder (and, when the operator confines the agent to a
// trusted root, the run is confined to that folder instead).

// WorkspaceToolsFunc builds the local tools rooted at a workspace folder.
type WorkspaceToolsFunc func(root string) (*ToolRegistry, error)

// SetWorkspaceTools enables per-run workspaces.
func (c *Coordinator) SetWorkspaceTools(fn WorkspaceToolsFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workspaceTools = fn
	c.workspaceRegs = map[string]*ToolRegistry{}
}

// ErrWorkspaceClosed: the run's folder isn't one of Gubern's workspaces.
var ErrWorkspaceClosed = errors.New("agents: this folder is not (or no longer) one of Gubern's workspaces")

// SetWorkspaceCheck installs the test for whether a folder is still a
// workspace (ErrWorkspaceClosed when it isn't). A schedule, a resumed run and
// a run already going keep the folder they started with, so each asks when it
// starts and before every step.
func (c *Coordinator) SetWorkspaceCheck(check func(dir string) error) {
	c.mu.Lock()
	c.workspaceCheck = check
	c.mu.Unlock()
}

// workspaceOpen is why dir may not be used, or nil.
func (c *Coordinator) workspaceOpen(dir string) error {
	c.mu.Lock()
	check := c.workspaceCheck
	c.mu.Unlock()
	if check == nil || dir == "" || filepath.Clean(dir) == filepath.Clean(c.WorkingDir()) {
		return nil
	}
	return check(dir)
}

// localToolsFor returns the local tools and working folder for ctx's run:
// the requested workspace's, or the defaults.
func (c *Coordinator) localToolsFor(ctx context.Context) (*ToolRegistry, string, error) {
	dir := agentevents.WorkspaceFrom(ctx)
	if dir == "" || filepath.Clean(dir) == filepath.Clean(c.WorkingDir()) {
		return c.cfg.LocalTools, c.WorkingDir(), nil
	}
	if err := c.workspaceOpen(dir); err != nil {
		return nil, "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workspaceTools == nil {
		return c.cfg.LocalTools, c.WorkingDir(), nil
	}
	if reg, ok := c.workspaceRegs[dir]; ok {
		return reg, dir, nil
	}
	reg, err := c.workspaceTools(dir)
	if err != nil {
		return nil, "", err
	}
	c.workspaceRegs[dir] = reg
	return reg, dir, nil
}

// CloseLanguageServers stops the language servers lsp_diagnostics started
// for the default tools and every workspace's tools (at shutdown).
func (c *Coordinator) CloseLanguageServers() {
	c.mu.Lock()
	regs := []*ToolRegistry{c.cfg.LocalTools}
	for _, r := range c.workspaceRegs {
		regs = append(regs, r)
	}
	c.mu.Unlock()
	for _, r := range regs {
		if r == nil {
			continue
		}
		t, err := r.Get("lsp_diagnostics")
		if err != nil {
			continue
		}
		if p, ok := t.(policyTool); ok {
			t = p.inner
		}
		if l, ok := t.(*LSPDiagnosticsTool); ok {
			l.Close()
		}
	}
}
