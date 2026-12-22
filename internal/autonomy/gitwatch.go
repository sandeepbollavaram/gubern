package autonomy

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Git triggers (E6 stage 2): an L4 automation can run when a branch of its
// workspace's repository gets a new commit. It is stored as the watch
// "git:<branch>". The watcher reads the branch's ref from the repository's
// own .git folder (refs/heads/<branch>, else packed-refs); it runs no git
// command and reads no other file, and nothing about the commit reaches the
// model (the task is the one the person approved).

// GitWatchPrefix marks a watch that is a branch, not a path.
const GitWatchPrefix = "git:"

// ValidBranch checks a branch name: the safe subset of git's ref rules
// (letters, digits, . _ / -; no "..", no leading "-" or "/", no ".lock").
func ValidBranch(b string) error {
	bad := func(why string) error { return fmt.Errorf("%w: branch %s", ErrInvalid, why) }
	switch {
	case b == "" || len(b) > 100:
		return bad("must be 1–100 characters")
	case strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock"):
		return bad("isn't a valid name")
	case strings.Contains(b, "..") || strings.Contains(b, "//") || strings.Contains(b, "@{"):
		return bad("isn't a valid name")
	}
	for _, r := range b {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '/' || r == '-') {
			return bad("has a character git doesn't allow here")
		}
	}
	return nil
}

// GitBranchSnapshot is a signature of the branch's current commit in the
// workspace's repository ("" commit while the branch doesn't exist yet).
// The workspace's .git must be a folder of its own (a linked worktree or a
// .git file pointing elsewhere is refused: the ref would be another
// repository's).
func GitBranchSnapshot(workspace, branch string) (string, error) {
	if err := ValidBranch(branch); err != nil {
		return "", err
	}
	gitDir := filepath.Join(workspace, ".git")
	fi, err := os.Lstat(gitDir)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%w: the workspace isn't a git repository with its own .git folder", ErrInvalid)
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "commondir")); err == nil {
		return "", fmt.Errorf("%w: the repository's .git is redirected (commondir)", ErrInvalid)
	}
	commit := ""
	ref := filepath.Join(gitDir, "refs", "heads", filepath.FromSlash(branch))
	if b, err := os.ReadFile(ref); err == nil {
		commit = strings.TrimSpace(string(b))
	} else if errors.Is(err, os.ErrNotExist) {
		commit, err = packedRef(filepath.Join(gitDir, "packed-refs"), "refs/heads/"+branch)
		if err != nil {
			return "", err
		}
	} else {
		return "", err
	}
	sum := sha256.Sum256([]byte(branch + "\x00" + commit))
	return hex.EncodeToString(sum[:]), nil
}

// packedRef finds name in a packed-refs file ("" when absent).
func packedRef(path, name string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
			continue
		}
		if hash, ref, ok := strings.Cut(line, " "); ok && ref == name {
			return hash, nil
		}
	}
	return "", sc.Err()
}

// WatchSignature is the signature of what a file or git automation
// watches.
func WatchSignature(workspace, watch string) (string, error) {
	if b, ok := strings.CutPrefix(watch, GitWatchPrefix); ok {
		return GitBranchSnapshot(workspace, b)
	}
	sig, _, err := WatchSnapshot(workspace, watch)
	return sig, err
}
