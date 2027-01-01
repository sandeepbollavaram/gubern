// Package testenv keeps unit tests away from the developer's real Gubern
// state. Code under test resolves its data directories from the user's config
// and cache dirs (internal/userdir); without isolation a test run writes into
// the real audit log, key store and databases. That happened: tests appended
// entries to a developer's tamper-evident audit log under their own keys.
//
// A package whose tests can reach userdir calls IsolateUserDirs from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testenv.RunIsolated(m)) }
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// userDirVars are the variables os.UserConfigDir, os.UserCacheDir and
// os.UserHomeDir read on Windows, macOS and Linux. Both spellings of the
// Windows names are set because the environment is case-insensitive there
// but a child process built from os.Environ() may see either.
var userDirVars = []string{
	"APPDATA", "AppData", "LOCALAPPDATA", "LocalAppData", "USERPROFILE",
	"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME",
}

// marker names the variable that records the isolated home, so
// RequireIsolated can confirm TestMain ran.
const marker = "GUBERN_TESTENV_HOME"

// IsolateUserDirs points every user-directory variable at a fresh temporary
// home and returns it with a function that removes it. Call it before any
// test runs (TestMain), not from a test: t.Setenv can't be used with
// parallel tests, and package-level code may resolve paths early.
func IsolateUserDirs() (home string, cleanup func(), err error) {
	// Tests that run the Go toolchain (Forge and sandbox builds) find its
	// caches through these same variables. Pin them to where they are now,
	// so isolation doesn't send every build to an empty cache.
	pinGoCaches()

	home, err = os.MkdirTemp("", "gubern-testenv-")
	if err != nil {
		return "", nil, fmt.Errorf("testenv: creating isolated home: %w", err)
	}
	for _, sub := range []string{"config", "cache"} {
		if err := os.MkdirAll(filepath.Join(home, sub), 0o700); err != nil {
			return "", nil, fmt.Errorf("testenv: %w", err)
		}
	}
	for _, v := range userDirVars {
		val := home
		switch v {
		case "APPDATA", "AppData", "XDG_CONFIG_HOME":
			val = filepath.Join(home, "config")
		case "LOCALAPPDATA", "LocalAppData", "XDG_CACHE_HOME":
			val = filepath.Join(home, "cache")
		}
		if err := os.Setenv(v, val); err != nil {
			return "", nil, fmt.Errorf("testenv: setting %s: %w", v, err)
		}
	}
	if err := os.Setenv(marker, home); err != nil {
		return "", nil, err
	}
	return home, func() { _ = os.RemoveAll(home) }, nil
}

// RunIsolated isolates the user directories, runs the package's tests and
// returns their exit code. Use it as os.Exit(testenv.RunIsolated(m)).
func RunIsolated(m *testing.M) int {
	_, cleanup, err := IsolateUserDirs()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer cleanup()
	return m.Run()
}

// RequireIsolated fails the test unless the user config and cache dirs
// resolve inside the isolated home created by IsolateUserDirs.
func RequireIsolated(t *testing.T) {
	t.Helper()
	home := os.Getenv(marker)
	if home == "" {
		t.Fatal("user directories are not isolated: call testenv.RunIsolated from TestMain")
	}
	for name, get := range map[string]func() (string, error){
		"config": os.UserConfigDir,
		"cache":  os.UserCacheDir,
	} {
		dir, err := get()
		if err != nil {
			t.Fatalf("resolving the user %s dir: %v", name, err)
		}
		if !within(dir, home) {
			t.Fatalf("user %s dir %s is outside the isolated home %s", name, dir, home)
		}
	}
}

// pinGoCaches sets GOCACHE, GOPATH and GOMODCACHE to the toolchain's
// defaults (derived from the real user dirs) unless they are already set.
func pinGoCaches() {
	if os.Getenv("GOCACHE") == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			_ = os.Setenv("GOCACHE", filepath.Join(cache, "go-build"))
		}
	}
	if os.Getenv("GOPATH") == "" {
		if h, err := os.UserHomeDir(); err == nil {
			_ = os.Setenv("GOPATH", filepath.Join(h, "go"))
		}
	}
	if os.Getenv("GOMODCACHE") == "" {
		if gp := firstPath(os.Getenv("GOPATH")); gp != "" {
			_ = os.Setenv("GOMODCACHE", filepath.Join(gp, "pkg", "mod"))
		}
	}
}

func firstPath(list string) string {
	if i := strings.IndexRune(list, filepath.ListSeparator); i >= 0 {
		return list[:i]
	}
	return list
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
