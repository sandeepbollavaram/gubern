// Package pathguard decides whether a path names one of a set of protected
// files or directories, however the path is spelled.
//
// Both Gubern's protected system boundary for agent file tools (decision
// D18, internal/agents) and PC file access from a device (internal/pcfiles)
// use it, so the two can't disagree about what a path means. A text compare
// of cleaned paths is not enough (E3 review, findings F1, F2, F10): on
// Windows one file has many names. pathguard therefore
//
//   - refuses spellings it can't reason about: the device namespaces
//     (\\?\, \\.\, \??\), alternate data streams (any ':' after the drive),
//     and UNC paths back to this computer (\\localhost\c$\...);
//   - trims the trailing dots and spaces Windows ignores in each element;
//   - resolves the nearest existing ancestor to its final path, through
//     symlinks, directory junctions, 8.3 short names and substituted drives
//     (GetFinalPathNameByHandle on Windows, EvalSymlinks elsewhere), and
//     follows a link that can't be opened by its stored target;
//   - folds case on Windows;
//   - and compares file identity (os.SameFile) with the protected paths, so
//     a hard link, or any alias the text form missed, is still caught.
//
// Anything it can't canonicalise is reported as protected: callers fail
// closed. Covers is a check, not a lock: a path changed by another process
// between the check and the write is outside what it can see. WriteFile
// closes that gap for writes by checking the open handle's final path
// before writing; ReadGuard is the matching rule for read-only tools.
package pathguard

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrSpelling is returned for a path form pathguard refuses to reason about.
var ErrSpelling = errors.New("pathguard: this path form is not accepted")

// maxLinkDepth bounds how many unopenable links Canonical follows by their
// stored target (a loop of dangling links ends here).
const maxLinkDepth = 32

// maxIdentityWalk bounds the walk of a protected directory that looks for a
// second name of a hard-linked file. A directory larger than this counts as
// a match: the answer is unknown, so the write is refused.
const maxIdentityWalk = 20000

// Canonical returns the comparison form of p: absolute, clean, resolved
// through links and junctions where it exists, case-folded on Windows. It
// returns an error wrapping ErrSpelling for a refused spelling.
func Canonical(p string) (string, error) {
	if err := CheckSpelling(p); err != nil {
		return "", err
	}
	p = trimElements(p)
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	out, err := resolveExisting(filepath.Clean(abs), 0)
	if err != nil {
		return "", err
	}
	// A final path can come back as a UNC path to this computer (a link
	// whose target is \\host\D$\...): map it to its drive form, or refuse
	// it (second E3 review, R2-1).
	if out, err = localFromUNC(out); err != nil {
		return "", err
	}
	return fold(out), nil
}

// Resolve returns p absolute and clean, with its longest existing prefix
// resolved to its final path (through symlinks, directory junctions and
// every other reparse point Windows can open, 8.3 short names and
// substituted drives) and the rest appended as written. Unlike Canonical it
// keeps the case and the spelling of the tail, so the result can still be
// opened and shown. filepath.EvalSymlinks can't stand in for it on Windows:
// since Go 1.23 it treats a junction as an irregular file and returns it
// unresolved (sixth E3 review, R6-1). A reparse point that can't be opened
// or read, or a final path that is a share on this computer, is an error:
// callers fail closed.
func Resolve(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: %q contains a NUL byte", ErrSpelling, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	out, err := resolveExisting(filepath.Clean(abs), 0)
	if err != nil {
		return "", err
	}
	return localFromUNC(out)
}

// CanonicalAll canonicalises a protected set. An entry that can't be
// canonicalised is kept in its cleaned, case-folded text form, so it is
// still protected by name.
func CanonicalAll(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		c, err := Canonical(p)
		if err != nil {
			c = fold(filepath.Clean(p))
		}
		out = append(out, c)
	}
	return out
}

// Covers reports whether p is, or lies inside, one of protected (canonical
// forms, from CanonicalAll), or is the same file or directory as one of them
// under another name (a hard link, an alias). A path that can't be
// canonicalised is covered: callers fail closed.
func Covers(protected []string, p string) bool {
	if len(protected) == 0 || strings.TrimSpace(p) == "" {
		return false
	}
	c, err := Canonical(p)
	if err != nil {
		return true
	}
	for _, base := range protected {
		if Within(c, base) {
			return true
		}
	}
	return sameAsProtected(protected, c) || underProtectedDir(statDirs(protected), c, nil)
}

// CoversOrContains is Covers, and also true when p is an ancestor of a
// protected path: deleting or moving p would take the protected path with
// it (E3 review F3).
func CoversOrContains(protected []string, p string) bool {
	if len(protected) == 0 || strings.TrimSpace(p) == "" {
		return false
	}
	if Covers(protected, p) {
		return true
	}
	c, err := Canonical(p)
	if err != nil {
		return true
	}
	for _, base := range protected {
		if Within(base, c) {
			return true
		}
	}
	// By identity: p may be another name for a directory above a
	// protected path.
	st, err := os.Stat(c)
	if err != nil || !st.IsDir() {
		return false
	}
	for _, base := range protected {
		for a := filepath.Dir(base); ; a = filepath.Dir(a) {
			if ast, err := os.Stat(a); err == nil && os.SameFile(st, ast) {
				return true
			}
			if filepath.Dir(a) == a {
				break
			}
		}
	}
	return false
}

// TextCovers is the name-only part of Covers (no identity checks), for
// marking entries while listing or walking a folder, where a stat of every
// protected path per entry would be too slow. Operations that open or
// change a file use Covers.
func TextCovers(protected []string, p string) bool {
	if len(protected) == 0 || strings.TrimSpace(p) == "" {
		return false
	}
	c, err := Canonical(p)
	if err != nil {
		return true
	}
	for _, base := range protected {
		if Within(c, base) {
			return true
		}
	}
	return false
}

// Within reports whether p is dir or lies inside it. Both are canonical.
func Within(p, dir string) bool {
	if p == dir {
		return true
	}
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// resolveExisting resolves the nearest existing ancestor of p (p itself
// when it exists) to its final path and appends the rest.
func resolveExisting(p string, depth int) (string, error) {
	if depth > maxLinkDepth {
		return "", fmt.Errorf("%w: too many links resolving %s", ErrSpelling, p)
	}
	var rest []string
	cur := p
	for {
		if fi, err := os.Lstat(cur); err == nil {
			if r, rerr := finalPath(cur); rerr == nil {
				return joinRest(r, rest), nil
			}
			if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				// A link or junction that can't be opened (dangling, or no
				// access to its target): follow what it stores, since a
				// write may still create the target through it.
				t, lerr := os.Readlink(cur)
				if lerr != nil {
					return "", fmt.Errorf("%w: can't resolve the link %s: %v", ErrSpelling, cur, lerr)
				}
				t = stripDevicePrefix(t)
				if !filepath.IsAbs(t) {
					t = filepath.Join(filepath.Dir(cur), t)
				}
				return resolveExisting(filepath.Clean(joinRest(t, rest)), depth+1)
			}
			// It exists and is no link, but can't be opened (no access):
			// resolve the folder it is in instead, so a junction or link
			// higher up is still followed rather than kept as text.
			parent := filepath.Dir(cur)
			if parent == cur {
				return joinRest(cur, rest), nil
			}
			rest = append([]string{filepath.Base(cur)}, rest...)
			cur = parent
			continue
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return joinRest(cur, rest), nil
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

func joinRest(base string, rest []string) string {
	return filepath.Join(append([]string{base}, rest...)...)
}

func fold(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// sameAsProtected reports whether the existing file or directory c is one
// of the protected paths by identity, or, for a file with more than one
// name, the same file as anything inside a protected directory.
func sameAsProtected(protected []string, c string) bool {
	st, err := os.Stat(c)
	if err != nil {
		return false
	}
	var dirs []string
	for _, base := range protected {
		bst, err := os.Stat(base)
		if err != nil {
			continue
		}
		if os.SameFile(st, bst) {
			return true
		}
		if bst.IsDir() {
			dirs = append(dirs, base)
		}
	}
	if !st.Mode().IsRegular() || len(dirs) == 0 {
		return false
	}
	if n, ok := linkCount(c); ok && n <= 1 {
		return false
	}
	// A hard-linked file (or one whose link count can't be read): look for
	// its other name inside the protected directories.
	return foundInDirs(st, dirs)
}

// foundInDirs reports whether the file st has a name inside one of dirs
// (a bounded walk; too large to finish counts as found).
func foundInDirs(st os.FileInfo, dirs []string) bool {
	seen := 0
	for _, dir := range dirs {
		found := false
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			seen++
			if seen > maxIdentityWalk {
				found = true
				return filepath.SkipAll
			}
			if !d.Type().IsRegular() {
				return nil
			}
			// Lstat by path, not d.Info: on Windows only a stat by path
			// carries the file ID that os.SameFile compares.
			if fi, err := os.Lstat(p); err == nil && os.SameFile(st, fi) {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

// statDirs returns the protected entries that are existing directories,
// with their stat results.
func statDirs(protected []string) []dirInfo {
	var out []dirInfo
	for _, base := range protected {
		if st, err := os.Stat(base); err == nil && st.IsDir() {
			out = append(out, dirInfo{path: base, info: st})
		}
	}
	return out
}

type dirInfo struct {
	path string
	info os.FileInfo
}

// underProtectedDir reports whether c, or a folder above it, is one of the
// protected directories by identity: a new or existing file reached through
// another name for a protected directory (a UNC alias, a mount) whose text
// form no lookup turned back into the protected one (second E3 review,
// R2-1). memo, when not nil, caches the answer per folder across calls.
func underProtectedDir(dirs []dirInfo, c string, memo map[string]bool) bool {
	if len(dirs) == 0 {
		return false
	}
	for a := c; ; a = filepath.Dir(a) {
		same, ok := memo[a]
		if !ok {
			same = false
			if ast, err := os.Stat(a); err == nil && ast.IsDir() {
				for _, d := range dirs {
					if os.SameFile(ast, d.info) {
						same = true
						break
					}
				}
			}
			if memo != nil {
				memo[a] = same
			}
		}
		if same {
			return true
		}
		if filepath.Dir(a) == a {
			return false
		}
	}
}

// ReadGuard decides which paths read-only tools may not open: anything in
// a protected directory (Gubern's key store, master key, raw API key,
// identity, approval and autonomy databases, presence store, audit log and
// its key), by name or by identity. A protected FILE (the active
// configuration, the executable) stays readable: decision D18 protects it
// from change, and it holds no secrets (second E3 review, R2-2). Build one
// per operation with NewReadGuard; it caches what it learns about folders.
type ReadGuard struct {
	files     []string      // protected entries that are existing files
	fileInfos []os.FileInfo // their stat results
	dirs      []string      // the other entries: directories, or not there yet
	existing  []dirInfo     // the entries that are existing directories
	memo      map[string]bool
}

// NewReadGuard returns the read check for protected (canonical forms, from
// CanonicalAll).
func NewReadGuard(protected []string) *ReadGuard {
	g := &ReadGuard{memo: map[string]bool{}}
	for _, base := range protected {
		if strings.TrimSpace(base) == "" {
			continue
		}
		st, err := os.Stat(base)
		if err == nil && !st.IsDir() {
			g.files = append(g.files, base)
			g.fileInfos = append(g.fileInfos, st)
			continue
		}
		g.dirs = append(g.dirs, base)
		if err == nil {
			g.existing = append(g.existing, dirInfo{path: base, info: st})
		}
	}
	return g
}

// Denied reports whether p must not be read. A path that can't be
// canonicalised is denied: callers fail closed.
func (g *ReadGuard) Denied(p string) bool {
	if len(g.files)+len(g.dirs) == 0 || strings.TrimSpace(p) == "" {
		return false
	}
	c, err := Canonical(p)
	if err != nil {
		return true
	}
	for _, f := range g.files {
		if c == f {
			return false
		}
	}
	for _, d := range g.dirs {
		if Within(c, d) {
			return true
		}
	}
	st, err := os.Stat(c)
	if err != nil {
		return false // nothing there to read
	}
	for _, fi := range g.fileInfos {
		if os.SameFile(st, fi) {
			return false // another name for a readable protected file
		}
	}
	if underProtectedDir(g.existing, c, g.memo) {
		return true
	}
	if st.Mode().IsRegular() && len(g.existing) > 0 {
		if n, ok := linkCount(c); !ok || n > 1 {
			dirs := make([]string, len(g.existing))
			for i, d := range g.existing {
				dirs[i] = d.path
			}
			return foundInDirs(st, dirs)
		}
	}
	return false
}

// Overlaps reports whether root is, lies in, or holds a protected
// directory. A walk of a root that doesn't overlap, and that follows no
// links (filepath.WalkDir), meets protected data only as a hard link.
func (g *ReadGuard) Overlaps(root string) bool {
	c, err := Canonical(root)
	if err != nil {
		return true
	}
	for _, d := range g.dirs {
		if Within(c, d) || Within(d, c) {
			return true
		}
	}
	return underProtectedDir(g.existing, c, g.memo)
}

// ForWalk returns the check for the entries of a walk of root that follows
// no links (filepath.WalkDir, files opened through an os.Root on root).
// When root doesn't overlap the protected set, only a file with more than
// one name can reach protected data, so only those get the full check.
func (g *ReadGuard) ForWalk(root string) func(p string) bool {
	if g.Overlaps(root) {
		return g.Denied
	}
	if len(g.existing) == 0 {
		return func(string) bool { return false }
	}
	return func(p string) bool {
		if n, ok := linkCount(p); ok && n <= 1 {
			return false
		}
		return g.Denied(p)
	}
}

// ErrProtected is returned by WriteFile for a write that would land in a
// protected place.
var ErrProtected = errors.New("pathguard: the write lands in a protected place")

// WriteFile writes data to name (0644 for a new file) unless the file the
// write actually opens is covered by protected. Covers is checked first;
// then the file is opened WITHOUT truncating, following every link and
// junction as the write does, and the final path and identity of the open
// handle are checked again before a byte changes. A junction swapped between
// the check and the open (second E3 review, R2-10) therefore can't steer the
// write into a protected place; a file the open created there is removed
// through its handle. Folders created beforehand (MkdirAll) are outside
// this check.
func WriteFile(protected []string, name string, data []byte) error {
	if Covers(protected, name) {
		return fmt.Errorf("%w: %s", ErrProtected, name)
	}
	f, created, err := openNoTruncate(name)
	if err != nil {
		return err
	}
	final, ferr := handlePath(f)
	if ferr != nil || handleCovered(protected, final, f) {
		if created {
			removeCreated(f, final)
		}
		_ = f.Close()
		if ferr != nil {
			return fmt.Errorf("%w: can't tell where %s landed: %v", ErrProtected, name, ferr)
		}
		return fmt.Errorf("%w: %s opened %s", ErrProtected, name, final)
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// handleCovered is Covers for an open file: its final path (no links left
// to follow) by text, and its identity from the handle.
func handleCovered(protected []string, final string, f *os.File) bool {
	if len(protected) == 0 {
		return false
	}
	c := fold(filepath.Clean(final))
	for _, base := range protected {
		if Within(c, base) {
			return true
		}
	}
	st, err := f.Stat()
	if err != nil {
		return true
	}
	dirs := statDirs(protected)
	for _, base := range protected {
		if bst, err := os.Stat(base); err == nil && os.SameFile(st, bst) {
			return true
		}
	}
	if underProtectedDir(dirs, filepath.Dir(c), nil) {
		return true
	}
	if n, ok := handleLinkCount(f); (!ok || n > 1) && len(dirs) > 0 {
		paths := make([]string, len(dirs))
		for i, d := range dirs {
			paths[i] = d.path
		}
		return foundInDirs(st, paths)
	}
	return false
}

// ReadFile reads name unless the file the open actually reached is denied.
// Denied is checked first; then the open file's final path and identity
// are checked again before a byte is read, so a junction swapped after the
// first check can't hand protected data to the reader (R2-10, for reads).
func (g *ReadGuard) ReadFile(name string) ([]byte, error) {
	if g.Denied(name) {
		return nil, fmt.Errorf("%w: %s", ErrProtected, name)
	}
	f, err := os.Open(name) //nolint:gosec // checked here
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	final, err := handlePath(f)
	if err != nil {
		return nil, fmt.Errorf("%w: can't tell where %s landed: %v", ErrProtected, name, err)
	}
	if g.deniedHandle(final, f) {
		return nil, fmt.Errorf("%w: %s opened %s", ErrProtected, name, final)
	}
	return io.ReadAll(f)
}

// deniedHandle is Denied for an open file: its final path by text, and its
// identity from the handle.
func (g *ReadGuard) deniedHandle(final string, f *os.File) bool {
	if len(g.files)+len(g.dirs) == 0 {
		return false
	}
	c := fold(filepath.Clean(final))
	for _, p := range g.files {
		if c == p {
			return false
		}
	}
	for _, d := range g.dirs {
		if Within(c, d) {
			return true
		}
	}
	st, err := f.Stat()
	if err != nil {
		return true
	}
	for _, fi := range g.fileInfos {
		if os.SameFile(st, fi) {
			return false
		}
	}
	if underProtectedDir(g.existing, filepath.Dir(c), g.memo) {
		return true
	}
	if st.Mode().IsRegular() && len(g.existing) > 0 {
		if n, ok := handleLinkCount(f); !ok || n > 1 {
			dirs := make([]string, len(g.existing))
			for i, d := range g.existing {
				dirs[i] = d.path
			}
			return foundInDirs(st, dirs)
		}
	}
	return false
}
