package autonomy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// File triggers (E6 stage 2): an L4 automation can run when files in its
// workspace change. Watch is a path relative to the grant's workspace: a
// folder (every file under it), a file, or a glob of files in one folder
// ("reports/*.csv"). The watcher compares names, sizes and modification
// times only; it never reads a file, and nothing about the change reaches
// the model (the task is the one the person approved).

// Watch limits.
const (
	MaxWatchLen   = 256
	MaxWatchFiles = 5000 // files compared per check; beyond it the watch is refused
	maxWatchDepth = 8
)

// ErrWatchTooBig is a watched tree with more files than a check compares.
var ErrWatchTooBig = errors.New("autonomy: the watched path has too many files; watch a narrower folder")

// sensitiveWatch names folders and files that run as code or hold Gubern's
// state: an automation never watches them (a run triggered by its own
// .git or config is a loop, or worse).
var sensitiveWatch = map[string]bool{".git": true, ".hg": true, ".svn": true, ".husky": true, "gubern.cue": true, "vortex.cue": true, ".secrets": true}

// ValidWatch checks a watch path: relative, inside the workspace, nothing
// sensitive, and a valid glob.
func ValidWatch(w string) error {
	bad := func(why string) error { return fmt.Errorf("%w: watch %s", ErrInvalid, why) }
	w = strings.TrimSpace(w)
	switch {
	case w == "" || len(w) > MaxWatchLen:
		return bad("must be 1–256 characters")
	case filepath.IsAbs(w) || strings.HasPrefix(w, "/") || strings.HasPrefix(w, `\`) || strings.Contains(w, ":"):
		return bad("must be a path inside the workspace")
	}
	clean := filepath.Clean(filepath.FromSlash(w))
	if clean == "." || !filepath.IsLocal(clean) {
		if clean != "." {
			return bad("must stay inside the workspace")
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(clean), "/") {
		p := strings.ToLower(strings.TrimRight(part, ". "))
		if sensitiveWatch[p] {
			return bad("can't be a repository's or Gubern's own files (" + part + ")")
		}
		if strings.Contains(part, "**") {
			return bad(`"**" isn't supported: watch a folder instead`)
		}
	}
	if _, err := filepath.Match(filepath.Base(clean), "x"); err != nil {
		return bad("isn't a valid pattern")
	}
	return nil
}

// WatchSnapshot is a signature of the watched files (names, sizes and
// modification times) under workspace. It follows no links, reads no file
// and never leaves the workspace.
func WatchSnapshot(workspace, watch string) (string, int, error) {
	if err := ValidWatch(watch); err != nil {
		return "", 0, err
	}
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(watch)))
	base, pattern := clean, ""
	if strings.ContainsAny(filepath.Base(clean), "*?[") {
		base, pattern = filepath.Dir(clean), filepath.Base(clean)
	}
	root := filepath.Join(workspace, base)
	var lines []string
	add := func(rel string, info fs.FileInfo) {
		lines = append(lines, fmt.Sprintf("%s\x00%d\x00%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()))
	}
	info, err := os.Lstat(root)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return sign(nil), 0, nil // not there yet: its creation is a change
	case err != nil:
		return "", 0, err
	case info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0:
		return "", 0, fmt.Errorf("%w: the watched path is a link", ErrInvalid)
	case !info.IsDir():
		add(base, info)
		return sign(lines), 1, nil
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a folder that vanished mid-walk: the next check sees it
		}
		rel, _ := filepath.Rel(workspace, path)
		if d.IsDir() {
			if path != root && (sensitiveWatch[strings.ToLower(d.Name())] || strings.Count(filepath.ToSlash(rel), "/") >= maxWatchDepth) {
				return filepath.SkipDir
			}
			if pattern != "" && path != root {
				return filepath.SkipDir // a glob matches files in its own folder only
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil // links and devices aren't followed or counted
		}
		if pattern != "" {
			if ok, _ := filepath.Match(pattern, d.Name()); !ok {
				return nil
			}
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if len(lines) >= MaxWatchFiles {
			return ErrWatchTooBig
		}
		add(rel, fi)
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return sign(lines), len(lines), nil
}

func sign(lines []string) string {
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}
