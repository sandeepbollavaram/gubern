package gitsafe

// Eighth E3 core security review (2026-11-28): repository-controlled config
// keys gitsafe leaves in force. A test that shows a real problem FAILS with
// a message starting "FINDING:"; a test that confirms a property passes.

import (
	"strings"
	"testing"
)

func e3r8Overrides(pairs ...string) string {
	return strings.Join(pairs, "\x00") + "\x00"
}

// Confirm: the R7-1 scopes are both neutralised, the person's are kept, and
// subsection case survives.
func TestE3R8_GitSafe_RepoScopesOnly(t *testing.T) {
	got := strings.Join(LocalOverrides(e3r8Overrides(
		"worktree", "filter.LFSx.clean",
		"local", "core.sshCommand",
		"global", "filter.lfs.clean",
		"system", "credential.helper",
		"command", "core.pager",
	)), " ")
	for _, want := range []string{"filter.LFSx.clean=", "filter.LFSx.required=false", "core.sshCommand="} {
		if !strings.Contains(got, want) {
			t.Errorf("FINDING: repository key not emptied: want %q in %q", want, got)
		}
	}
	for _, keep := range []string{"filter.lfs.clean", "credential.helper=", "core.pager="} {
		if strings.Contains(got, keep) {
			t.Errorf("FINDING: a key outside the repository's scopes was emptied: %q in %q", keep, got)
		}
	}
}

// gpg.ssh.defaultKeyCommand is a program git runs to choose the signing key
// when gpg.format=ssh and user.signingKey is unset. Args switches commit
// and tag signing off, but not push signing (push.gpgSign): PushApproved
// adds -c push.gpgSign=false itself, Studio's push (`git push origin
// <branch>`, gitpanel.go) doesn't. With push.gpgSign=true,
// gpg.format=ssh and gpg.ssh.defaultKeyCommand in .git/config, a push to a
// server that accepts signed pushes runs the repository's command.
func TestE3R8_GitSafe_SigningKeyCommandAndPushSigning(t *testing.T) {
	got := strings.Join(LocalOverrides(e3r8Overrides("local", "gpg.ssh.defaultKeyCommand")), " ")
	args := strings.Join(Args(), " ")
	if !strings.Contains(got, "gpg.ssh.defaultKeyCommand=") && !strings.Contains(args, "push.gpgSign=false") {
		t.Errorf("FINDING (Low): gpg.ssh.defaultKeyCommand set in the repository's config is not emptied (overrides %q) and "+
			"Args doesn't switch push signing off (%q): Studio's push signs with a repository-chosen program when the remote accepts signed pushes",
			got, args)
	}
}
