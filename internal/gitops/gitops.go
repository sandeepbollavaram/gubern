// Package gitops is the Git panel's view of a workspace (owner's request,
// 2026-11-14): branch, ahead/behind, changed files, a diff, a commit. A push
// leaves this machine, so the API only does it after an approval.
//
// Every command runs with GIT_TERMINAL_PROMPT=0 and a timeout, never with a
// shell, and paths are passed after "--" so a file name can't become an
// option.
package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/sandeepbollavaram/vortex/internal/gitsafe"
)

// Errors.
var (
	ErrNotRepo  = errors.New("gitops: not a git repository")
	ErrNothing  = errors.New("gitops: nothing to commit")
	ErrMessage  = errors.New("gitops: a commit needs a message")
	ErrNoGit    = errors.New("gitops: git is not installed")
	ErrNoRemote = errors.New("gitops: the branch has no upstream to push to")
	ErrBadPath  = errors.New("gitops: a path must be inside the repository")
	ErrTooLarge = errors.New("gitops: diff is too large to show")
	// ErrChanged: the branch, its upstream or its latest commit is no longer
	// what the person approved, so the approval doesn't cover this push.
	ErrChanged   = errors.New("gitops: the branch changed since the push was approved")
	maxDiffBytes = 512 << 10
)

// File is one changed path, with git's two-letter status (X: index, Y:
// working tree), e.g. " M", "A ", "??".
type File struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Staged bool   `json:"staged"`
}

// Status is the repository's state.
type Status struct {
	Branch   string `json:"branch"`
	Upstream string `json:"upstream,omitempty"`
	Ahead    int    `json:"ahead"`
	Behind   int    `json:"behind"`
	Files    []File `json:"files"`
	Clean    bool   `json:"clean"`
	// Last is the latest commit: short hash and subject.
	LastHash    string `json:"last_hash,omitempty"`
	LastSubject string `json:"last_subject,omitempty"`
}

func run(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", ErrNoGit
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The workspace's git config may have been written by an agent. The
	// panel runs git unsandboxed when a person opens it, so it must not run
	// programs that config names (fsmonitor on status, textconv on a diff,
	// a post-commit hook, a filter on commit): Gubern's git hardening on
	// every call, and every program-running key the repository's own config
	// sets emptied (internal/gitsafe; sixth E3 review, R6-4). Hooks don't run.
	if len(args) > 0 && args[0] == "diff" {
		args = append(append([]string{"diff"}, gitsafe.DiffFlags...), args[1:]...)
	}
	if err := gitsafe.CheckGitFile(dir); err != nil { // .git file to another repo (R9-4)
		return "", err
	}
	local, _ := runRaw(ctx, dir, gitsafe.LocalConfigArgs...)
	if err := gitsafe.Refuse(local); err != nil { // core.worktree moved out (R8-3)
		return "", err
	}
	return runEnv(ctx, dir, gitsafe.OverrideEnv(local), args...)
}

// runRaw runs one git command with gitsafe.Args.
func runRaw(ctx context.Context, dir string, args ...string) (string, error) {
	return runEnv(ctx, dir, nil, args...)
}

// runEnv runs one git command with gitsafe.Args and extra environment.
func runEnv(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	full := append(append([]string{"-C", dir}, gitsafe.Args()...), args...)
	cmd := exec.CommandContext(ctx, "git", full...) //nolint:gosec // fixed git subcommands
	cmd.Env = append(append(os.Environ(), append(gitsafe.Env(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")...), extra...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if strings.Contains(msg, "not a git repository") {
			return "", ErrNotRepo
		}
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("git %s: %s", subcommand(args), msg)
	}
	return out.String(), nil
}

// subcommand is the git subcommand in args (after any -c options).
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// Read reports the repository's branch, upstream and changed files.
func Read(ctx context.Context, dir string) (Status, error) {
	out, err := run(ctx, dir, 20*time.Second, "status", "--porcelain=v1", "-b", "-z", "--untracked-files=all")
	if err != nil {
		return Status{}, err
	}
	st := Status{Files: []File{}}
	recs := strings.Split(out, "\x00")
	for i := 0; i < len(recs); i++ {
		r := recs[i]
		if r == "" {
			continue
		}
		if strings.HasPrefix(r, "## ") {
			parseBranch(&st, r[3:])
			continue
		}
		if len(r) < 4 {
			continue
		}
		code, path := r[:2], r[3:]
		if code[0] == 'R' || code[0] == 'C' {
			i++ // the original path follows a rename
		}
		st.Files = append(st.Files, File{Path: path, Status: code, Staged: code[0] != ' ' && code[0] != '?'})
	}
	st.Clean = len(st.Files) == 0
	if log, err := run(ctx, dir, 10*time.Second, "log", "-1", "--format=%h%x00%s"); err == nil {
		if h, s, ok := strings.Cut(strings.TrimSpace(log), "\x00"); ok {
			st.LastHash, st.LastSubject = h, s
		}
	}
	return st, nil
}

// parseBranch reads "main...origin/main [ahead 2, behind 1]" (or "No commits
// yet on main", or "HEAD (no branch)").
func parseBranch(st *Status, s string) {
	s = strings.TrimPrefix(s, "No commits yet on ")
	head, rest, _ := strings.Cut(s, " ")
	if b, up, ok := strings.Cut(head, "..."); ok {
		st.Branch, st.Upstream = b, up
	} else {
		st.Branch = head
	}
	if i := strings.Index(rest, "["); i >= 0 {
		for _, part := range strings.Split(strings.Trim(rest[i:], "[]"), ", ") {
			k, v, _ := strings.Cut(part, " ")
			n, _ := strconv.Atoi(v)
			switch k {
			case "ahead":
				st.Ahead = n
			case "behind":
				st.Behind = n
			}
		}
	}
}

func checkPath(p string) error {
	if p == "" || strings.HasPrefix(p, "-") || strings.Contains(p, "..") || strings.HasPrefix(p, "/") || strings.Contains(p, ":") {
		return ErrBadPath
	}
	return nil
}

// Diff is the working tree and index against HEAD, for one file or all.
// Untracked files show as new.
func Diff(ctx context.Context, dir, file string) (string, error) {
	// Outside a repository git diff runs as --no-index and answers with its
	// usage text; say what it is instead (pentest PT-6).
	if _, err := run(ctx, dir, 10*time.Second, "rev-parse", "--git-dir"); err != nil {
		return "", err
	}
	args := []string{"diff", "HEAD", "--no-color", "--no-ext-diff"}
	if file != "" {
		if err := checkPath(file); err != nil {
			return "", err
		}
		args = append(args, "--", file)
	}
	out, err := run(ctx, dir, 30*time.Second, args...)
	if err != nil {
		// A repository without commits has no HEAD: diff the index instead.
		out, err = run(ctx, dir, 30*time.Second, append([]string{"diff", "--cached", "--no-color"}, args[3:]...)...)
		if err != nil {
			return "", err
		}
	}
	if file != "" && out == "" {
		// Untracked: show its content as added.
		if o, e := run(ctx, dir, 30*time.Second, "diff", "--no-index", "--no-color", "--", os.DevNull, file); e == nil || o != "" {
			out = o
		}
	}
	if len(out) > maxDiffBytes {
		return out[:maxDiffBytes], ErrTooLarge
	}
	return out, nil
}

// Commit stages files (all changes when empty) and commits them with
// message, as the repository's configured author. It returns the new
// commit's short hash.
func Commit(ctx context.Context, dir, message string, files []string) (string, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return "", ErrMessage
	}
	if len(files) == 0 {
		if _, err := run(ctx, dir, 30*time.Second, "add", "--all"); err != nil {
			return "", err
		}
	} else {
		for _, f := range files {
			if err := checkPath(f); err != nil {
				return "", err
			}
		}
		if _, err := run(ctx, dir, 30*time.Second, append([]string{"add", "--all", "--"}, files...)...); err != nil {
			return "", err
		}
	}
	if out, _ := run(ctx, dir, 10*time.Second, "diff", "--cached", "--name-only"); strings.TrimSpace(out) == "" {
		return "", ErrNothing
	}
	if _, err := run(ctx, dir, 60*time.Second, "commit", "--no-verify", "-q", "-m", message); err != nil {
		return "", err
	}
	h, err := run(ctx, dir, 10*time.Second, "rev-parse", "--short", "HEAD")
	return strings.TrimSpace(h), err
}

// Push pushes the current branch to its upstream. Callers only call it
// after the person approved it.
func Push(ctx context.Context, dir string) (string, error) {
	st, err := Read(ctx, dir)
	if err != nil {
		return "", err
	}
	if st.Upstream == "" {
		return "", ErrNoRemote
	}
	remote, branch, _ := strings.Cut(st.Upstream, "/")
	return run(ctx, dir, 3*time.Minute, "push", "--porcelain", remote, "HEAD:"+branch)
}

// Head returns the full hash of the commit HEAD points at.
func Head(ctx context.Context, dir string) (string, error) {
	out, err := run(ctx, dir, 30*time.Second, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// PushApproved pushes exactly the commit a person approved (R3, action-bound
// approvals). It refuses with ErrChanged when the branch, its upstream or
// HEAD differ from the approved values, and it pushes that commit by hash,
// so a commit made after the approval can't ride along with it.
func PushApproved(ctx context.Context, dir, branch, upstream, head, dest string) (string, error) {
	if !isFullHash(head) || branch == "" || upstream == "" || dest == "" {
		return "", ErrChanged
	}
	st, err := Read(ctx, dir)
	if err != nil {
		return "", err
	}
	if st.Branch != branch || st.Upstream != upstream {
		return "", ErrChanged
	}
	cur, err := Head(ctx, dir)
	if err != nil {
		return "", err
	}
	if cur != head {
		return "", ErrChanged
	}
	remote, rbranch, ok := strings.Cut(upstream, "/")
	if !ok || remote == "" || rbranch == "" || strings.HasPrefix(remote, "-") {
		return "", ErrNoRemote
	}
	// The destination is part of what was approved (doc 38 §13.21 R14-5):
	// a remote's push URL changed since (pushurl, url, insteadOf) refuses.
	if cur, err := PushDestination(ctx, dir, remote); err != nil || cur != dest {
		return "", ErrChanged
	}
	// The repository's hooks don't run for an approved push: the card
	// can't show them (doc 38 §13.22 R15-5). Programs the push runs that a
	// repository configures (core.sshCommand, the remote's receivepack) are
	// part of the bound destination above.
	// Only the approved commit goes, unsigned by any repository-chosen
	// program and with no submodule pushes (doc 38 §13.25 R18-1).
	return run(ctx, dir, 3*time.Minute, "-c", "core.hooksPath="+os.DevNull, "-c", "push.recurseSubmodules=no", "-c", "push.gpgSign=false",
		"push", "--porcelain", remote, head+":refs/heads/"+rbranch)
}

// PushDestination is where a push to remote goes, as git resolves it: its
// push URLs (pushurl and insteadOf applied), one per line, then any program
// the repository configures for the push (core.sshCommand, the remote's
// receivepack). An approval binds all of it.
func PushDestination(ctx context.Context, dir, remote string) (string, error) {
	if remote == "" || strings.HasPrefix(remote, "-") {
		return "", ErrNoRemote
	}
	out, err := run(ctx, dir, 20*time.Second, "remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return "", err
	}
	dest := strings.TrimSpace(out)
	// Settings that decide which program runs, where the connection goes or
	// whether it is checked (doc 38 §13.22 R15-5, §13.23 R16-3). They are
	// bound and shown rather than overridden, so an owner's own credential
	// manager and proxy keep working.
	for _, k := range pushSettings(remote) {
		// Unset is the usual case: git config exits 1, nothing to add.
		v, err := run(ctx, dir, 20*time.Second, "config", "--get-all", k.key)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(v), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				dest += "\n" + k.label + ": " + line
			}
		}
	}
	// The same settings scoped to a URL (credential.<url>.helper,
	// http.<url>.proxy and the like) and core.gitProxy (doc 38 §13.24
	// R17-5). Keys come back lower-cased, in config order.
	if v, err := run(ctx, dir, 20*time.Second, "config", "--get-regexp", urlScopedSettings); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(v), "\n") {
			key, val, _ := strings.Cut(strings.TrimSpace(line), " ")
			if key == "" {
				continue
			}
			label := "setting " + key
			if strings.HasSuffix(key, ".extraheader") {
				label = hiddenLabel + " (" + key + ")"
			}
			dest += "\n" + label + ": " + val
		}
	}
	return dest, nil
}

// urlScopedSettings matches the URL-scoped forms of the bound push
// settings, plus the ones that only exist that way.
const urlScopedSettings = `^(credential\..+\.(helper|username)|http\..+\.(proxy|sslverify|sslcainfo|sslcapath|sslcert|sslkey|sslbackend|proxysslcainfo|extraheader|cookiefile|curloptresolve)|http\.(sslcainfo|sslcapath|sslcert|sslkey|sslbackend|proxysslcainfo|cookiefile|curloptresolve)|core\.gitproxy|ssh\.variant)$`

// pushSetting is a git setting bound into a push destination.
type pushSetting struct{ key, label string }

// hiddenLabel prefixes a setting whose value may carry a secret: bound,
// but shown as set only.
const hiddenLabel = "http extra header"

func pushSettings(remote string) []pushSetting {
	return []pushSetting{
		{"core.sshCommand", "ssh command"},
		{"remote." + remote + ".receivepack", "receive-pack program"},
		{"remote." + remote + ".vcs", "remote helper"},
		{"credential.helper", "credential helper"},
		{"core.askPass", "password prompt program"},
		{"http.proxy", "proxy"},
		{"remote." + remote + ".proxy", "remote proxy"},
		{"http.sslVerify", "TLS verification"},
		{"http.extraHeader", hiddenLabel},
	}
}

// ShownDestination is a push destination as a card shows it: each URL
// without credentials, query or fragment (a token must never reach a
// card), and an internationalised host also in the ASCII form git
// connects to, so a lookalike is visible (doc 38 §13.22 R15-6, R15-7).
func ShownDestination(dest string) string {
	lines := strings.Split(dest, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, hiddenLabel) {
			label, _, _ := strings.Cut(l, ": ")
			lines[i] = label + ": set (value hidden)"
			continue
		}
		if label, value, ok := strings.Cut(l, ": "); ok && (isSettingLabel(label) || strings.HasPrefix(label, "setting ")) {
			// A setting's value (a proxy URL may carry a password).
			if u, err := url.Parse(value); err == nil && u.User != nil && u.Host != "" {
				u.User = nil
				lines[i] = label + ": " + u.String() + " (credentials hidden)"
			}
			continue
		}
		if h, ok := scpHost(l); ok {
			// git's scp-like form, user@host:path (doc 38 §13.23 R16-7).
			if note := idnNote(h); note != "" {
				lines[i] = l + " (" + note + ")"
			}
			continue
		}
		u, err := url.Parse(strings.TrimSpace(l))
		if err != nil || u.Host == "" {
			continue
		}
		var notes []string
		if u.User != nil {
			u.User = nil
			notes = append(notes, "credentials hidden")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
			notes = append(notes, "query hidden")
		}
		shown := u.String()
		if note := idnNote(u.Hostname()); note != "" {
			notes = append(notes, note)
		}
		if len(notes) > 0 {
			shown += " (" + strings.Join(notes, "; ") + ")"
		}
		lines[i] = shown
	}
	return strings.Join(lines, "\n")
}

// isSettingLabel reports a destination line that is a bound setting.
func isSettingLabel(label string) bool {
	for _, k := range pushSettings("") {
		if k.label == label {
			return true
		}
	}
	return false
}

// idnNote names the ASCII host git connects to for an internationalised
// host, so a lookalike is visible; "" for an ASCII host.
func idnNote(h string) string {
	if strings.IndexFunc(h, func(r rune) bool { return r > 0x7E }) < 0 {
		return ""
	}
	if a, err := idna.Lookup.ToASCII(h); err == nil && a != h {
		return "host as git connects: " + a
	}
	return "an internationalised host"
}

// scpHost reads git's scp-like remote syntax, [user@]host:path, which has
// no scheme. A Windows drive path ("C:\repo") or a local path isn't one.
func scpHost(l string) (string, bool) {
	l = strings.TrimSpace(l)
	if strings.Contains(l, "://") {
		return "", false
	}
	hostPart, _, ok := strings.Cut(l, ":")
	if !ok || hostPart == "" || strings.ContainsAny(hostPart, "/\\ ") {
		return "", false
	}
	if _, h, at := strings.Cut(hostPart, "@"); at {
		hostPart = h
	}
	if len(hostPart) == 1 { // a drive letter
		return "", false
	}
	return hostPart, hostPart != ""
}

// isFullHash reports whether s is a full SHA-1 or SHA-256 object name.
func isFullHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
