// Package gitsafe holds the options every git command Gubern runs on a
// workspace carries, so a repository's own config can't make git run a
// program (sixth E3 review, R6-2/3/4/6).
//
// A workspace's .git (and, through an approved or authorized write, any
// file in it) can be written by the model. Git runs programs named in
// config: hooks, core.fsmonitor, filter drivers, textconv and external
// diff drivers, core.sshCommand, gpg.program, credential helpers, pagers
// and editors. Gubern's own git calls (checkpoints, the agent's git tools,
// the Git panel, Studio) run unsandboxed, so they must never run them.
//
// Two layers:
//   - Args: options set for every call, whoever configured them: no hooks,
//     no fsmonitor, no external diff, no signing program, and no implicit
//     bare repository (a workspace laid out as a bare repo would otherwise
//     be its own git directory, with a config the model wrote).
//   - LocalOverrides: every program-running key the repository's own config
//     sets (with its includes) is set to empty. The person's global and
//     system config are kept, so tools they installed (Git LFS) still work.
//
// Diffs must also pass --no-ext-diff and --no-textconv (DiffFlags).
//
// This package builds arguments only; it starts no process.
package gitsafe

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// Args are the global options that go before the subcommand of every git
// call Gubern makes on a workspace.
func Args() []string {
	args := []string{
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "diff.external=",
		"-c", "commit.gpgSign=false",
		"-c", "tag.gpgSign=false",
		"-c", "safe.bareRepository=explicit",
		"-c", "protocol.ext.allow=never", // ext:: remotes run a command
		// A submodule is another repository whose config isn't listed for
		// the superproject's command: status and diff would run a child git
		// there, with its own filters (seventh E3 review, R7-2). Gubern's git
		// calls never descend into submodules.
		"-c", "diff.ignoreSubmodules=all",
		"-c", "submodule.recurse=false",
		"-c", "status.submoduleSummary=false",
		// A signed push runs the signing program (R8-7).
		"-c", "push.gpgSign=false",
	}
	// A push (or fetch) to a folder on this machine runs that repository's
	// receive-pack with its own hooks, and local transport drops these -c
	// options (eighth E3 review, R8-2): local and file:// remotes are
	// refused.
	if !localRemotes.Load() {
		args = append(args, "-c", "protocol.file.allow=never")
	}
	return args
}

// localRemotes allows local and file:// remotes; only tests set it.
var localRemotes atomic.Bool

// AllowLocalRemotesForTest lets Gubern's git calls push to and fetch from
// a folder on this machine until the test ends (tests use a local bare
// repository as the remote). Production code never calls it: it takes the
// test's Cleanup, and a local remote's hooks would run outside the
// hardening (R8-2).
func AllowLocalRemotesForTest(t interface {
	Helper()
	Cleanup(func())
}) {
	t.Helper()
	localRemotes.Store(true)
	t.Cleanup(func() { localRemotes.Store(false) })
}

// DiffFlags go on every git diff (and diff-like) subcommand.
var DiffFlags = []string{"--no-ext-diff", "--no-textconv"}

// Env is added to the environment of every call.
func Env() []string {
	return []string{"GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1"}
}

// LocalConfigArgs is the subcommand that lists every config key with its
// scope (and includes), as LocalOverrides reads them. Run it with Args in
// the same directory as the command it guards. Reading config runs
// nothing. The repository's config is two scopes: "local" (.git/config)
// and "worktree" (config.worktree, read when extensions.worktreeConfig is
// on); "--local" alone misses the second (seventh E3 review, R7-1).
var LocalConfigArgs = []string{"config", "--list", "--show-scope", "--includes", "--name-only", "-z"}

// repoScopes are the config scopes the repository itself (so an agent that
// can write it) controls.
var repoScopes = map[string]bool{"local": true, "worktree": true}

// programKeys are config keys (lower case; "*" is any subsection) whose
// value git runs as a program, or that choose one.
var programKeys = []string{
	"core.sshcommand", "core.askpass", "core.pager", "core.editor",
	"core.gitproxy", "sequence.editor", "gpg.program", "gpg.*.program",
	"credential.helper", "credential.*.helper", "diff.*.textconv", "diff.*.command",
	"merge.*.driver", "filter.*.clean", "filter.*.smudge", "filter.*.process",
	"uploadpack.packobjectshook", "pager.*", "interactive.difffilter", "web.browser", "browser.*.cmd",
	"man.*.cmd", "receive.procreceiverefs", "remote.*.receivepack", "remote.*.uploadpack",
	"remote.*.vcs", "gpg.*.defaultkeycommand",
}

// (core.hooksPath, core.fsmonitor and diff.external are set by Args for
// every call, so they are not overridden again here: a later empty value
// would undo Args.)

// LocalOverrides turns the output of LocalConfigArgs (NUL-separated
// scope, name pairs) into "-c key=" options that empty every
// program-running key the repository's own scopes set. Subsection names
// keep their case: git compares them exactly, so lower-casing them would
// override a different driver (R6-3).
func LocalOverrides(listing string) []string {
	var out []string
	seen := map[string]bool{}
	fields := strings.Split(listing, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		scope, name := fields[i], strings.TrimSpace(fields[i+1])
		if !repoScopes[scope] || name == "" || seen[name] || !isProgramKey(name) {
			continue
		}
		seen[name] = true
		out = append(out, "-c", name+"=")
		if fold := strings.ToLower(name); strings.HasPrefix(fold, "filter.") {
			// A filter marked required makes a disabled one an error; mark
			// it not required.
			out = append(out, "-c", name[:strings.LastIndex(name, ".")]+".required=false")
		}
	}
	return out
}

// ErrMovedWorkTree is a repository whose own config moves its work tree
// (core.worktree) out of the folder Gubern runs git in.
var ErrMovedWorkTree = errors.New("gitsafe: the repository's config moves its work tree (core.worktree); Gubern won't run git there")

// Refuse reports why git must not run at all for a repository, from the
// same listing LocalOverrides reads: its own config setting core.worktree
// would point status, diff and add at another folder, where they would
// list or read files outside the workspace (eighth E3 review, R8-3).
func Refuse(listing string) error {
	fields := strings.Split(listing, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if repoScopes[fields[i]] && strings.EqualFold(strings.TrimSpace(fields[i+1]), "core.worktree") {
			return ErrMovedWorkTree
		}
	}
	return nil
}

// OverrideEnv is LocalOverrides as environment entries
// (GIT_CONFIG_COUNT, GIT_CONFIG_KEY_<n>, GIT_CONFIG_VALUE_<n>), which is
// how the runners pass them. git splits a "-c" option at its first "=",
// so "-c filter.a=b.clean=" sets key "filter.a" and leaves the driver
// named "a=b" running; the environment form takes the key whole (ninth E3
// review, R9-1). Keys never hold "=" in their section or variable name,
// and values are "" or "false", so each override is split at its last "=".
func OverrideEnv(listing string) []string {
	args := LocalOverrides(listing)
	var env []string
	n := 0
	for i := 0; i+1 < len(args); i += 2 {
		kv := args[i+1]
		eq := strings.LastIndex(kv, "=")
		env = append(env, "GIT_CONFIG_KEY_"+strconv.Itoa(n)+"="+kv[:eq], "GIT_CONFIG_VALUE_"+strconv.Itoa(n)+"="+kv[eq+1:])
		n++
	}
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(n))
}

// ErrForeignGitDir is a workspace whose .git is a file pointing at another
// repository's git directory.
var ErrForeignGitDir = errors.New("gitsafe: the workspace's .git file points at another repository; Gubern won't run git there")

// CheckGitFile refuses a workspace whose git directory belongs to
// another repository: git would then read, commit to and push from that
// repository (ninth E3 review, R9-4; tenth, R10-1..3). Accepted are a
// plain .git folder (no "commondir": only a linked worktree's git
// directory has one, and in a .git folder it redirects git elsewhere), no
// .git at all (a folder inside a repository, left to git), and a real
// linked worktree: its .git file names "<common>/worktrees/<name>" outside
// the workspace, whose "commondir" is that <common> and whose "gitdir"
// file links back to this .git. Both halves of a link forged inside the
// workspace are refused.
func CheckGitFile(dir string) error {
	if dir == "" {
		return nil
	}
	dotgit := filepath.Join(dir, ".git")
	fi, err := os.Lstat(dotgit)
	if err != nil {
		return nil
	}
	if fi.IsDir() {
		if _, err := os.Lstat(filepath.Join(dotgit, "commondir")); err == nil {
			return ErrForeignGitDir // a .git folder redirected by commondir (R10-1, R10-2)
		}
		return nil
	}
	if !fi.Mode().IsRegular() {
		return ErrForeignGitDir // a link or other special entry named .git
	}
	b, err := os.ReadFile(dotgit)
	if err != nil {
		return ErrForeignGitDir
	}
	line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
	target, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ErrForeignGitDir
	}
	target = strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	target = filepath.Clean(target)
	// A linked worktree's git directory lives in another repository's
	// .git/worktrees, never inside the workspace (R10-3).
	if rel, err := filepath.Rel(filepath.Clean(dir), target); err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return ErrForeignGitDir
	}
	if !strings.EqualFold(filepath.Base(filepath.Dir(target)), "worktrees") {
		return ErrForeignGitDir
	}
	common, err := os.ReadFile(filepath.Join(target, "commondir"))
	if err != nil {
		return ErrForeignGitDir
	}
	cd := strings.TrimSpace(string(common))
	if !filepath.IsAbs(cd) {
		cd = filepath.Join(target, cd)
	}
	if !samePath(cd, filepath.Dir(filepath.Dir(target))) {
		return ErrForeignGitDir
	}
	back, err := os.ReadFile(filepath.Join(target, "gitdir"))
	if err != nil {
		return ErrForeignGitDir
	}
	if !samePath(strings.TrimSpace(string(back)), dotgit) {
		return ErrForeignGitDir
	}
	return nil
}

// samePath compares two paths as the same file when both exist, else by
// cleaned, case-folded spelling.
func samePath(a, b string) bool {
	if fa, err := os.Stat(a); err == nil {
		if fb, err := os.Stat(b); err == nil {
			return os.SameFile(fa, fb)
		}
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// isProgramKey reports whether name (section[.subsection].key; section and
// key are case-insensitive, the subsection exact) is in programKeys.
func isProgramKey(name string) bool {
	first := strings.Index(name, ".")
	last := strings.LastIndex(name, ".")
	if first < 0 {
		return false
	}
	section, key := strings.ToLower(name[:first]), strings.ToLower(name[last+1:])
	hasSub := first != last
	for _, k := range programKeys {
		parts := strings.Split(k, ".")
		switch {
		case len(parts) == 2 && !hasSub && parts[0] == section && (parts[1] == key || parts[1] == "*"):
			return true
		case len(parts) == 2 && hasSub && parts[0] == section && parts[1] == "*":
			return true // pager.<cmd> and similar take any name
		case len(parts) == 3 && hasSub && parts[0] == section && parts[2] == key:
			return true
		}
	}
	return false
}
