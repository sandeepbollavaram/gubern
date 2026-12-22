package agents

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/pathguard"
)

// The protected Gubern system boundary (decision D18, R3 G-15). Ordinary
// agent file tools (write, edit, create, move, rename, delete, patch, undo)
// can never change Gubern's own state: its active configuration, its
// executable, and its data directories (key store, identities, approvals,
// audit log). Approval doesn't lift this; reading stays possible. Changes to
// these go only through Gubern's authenticated maintenance path.
//
// internal/cmd sets the paths once at startup (SetProtectedSystemPaths).

var protectedSystem struct {
	mu    sync.RWMutex
	paths []string // canonical form (pathguard.CanonicalAll)
}

// SetProtectedSystemPaths sets the files and directories ordinary agent file
// tools may never change. Paths are canonicalised (links and junctions
// resolved, case folded on Windows; see internal/pathguard) so a link or an
// alias can't get around them.
func SetProtectedSystemPaths(paths []string) {
	out := pathguard.CanonicalAll(paths)
	protectedSystem.mu.Lock()
	protectedSystem.paths = out
	protectedSystem.mu.Unlock()
}

func protectedSystemPaths() []string {
	protectedSystem.mu.RLock()
	defer protectedSystem.mu.RUnlock()
	return protectedSystem.paths
}

// isProtectedSystemPath reports whether p is, or lies inside, a protected
// Gubern path, under any spelling: pathguard refuses device-namespace and
// stream spellings, resolves junctions and short names, and compares file
// identity, so a hard link to a protected file counts too (E3 review F1,
// F10).
func isProtectedSystemPath(p string) bool {
	return pathguard.Covers(protectedSystemPaths(), p)
}

// isProtectedSystemAncestor reports whether p is a folder that holds a
// protected Gubern path: deleting or moving it would take Gubern's config
// or state with it, and approval doesn't lift D18 (E3 review F3).
func isProtectedSystemAncestor(p string) bool {
	return pathguard.CoversOrContains(protectedSystemPaths(), p)
}

// protectedPathError is the refusal for a write to a protected path. It is
// ErrDangerousAction for callers (errors.Is), with a message that says what
// kind of protection applies: Gubern's own files (decision D18) or the
// operating system's.
func protectedPathError(p string) error {
	return protectedErr{path: p, system: isProtectedSystemAncestor(p), spelling: pathguard.CheckSpelling(p) != nil}
}

type protectedErr struct {
	path     string
	system   bool
	spelling bool
}

func (e protectedErr) Error() string {
	if e.spelling {
		return fmt.Sprintf("agents: %q uses a path form agent file tools don't accept (a device path such as \\\\?\\, an alternate data stream, or a network path back to this computer); use the plain path", e.path)
	}
	if e.system {
		return fmt.Sprintf("agents: %q is, or holds, one of Gubern's own protected files (its configuration, executable or state): agents can read it, but it changes only on the computer itself (decision D18)", e.path)
	}
	return fmt.Sprintf("%v: %q is a protected system path", ErrDangerousAction, e.path)
}

func (e protectedErr) Is(target error) bool { return target == ErrDangerousAction }

// --- reads (INV-6; second E3 review, R2-2) ----------------------------------

// The model's read tools (read_file, list_directory, search_files,
// find_files, lsp_diagnostics) run with no approval, and what they return
// goes into the model's context and on to the model provider. Secrets never
// go there (INV-6), so they may not open anything in Gubern's protected
// state directories: the key store, the master key, the owner's raw API key
// (tui-key), the identity, approval and autonomy databases, the presence
// store, the audit log and its key. They are the same directories PC files
// never serves (internal/cmd pcFilesProtected). The protected FILES, the
// active configuration and the executable, stay readable (D18), and so does
// everything else; a folder named ".secrets" anywhere is refused too, as PC
// files does.

// errProtectedRead is the refusal for a read of protected state.
type errProtectedRead string

func (e errProtectedRead) Error() string {
	return fmt.Sprintf("agents: %q is in Gubern's protected state (keys, identities, approvals, audit): agent tools can't read it; secrets never go to the model", string(e))
}

func (e errProtectedRead) Is(target error) bool { return target == ErrDangerousAction }

// readGuard is the read check for the current protected set.
func readGuard() *pathguard.ReadGuard { return pathguard.NewReadGuard(protectedSystemPaths()) }

// throughSecretsFolder reports whether p, as written or resolved, passes
// through a folder named ".secrets".
func throughSecretsFolder(p string) bool {
	if secretsInName(p) {
		return true
	}
	if c, err := pathguard.Canonical(p); err == nil {
		return secretsInName(c)
	}
	return false
}

// readProtected returns the refusal when p may not be read, else nil.
func readProtected(g *pathguard.ReadGuard, p string) error {
	if throughSecretsFolder(p) || g.Denied(p) {
		return errProtectedRead(p)
	}
	return nil
}

// --- writes (second E3 review, R2-10) --------------------------------------

// writeGuarded writes a file for an agent tool. pathguard.WriteFile checks
// the file the open actually reached (its final path and identity) against
// the protected set before writing, so a junction swapped after the tool's
// own isProtectedPath check can't steer the write into Gubern's state.
func writeGuarded(abs string, data []byte) error {
	err := pathguard.WriteFile(protectedSystemPaths(), abs, data)
	if errors.Is(err, pathguard.ErrProtected) {
		return fmt.Errorf("%w (%v)", protectedPathError(abs), err)
	}
	return err
}

// secretsInName is the text-only part of throughSecretsFolder, for the
// entries of a walk whose root was checked in full.
func secretsInName(s string) bool {
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.EqualFold(strings.TrimRight(part, ". "), ".secrets") {
			return true
		}
	}
	return false
}
