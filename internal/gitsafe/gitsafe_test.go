package gitsafe

import (
	"slices"
	"strings"
	"testing"
)

// The repository's program-running keys are emptied with their exact
// subsection (git compares subsections case-sensitively; R6-3), in both of
// the repository's scopes (local and worktree; R7-1); filters are also
// marked not required; harmless keys, and the person's global and system
// config, are left alone.
func TestLocalOverrides(t *testing.T) {
	var pairs []string
	for _, n := range []string{
		"core.repositoryformatversion", "filter.Evil.clean", "filter.Evil.smudge", "Filter.x.Process",
		"diff.pdf.textconv", "core.sshCommand", "credential.https://example.com.helper", "gpg.program",
		"pager.log", "remote.origin.url", "user.name", "filter.Evil.clean",
	} {
		pairs = append(pairs, "local", n)
	}
	pairs = append(pairs, "worktree", "filter.Wt.clean", "global", "filter.lfs.clean", "system", "credential.helper", "")
	got := LocalOverrides(strings.Join(pairs, "\x00"))
	for _, want := range []string{
		"filter.Evil.clean=", "filter.Evil.smudge=", "filter.Evil.required=false", "Filter.x.Process=",
		"diff.pdf.textconv=", "core.sshCommand=", "credential.https://example.com.helper=", "gpg.program=", "pager.log=",
		"filter.Wt.clean=",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	for _, not := range []string{"remote.origin.url=", "user.name=", "core.repositoryformatversion=", "filter.lfs.clean=", "credential.helper="} {
		if slices.Contains(got, not) {
			t.Errorf("overrode %q, which the repository didn't set or isn't a program", not)
		}
	}
	if n := strings.Count(strings.Join(got, " "), "filter.Evil.clean="); n != 1 {
		t.Errorf("duplicate override (%d)", n)
	}
}

// Args never re-enables what it disables: no later empty value for the
// keys it sets; no implicit bare repository; no submodule recursion.
func TestArgsAndOverridesDontConflict(t *testing.T) {
	for _, k := range []string{"core.hooksPath", "core.fsmonitor", "diff.external"} {
		if isProgramKey(k) {
			t.Errorf("%s is overridden after Args, which would undo Args", k)
		}
	}
	for _, want := range []string{"safe.bareRepository=explicit", "diff.ignoreSubmodules=all", "submodule.recurse=false"} {
		if !slices.Contains(Args(), want) {
			t.Errorf("Args lacks %s", want)
		}
	}
}
