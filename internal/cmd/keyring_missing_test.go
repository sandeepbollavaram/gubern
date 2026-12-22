package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/keyring"
)

// DR drill D4: an established install whose master.key is lost must not
// silently start with a new key (secrets unreadable, audit chain broken).
func TestMasterKeyMissing_FailsClosedForAnEstablishedInstall(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "master.key")
	t.Setenv("GUBERN_MASTER_KEY_FILE", key)
	t.Setenv(keyring.EnvMasterKey, "")
	t.Setenv(EnvAcceptNewMasterKey, "")
	t.Cleanup(func() { masterKeyReplaced = false })

	// First run (no marker): creating the key is expected.
	if err := checkMasterKeyPresent(); err != nil {
		t.Fatalf("first run refused: %v", err)
	}
	// An established install: the marker exists and the key is present.
	if err := os.WriteFile(migrationMarkerPath(), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkMasterKeyPresent(); err != nil {
		t.Fatalf("a present key was refused: %v", err)
	}
	// The key is lost: refuse, with the way out named.
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	err := checkMasterKeyPresent()
	if !errors.Is(err, ErrMasterKeyMissing) {
		t.Fatalf("a lost master key didn't fail closed: %v", err)
	}
	if masterKeyReplaced {
		t.Fatal("refusal marked the key as replaced")
	}
	// Explicit override: allowed, and recorded for the audit chain.
	t.Setenv(EnvAcceptNewMasterKey, "1")
	if err := checkMasterKeyPresent(); err != nil || !masterKeyReplaced {
		t.Fatalf("override: err %v replaced %v", err, masterKeyReplaced)
	}
	// An operator-supplied key is never second-guessed.
	masterKeyReplaced = false
	t.Setenv(EnvAcceptNewMasterKey, "")
	t.Setenv(keyring.EnvMasterKey, "inline")
	if err := checkMasterKeyPresent(); err != nil {
		t.Fatalf("inline key refused: %v", err)
	}
}
