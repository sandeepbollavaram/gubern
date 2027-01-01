// Package pcfiles gives the owner's devices access to this computer's files
// (owner decision D-FILES1, 2026-11-14: "everything, read and write").
//
// It is OFF by default. The owner turns it on at the PC, read-only or read
// and write; a phone can only turn it off. While it is on, every drive and
// folder is reachable except Gubern's own state (its data and config
// directories: keys, the audit log, approvals, identities) and any folder
// named ".secrets". Only plain drive paths are accepted (no device, UNC or
// stream spellings), and paths are resolved through symlinks, junctions and
// short names, and compared by file identity, before that check, so another
// name for a protected place cannot reach it (internal/pathguard; E3 review
// F2). Every operation is audited by the caller (the API).
package pcfiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/pathguard"
)

// Mode is how far access goes.
type Mode string

const (
	Off   Mode = "off"
	Read  Mode = "read"
	Write Mode = "write" // read and write
)

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool { return m == Off || m == Read || m == Write }

// Limits.
const (
	MaxRead  = 200 << 20 // a download
	MaxWrite = 50 << 20  // an upload or save
	MaxList  = 5000      // entries returned for one folder
)

// Errors.
var (
	ErrOff       = errors.New("pcfiles: PC file access is off")
	ErrReadOnly  = errors.New("pcfiles: PC file access is read-only")
	ErrProtected = errors.New("pcfiles: this location is protected")
	ErrPath      = errors.New("pcfiles: path must be absolute")
	ErrNotFound  = errors.New("pcfiles: not found")
	ErrExists    = errors.New("pcfiles: already exists")
	ErrTooLarge  = errors.New("pcfiles: too large")
	ErrNotEmpty  = errors.New("pcfiles: folder is not empty")
	ErrIsDir     = errors.New("pcfiles: is a folder")
	ErrNotDir    = errors.New("pcfiles: is not a folder")
)

// Policy is the switch's state.
type Policy struct {
	Mode        Mode      `json:"mode"`
	PrincipalID string    `json:"principal_id,omitempty"`
	Since       time.Time `json:"since,omitzero"`
	ChangedBy   string    `json:"changed_by,omitempty"`
	ChangedVia  string    `json:"changed_via,omitempty"`
}

// Entry is one item in a folder.
type Entry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Hidden   bool      `json:"hidden,omitempty"`
	// Protected entries are listed (so the tree is honest) but can't be
	// opened.
	Protected bool `json:"protected,omitempty"`
}

// Root is a starting point: a drive, or the home folder.
type Root struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"` // drive, home
}

// Access is the persisted switch plus the file operations it gates.
type Access struct {
	path    string
	protect []string // canonical protected directories (pathguard.CanonicalAll)

	mu sync.Mutex
	p  Policy
	// writeProtected may be read but never changed here (decision D18:
	// the active configuration and Gubern's executable).
	writeProtected []string
}

// SetWriteProtected sets files and directories that PC file access may read
// but never write, rename, move or delete (decision D18: Gubern's active
// configuration and executable change only through its maintenance path).
func (a *Access) SetWriteProtected(paths []string) {
	out := pathguard.CanonicalAll(paths)
	a.mu.Lock()
	a.writeProtected = out
	a.mu.Unlock()
}

// resolveWrite is resolve for an operation that changes path. It also
// refuses a folder that holds a protected or write-protected path: renaming
// it would move Gubern's config or data away (E3 review F3).
func (a *Access) resolveWrite(path string) (string, error) {
	p, err := a.resolve(path)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	wp := a.writeProtected
	a.mu.Unlock()
	if pathguard.CoversOrContains(wp, p) || pathguard.CoversOrContains(a.protect, p) {
		return "", ErrProtected
	}
	return p, nil
}

// Open loads the switch from path (missing: off) and protects the given
// directories (Gubern's data and config dirs). An unreadable or invalid
// file is an error, never a silent "on".
func Open(path string, protect []string) (*Access, error) {
	a := &Access{path: path, p: Policy{Mode: Off}, protect: pathguard.CanonicalAll(protect)}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return a, nil
	case err != nil:
		return nil, fmt.Errorf("pcfiles: reading %s: %w", path, err)
	}
	var p Policy
	if err := json.Unmarshal(b, &p); err != nil || !p.Mode.Valid() {
		return nil, fmt.Errorf("pcfiles: %s is not valid", path)
	}
	if p.Mode != Off && p.PrincipalID == "" {
		return nil, fmt.Errorf("pcfiles: %s is on without an owner", path)
	}
	a.p = p
	return a, nil
}

// Get returns the policy.
func (a *Access) Get() Policy {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.p
}

// Set changes the mode and persists it.
func (a *Access) Set(mode Mode, principal, via string) (Policy, error) {
	if !mode.Valid() {
		return a.Get(), fmt.Errorf("pcfiles: unknown mode %q", mode)
	}
	if mode != Off && principal == "" {
		return a.Get(), errors.New("pcfiles: turning it on needs the owner's principal")
	}
	next := Policy{Mode: mode, Since: time.Now().UTC(), ChangedBy: principal, ChangedVia: via}
	if mode != Off {
		next.PrincipalID = principal
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return a.Get(), err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path != "" {
		if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
			return a.p, err
		}
		tmp := a.path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return a.p, err
		}
		if err := os.Rename(tmp, a.path); err != nil {
			_ = os.Remove(tmp)
			return a.p, err
		}
	}
	a.p = next
	return next, nil
}

func (a *Access) need(write bool) error {
	switch a.Get().Mode {
	case Off:
		return ErrOff
	case Read:
		if write {
			return ErrReadOnly
		}
	}
	return nil
}

// Roots lists the drives (Windows) or "/" (elsewhere), and the home folder.
func (a *Access) Roots() ([]Root, error) {
	if err := a.need(false); err != nil {
		return nil, err
	}
	var out []Root
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, Root{Name: "Home", Path: home, Kind: "home"})
	}
	if runtime.GOOS == "windows" {
		for c := 'A'; c <= 'Z'; c++ {
			d := string(c) + `:\`
			if _, err := os.Stat(d); err == nil {
				out = append(out, Root{Name: string(c) + ":", Path: d, Kind: "drive"})
			}
		}
	} else {
		out = append(out, Root{Name: "/", Path: "/", Kind: "drive"})
	}
	return out, nil
}

// List returns a folder's entries: folders first, then by name.
func (a *Access) List(dir string) ([]Entry, string, error) {
	if err := a.need(false); err != nil {
		return nil, "", err
	}
	p, err := a.resolve(dir)
	if err != nil {
		return nil, "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, "", notFound(err)
	}
	if !st.IsDir() {
		return nil, "", ErrNotDir
	}
	des, err := os.ReadDir(p)
	if err != nil && len(des) == 0 {
		return nil, "", fmt.Errorf("pcfiles: %w", err)
	}
	out := make([]Entry, 0, len(des))
	for _, de := range des {
		full := filepath.Join(p, de.Name())
		e := Entry{Name: de.Name(), Path: full, Dir: de.IsDir(), Hidden: strings.HasPrefix(de.Name(), ".")}
		if info, err := de.Info(); err == nil {
			e.Modified = info.ModTime()
			if !e.Dir {
				e.Size = info.Size()
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				if t, err := os.Stat(full); err == nil {
					e.Dir = t.IsDir()
				}
			}
		}
		e.Protected = a.protectedName(full)
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	if len(out) > MaxList {
		out = out[:MaxList]
	}
	return out, p, nil
}

// OpenFile opens a file for reading (the caller closes it).
func (a *Access) OpenFile(path string) (*os.File, fs.FileInfo, error) {
	if err := a.need(false); err != nil {
		return nil, nil, err
	}
	p, err := a.resolve(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, notFound(err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if st.IsDir() {
		_ = f.Close()
		return nil, nil, ErrIsDir
	}
	if st.Size() > MaxRead {
		_ = f.Close()
		return nil, nil, ErrTooLarge
	}
	return f, st, nil
}

// WriteFile writes r to path (at most MaxWrite bytes) through a temporary
// file and a rename, so a failed upload never leaves half a file. An
// existing file is replaced only when overwrite is set.
func (a *Access) WriteFile(path string, r io.Reader, overwrite bool) (int64, string, error) {
	if err := a.need(true); err != nil {
		return 0, "", err
	}
	p, err := a.resolveWrite(path)
	if err != nil {
		return 0, "", err
	}
	if st, err := os.Stat(p); err == nil {
		if st.IsDir() {
			return 0, "", ErrIsDir
		}
		if !overwrite {
			return 0, "", ErrExists
		}
	}
	dir := filepath.Dir(p)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return 0, "", ErrNotFound
	}
	tmp, err := os.CreateTemp(dir, ".gubern-upload-*")
	if err != nil {
		return 0, "", fmt.Errorf("pcfiles: %w", err)
	}
	n, err := io.Copy(tmp, io.LimitReader(r, MaxWrite+1))
	cerr := tmp.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && n > MaxWrite {
		err = ErrTooLarge
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return 0, "", err
	}
	return n, p, nil
}

// Mkdir creates a folder (its parent must exist).
func (a *Access) Mkdir(path string) (string, error) {
	if err := a.need(true); err != nil {
		return "", err
	}
	p, err := a.resolveWrite(path)
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", ErrExists
		}
		return "", notFound(err)
	}
	return p, nil
}

// Rename moves from to to; to must not exist.
func (a *Access) Rename(from, to string) (string, string, error) {
	if err := a.need(true); err != nil {
		return "", "", err
	}
	f, err := a.resolveWrite(from)
	if err != nil {
		return "", "", err
	}
	t, err := a.resolveWrite(to)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(f); err != nil {
		return "", "", notFound(err)
	}
	if _, err := os.Lstat(t); err == nil {
		return "", "", ErrExists
	}
	if err := os.Rename(f, t); err != nil {
		return "", "", fmt.Errorf("pcfiles: %w", err)
	}
	return f, t, nil
}

// Delete removes a file or an empty folder. A folder with anything in it is
// refused: no recursive deletes from a phone.
func (a *Access) Delete(path string) (string, error) {
	if err := a.need(true); err != nil {
		return "", err
	}
	p, err := a.resolveWrite(path)
	if err != nil {
		return "", err
	}
	st, err := os.Lstat(p)
	if err != nil {
		return "", notFound(err)
	}
	if st.IsDir() {
		des, err := os.ReadDir(p)
		if err != nil {
			return "", fmt.Errorf("pcfiles: %w", err)
		}
		if len(des) > 0 {
			return "", ErrNotEmpty
		}
	}
	if isRoot(p) {
		return "", ErrProtected
	}
	if err := os.Remove(p); err != nil {
		return "", fmt.Errorf("pcfiles: %w", err)
	}
	return p, nil
}

// resolve checks that path is a plain absolute path (on Windows a drive
// path, X:\...: never a device path, a UNC path or an alternate data
// stream), cleans it, and refuses protected locations, resolved through
// links, junctions and short names and compared by file identity
// (pathguard.Covers), so no second name of a protected place gets in.
func (a *Access) resolve(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || !pathguard.PlainAbs(path) {
		return "", ErrPath
	}
	p := filepath.Clean(path)
	if a.protected(p) {
		return "", ErrProtected
	}
	return p, nil
}

// protected is the full check for a path about to be opened or changed.
func (a *Access) protected(p string) bool {
	return a.secretsName(p) || pathguard.Covers(a.protect, p)
}

// protectedName is the name-only check, for marking entries while listing
// or walking a folder (see pathguard.TextCovers).
func (a *Access) protectedName(p string) bool {
	return a.secretsName(p) || pathguard.TextCovers(a.protect, p)
}

// secretsName reports whether p, as written or resolved, passes through a
// folder named ".secrets".
func (a *Access) secretsName(p string) bool {
	c, err := pathguard.Canonical(p)
	if err != nil {
		return true
	}
	for _, s := range []string{p, c} {
		for _, part := range strings.Split(s, string(filepath.Separator)) {
			if strings.EqualFold(strings.TrimRight(part, ". "), ".secrets") {
				return true
			}
		}
	}
	return false
}

func isRoot(p string) bool { return filepath.Dir(p) == p }

func notFound(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return fmt.Errorf("pcfiles: %w", err)
}

// Hit is one search result: a file or folder whose name matches, or a text
// file whose contents match (Line and Snippet set).
type Hit struct {
	Entry
	Line    int    `json:"line,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

// SearchLimits bounds one search, so a search of a whole drive can't run
// away with the server.
type SearchLimits struct {
	MaxHits    int           // results returned
	MaxVisited int           // files and folders looked at
	MaxContent int64         // largest file whose contents are searched
	Budget     time.Duration // wall-clock time
}

// DefaultSearchLimits suits a phone waiting for an answer.
var DefaultSearchLimits = SearchLimits{MaxHits: 200, MaxVisited: 50_000, MaxContent: 1 << 20, Budget: 6 * time.Second}

// skipDirs are folders a search doesn't descend into (they're huge and
// rarely what a person looks for); searching from inside one still works.
var skipDirs = map[string]bool{"node_modules": true, ".git": true, "$recycle.bin": true, "system volume information": true, "windows": true, "appdata": true}

// Search walks root for names containing q (case-insensitive) and, when
// content is set, text files containing q. It reports whether a limit cut
// it short. Protected locations are skipped silently.
func (a *Access) Search(root, q string, content bool, lim SearchLimits) ([]Hit, bool, error) {
	if err := a.need(false); err != nil {
		return nil, false, err
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, false, nil
	}
	start, err := a.resolve(root)
	if err != nil {
		return nil, false, err
	}
	if st, err := os.Stat(start); err != nil {
		return nil, false, notFound(err)
	} else if !st.IsDir() {
		return nil, false, ErrNotDir
	}
	needle := strings.ToLower(q)
	deadline := time.Now().Add(lim.Budget)
	var hits []Hit
	visited := 0
	cut := false
	stop := errors.New("stop")
	walkErr := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		visited++
		if visited > lim.MaxVisited || len(hits) >= lim.MaxHits || time.Now().After(deadline) {
			cut = true
			return stop
		}
		if p != start {
			if a.protectedName(p) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() && skipDirs[strings.ToLower(d.Name())] {
				return fs.SkipDir
			}
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow links during a walk
		}
		name := d.Name()
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		e := Entry{Name: name, Path: p, Dir: d.IsDir(), Modified: info.ModTime(), Hidden: strings.HasPrefix(name, ".")}
		if !e.Dir {
			e.Size = info.Size()
		}
		if p != start && strings.Contains(strings.ToLower(name), needle) {
			hits = append(hits, Hit{Entry: e})
			return nil
		}
		// Reading contents gets the full check: a hard link elsewhere to a
		// protected file is the same file.
		if content && !e.Dir && e.Size > 0 && e.Size <= lim.MaxContent && looksText(name) && !a.protected(p) {
			if line, snip, ok := grepFile(p, needle); ok {
				hits = append(hits, Hit{Entry: e, Line: line, Snippet: snip})
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, stop) {
		return hits, cut, fmt.Errorf("pcfiles: %w", walkErr)
	}
	return hits, cut, nil
}

var textExt = map[string]bool{
	".txt": true, ".md": true, ".json": true, ".yaml": true, ".yml": true, ".toml": true, ".cue": true, ".go": true, ".ts": true, ".tsx": true,
	".js": true, ".jsx": true, ".py": true, ".dart": true, ".rs": true, ".java": true, ".c": true, ".h": true, ".cpp": true, ".cs": true,
	".sh": true, ".ps1": true, ".bat": true, ".ini": true, ".cfg": true, ".conf": true, ".log": true, ".csv": true, ".xml": true,
	".html": true, ".css": true, ".sql": true, ".kt": true, ".swift": true, ".rb": true, ".php": true,
}

func looksText(name string) bool { return textExt[strings.ToLower(filepath.Ext(name))] }

// grepFile finds the first line of p containing needle (lowercase) and
// returns its number and a trimmed snippet.
func grepFile(p, needle string) (int, string, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0, "", false
	}
	for i, line := range strings.Split(string(b), "\n") {
		low := strings.ToLower(line)
		at := strings.Index(low, needle)
		if at < 0 {
			continue
		}
		from := max(0, at-50)
		to := min(len(line), at+len(needle)+70)
		snip := strings.TrimSpace(line[from:to])
		if from > 0 {
			snip = "…" + snip
		}
		if to < len(line) {
			snip += "…"
		}
		return i + 1, snip, true
	}
	return 0, "", false
}

// WorkFolder checks that path is a folder an agent may be pointed at from a
// device: read-and-write access is on, it exists, and it isn't protected.
// It returns the cleaned path.
func (a *Access) WorkFolder(path string) (string, error) {
	if err := a.need(true); err != nil {
		return "", err
	}
	p, err := a.resolve(path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", notFound(err)
	}
	if !st.IsDir() {
		return "", ErrNotDir
	}
	return p, nil
}
