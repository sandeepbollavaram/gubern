package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/api"
)

// workspaceLSP serves the Studio editor's diagnostics (api.LSPDiagnoser)
// with the agents' own lsp_diagnostics tool, one per workspace folder, so
// the editor and the agent share one confinement rule and the language
// servers stay warm between requests.
type workspaceLSP struct {
	mu    sync.Mutex
	tools map[string]*agents.LSPDiagnosticsTool
}

func newWorkspaceLSP() *workspaceLSP {
	return &workspaceLSP{tools: map[string]*agents.LSPDiagnosticsTool{}}
}

// tool is the folder's language-server tool, kept so its servers stay warm.
func (w *workspaceLSP) tool(dir string) *agents.LSPDiagnosticsTool {
	dir = filepath.Clean(dir)
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.tools[dir]
	if t == nil {
		t = &agents.LSPDiagnosticsTool{WorkDir: dir}
		w.tools[dir] = t
	}
	return t
}

func (w *workspaceLSP) Navigate(_ context.Context, dir, file, what string, line, col int) (map[string]any, error) {
	out, err := w.tool(dir).Navigate(map[string]any{"file": file, "what": what, "line": line, "col": col})
	if errors.Is(err, agents.ErrWorkspaceEscape) {
		return nil, fmt.Errorf("%w: %s", api.ErrOutsideWorkspace, file)
	}
	return out, err
}

func (w *workspaceLSP) Diagnose(ctx context.Context, dir, file string) (map[string]any, error) {
	out, err := w.tool(dir).Execute(ctx, map[string]any{"file": file})
	if errors.Is(err, agents.ErrWorkspaceEscape) {
		return nil, fmt.Errorf("%w: %s", api.ErrOutsideWorkspace, file)
	}
	if err != nil {
		return nil, err
	}
	res, _ := out.(map[string]any)
	return res, nil
}

// Close stops every language server it started.
func (w *workspaceLSP) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range w.tools {
		t.Close()
	}
	w.tools = map[string]*agents.LSPDiagnosticsTool{}
}
