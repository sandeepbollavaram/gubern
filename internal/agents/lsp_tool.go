package agents

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// LSPDiagnosticsTool exposes language-server diagnostics (errors/warnings) for
// a file as an agent tool (build plan M20). It is read-only, so it needs no
// approval. The tool lazily starts one LSP client per language and reuses it;
// when the language server is not installed it returns an empty, non-error
// result so the agent degrades gracefully.
type LSPDiagnosticsTool struct {
	// WorkDir is the workspace root passed to the language server.
	WorkDir string

	mu      sync.Mutex
	clients map[string]*LSPClient // language → client (nil = tried, unavailable)
}

// Name returns the tool name.
func (*LSPDiagnosticsTool) Name() string { return "lsp_diagnostics" }

// Description returns a human-readable summary.
func (*LSPDiagnosticsTool) Description() string {
	return "Get language-server errors/warnings for a file (read-only, no approval)"
}

// Execute runs diagnostics on params["file"]. It returns a structured result
// with the diagnostics list and a count.
func (t *LSPDiagnosticsTool) Execute(_ context.Context, params map[string]any) (any, error) {
	file, err := strParam(params, "file")
	if err != nil {
		return nil, err
	}
	// The file is read and handed to the language server, whose diagnostics
	// can quote it: keep it inside the workspace like any other file tool.
	if file, err = t.resolve(file); err != nil {
		return nil, err
	}
	// Nor protected state, nor a network path (second E3 review, R2-1/R2-2).
	if isUNCPath(file) {
		return nil, networkPathError(file)
	}
	if err := readProtected(readGuard(), file); err != nil {
		return nil, err
	}
	lang := languageForFile(file)
	if lang == "" {
		return map[string]any{"diagnostics": []Diagnostic{}, "count": 0, "note": "unsupported file type"}, nil
	}

	if !lspMayStart(lang) {
		return map[string]any{"diagnostics": []Diagnostic{}, "count": 0, "note": lspRefusal(lang)}, nil
	}
	client := t.clientFor(lang)
	if client == nil {
		return map[string]any{
			"diagnostics": []Diagnostic{}, "count": 0,
			"note": fmt.Sprintf("no language server available for %s (install %s)", lang, defaultServerName(lang)),
		}, nil
	}

	diags, derr := client.Diagnostics(file)
	if errors.Is(derr, ErrNoReportYet) {
		return map[string]any{"diagnostics": []Diagnostic{}, "count": 0, "pending": true,
			"note": "the language server hasn't reported on this file yet (it may still be loading the workspace); check again in a moment"}, nil
	}
	if derr != nil {
		return nil, derr
	}
	return map[string]any{"diagnostics": diags, "count": len(diags)}, nil
}

// open checks that params["file"] may be read by a language server: inside
// the workspace, no network path, not protected state.
func (t *LSPDiagnosticsTool) open(params map[string]any) (string, error) {
	file, err := strParam(params, "file")
	if err != nil {
		return "", err
	}
	if file, err = t.resolve(file); err != nil {
		return "", err
	}
	if isUNCPath(file) {
		return "", networkPathError(file)
	}
	if err := readProtected(readGuard(), file); err != nil {
		return "", err
	}
	return file, nil
}

const (
	// maxLocations bounds the references a query returns.
	maxLocations = 100
	// maxHover bounds a hover answer.
	maxHover = 4000
)

// Navigate answers a definition, references or hover query at params file,
// line and col (both counted from 1). Only locations inside the workspace
// and outside protected state are shown; the others are counted.
func (t *LSPDiagnosticsTool) Navigate(params map[string]any) (map[string]any, error) {
	file, err := t.open(params)
	if err != nil {
		return nil, err
	}
	what, _ := params["what"].(string)
	if what != "definition" && what != "references" && what != "hover" {
		return nil, errors.New("agents: what must be definition, references or hover")
	}
	line, col := intParam(params, "line"), intParam(params, "col")
	if line < 1 || col < 1 {
		return nil, errors.New("agents: line and col are required, counting from 1")
	}
	none := func(note string) map[string]any {
		return map[string]any{"locations": []Location{}, "count": 0, "note": note}
	}
	lang := languageForFile(file)
	if lang == "" {
		return none("unsupported file type"), nil
	}
	if !lspMayStart(lang) {
		return none(lspRefusal(lang)), nil
	}
	client := t.clientFor(lang)
	if client == nil {
		return none(fmt.Sprintf("no language server available for %s (install %s)", lang, defaultServerName(lang))), nil
	}
	if what == "hover" {
		text, err := client.Hover(file, line, col)
		if err != nil {
			return nil, err
		}
		if len(text) > maxHover {
			text = strings.ToValidUTF8(text[:maxHover], "") + "…"
		}
		return map[string]any{"hover": text}, nil
	}
	var locs []Location
	if what == "references" {
		if locs, err = client.References(file, line, col); err != nil {
			return nil, err
		}
	} else {
		d, err := client.Definition(file, line, col)
		if err != nil {
			return nil, err
		}
		if d != nil {
			locs = []Location{*d}
		}
	}
	shown, hidden := t.confineLocations(locs)
	out := map[string]any{"locations": shown, "count": len(shown)}
	if hidden > 0 {
		out["hidden"] = hidden
		out["note"] = fmt.Sprintf("%d result(s) outside the workspace aren't shown", hidden)
	}
	return out, nil
}

// confineLocations keeps the locations a read tool may show, with paths
// relative to the workspace, and counts the rest.
func (t *LSPDiagnosticsTool) confineLocations(locs []Location) ([]Location, int) {
	guard := readGuard()
	shown, hidden := []Location{}, 0
	root := t.WorkDir
	if r, err := resolvePrefix(root); err == nil {
		root = r
	}
	for _, l := range locs {
		p, err := t.resolve(l.File)
		if err != nil || isUNCPath(p) || readProtected(guard, p) != nil || len(shown) >= maxLocations {
			hidden++
			continue
		}
		if r, rerr := resolvePrefix(p); rerr == nil {
			p = r
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			hidden++
			continue
		}
		l.File = filepath.ToSlash(rel)
		shown = append(shown, l)
	}
	return shown, hidden
}

func intParam(params map[string]any, name string) int {
	switch v := params[name].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

// LSPNavigateTool is lsp_navigate: definition, references and hover from the
// language server, read-only. It shares the diagnostics tool's servers and
// its confinement.
type LSPNavigateTool struct{ Servers *LSPDiagnosticsTool }

// Name returns the tool name.
func (LSPNavigateTool) Name() string { return "lsp_navigate" }

// Description returns a human-readable summary.
func (LSPNavigateTool) Description() string {
	return "Find where a symbol is defined or used, or read its documentation, through the language server (read-only, no approval)"
}

// Execute runs the query.
func (t LSPNavigateTool) Execute(_ context.Context, params map[string]any) (any, error) {
	return t.Servers.Navigate(params)
}

// resolve makes file absolute against WorkDir and keeps it inside WorkDir
// (symlinks included). Relative paths used to resolve against the process's
// working directory, and absolute ones could name any file.
func (t *LSPDiagnosticsTool) resolve(file string) (string, error) {
	if t.WorkDir == "" {
		return filepath.Abs(file)
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(t.WorkDir, file)
	}
	return containInTrustedRoot(t.WorkDir, file)
}

// clientFor returns (lazily starting) the LSP client for a language, or nil
// when the server is unavailable. The nil result is cached so a missing server
// is not re-probed on every call.
func (t *LSPDiagnosticsTool) clientFor(lang string) *LSPClient {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.clients == nil {
		t.clients = make(map[string]*LSPClient)
	}
	if c, tried := t.clients[lang]; tried {
		return c
	}
	c, err := NewLSPClient(LSPConfig{Language: lang, WorkDir: t.WorkDir})
	if err != nil {
		c = nil // start failed; treat as unavailable
	}
	t.clients[lang] = c // cache result (including nil) so we don't re-probe
	return c
}

// Close shuts down all started LSP clients.
func (t *LSPDiagnosticsTool) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.clients {
		if c != nil {
			_ = c.Close()
		}
	}
	t.clients = nil
}

// languageForFile maps a file extension to an LSP language id, or "" when
// unsupported.
func languageForFile(file string) string {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".ts", ".tsx", ".js", ".jsx":
		return "typescript"
	case ".rs":
		return "rust"
	default:
		return ""
	}
}

// defaultServerName returns the conventional server binary name for a language.
func defaultServerName(lang string) string {
	if cmd := DefaultLSPServers[lang]; len(cmd) > 0 {
		return cmd[0]
	}
	return "the language server"
}
