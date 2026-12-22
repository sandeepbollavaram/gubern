package testenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(RunIsolated(m)) }

func TestIsolateUserDirs_RedirectsConfigAndCache(t *testing.T) {
	RequireIsolated(t)
	home := os.Getenv(marker)
	cfg, _ := os.UserConfigDir()
	cache, _ := os.UserCacheDir()
	if cfg == cache {
		t.Fatalf("config and cache dirs should differ, both %s", cfg)
	}
	for _, d := range []string{cfg, cache} {
		if !within(d, home) {
			t.Fatalf("%s is outside %s", d, home)
		}
	}
}

func TestIsolateUserDirs_KeepsGoCachesOutsideTheIsolatedHome(t *testing.T) {
	home := os.Getenv(marker)
	for _, v := range []string{"GOCACHE", "GOMODCACHE"} {
		val := os.Getenv(v)
		if val == "" {
			t.Fatalf("%s should be pinned", v)
		}
		if within(val, home) {
			t.Fatalf("%s=%s points into the isolated home; builds would start cold", v, val)
		}
	}
}

func TestWithin(t *testing.T) {
	root := filepath.Join("a", "b")
	for path, want := range map[string]bool{
		filepath.Join("a", "b"):       true,
		filepath.Join("a", "b", "c"):  true,
		filepath.Join("a", "bc"):      false,
		filepath.Join("a"):            false,
		filepath.Join("a", "b", ".."): false,
	} {
		if got := within(path, root); got != want {
			t.Errorf("within(%q, %q) = %t, want %t", path, root, got, want)
		}
	}
}
