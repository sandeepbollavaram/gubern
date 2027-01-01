package agents

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// envelopePathParams are the arguments of the file tools that name a path
// an action writes, moves, deletes or runs in.
var envelopePathParams = []string{"path", "from", "to", "cwd", "dir", "directory", "destination", "target", "file"}

// envelopePathMandatory reports whether a side-effecting call inside an L3
// or L4 envelope touches a path the envelope doesn't cover, so a person
// must approve it (fifth E3 review, R5-1 and R5-2). An envelope authorizes
// operations in its workspace, not anywhere on the machine, and never on
// paths that run as code on a later action (.git config and hooks, hook
// folders, the config file): a write there would turn "write a file" into
// "run a command" with nobody asked.
//
// The workspace is the grant's, else the run's, else the folder the run's
// tools work in (workDir). With none, any path a call names asks (there is
// nothing to confine it to). A path that can't be read from the arguments
// (an unknown shape) doesn't widen anything: the tool still resolves it
// inside its own configured root, and D18 refuses protected paths in every
// tool.
func envelopePathMandatory(ctx context.Context, g *agentevents.Grant, workDir, name string, params map[string]any) bool {
	ws := g.Workspace
	if ws == "" {
		ws = agentevents.WorkspaceFrom(ctx)
	}
	if ws == "" {
		ws = workDir
	}
	var paths []string
	for _, k := range envelopePathParams {
		if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
			paths = append(paths, v)
		}
	}
	// A rename's new name sits next to the old path.
	if nn, ok := params["new_name"].(string); ok && nn != "" {
		base, _ := params["path"].(string)
		paths = append(paths, filepath.Join(filepath.Dir(base), nn))
		if strings.ContainsAny(nn, `/\`) || nn == ".." {
			return true
		}
	}
	if name == "apply_patch" {
		patch, _ := params["patch"].(string)
		files, err := parseUnifiedDiff(patch)
		if err != nil {
			return true // the tool will refuse it too; never run it unasked
		}
		for _, f := range files {
			paths = append(paths, f.path)
		}
	}
	for _, p := range paths {
		if !insideEnvelope(ws, p) {
			return true
		}
	}
	return false
}

// insideEnvelope reports whether p (relative paths against ws) is inside
// the workspace ws, after links, and isn't a sensitive path.
func insideEnvelope(ws, p string) bool {
	if ws == "" || isUNCPath(p) {
		return false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(ws, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	if pathIsSensitive(abs) {
		return false
	}
	root, err := filepath.Abs(ws)
	if err != nil {
		return false
	}
	// Compared after links (symlinks and, on Windows, junctions and other
	// reparse points) on both sides: a link inside the workspace that points
	// out is outside. A side that can't be resolved is outside too.
	realRoot, err := resolvePrefix(root)
	if err != nil {
		return false
	}
	realAbs, err := resolvePrefix(abs)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realRoot, realAbs)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}
