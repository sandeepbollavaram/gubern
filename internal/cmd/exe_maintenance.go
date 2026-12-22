package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Executable maintenance (doc 36 §3): the core of a governed upgrade of the
// Gubern binary, built and tested against disposable files. NOT wired into
// startup or the API yet: the approval flow (a hash-bound HIGH approval at
// the PC with a step-up) and the restart come with its own milestone.
//
// The protocol, recoverable at every step:
//  1. stage: copy the new binary into a staging dir and check its SHA-256;
//  2. apply (after approval): re-check the running binary is still the one
//     approved (from) and the staged one is the one approved (to); write a
//     durable marker {state: "swapping"}; move the binary aside (.old);
//     put the staged one in place; mark {state: "swapped"};
//  3. recover (at the next start): "swapping" means the swap was cut off:
//     if the binary in place isn't the new one, put the old one back;
//     "swapped" means the new binary started: run its self-check; pass →
//     confirm (remove .old and the marker); fail → roll back and report.

// Executable-maintenance errors.
var (
	errExeHash     = errors.New("maintenance: a binary doesn't have the hash that was approved")
	errExeNoMarker = errors.New("maintenance: no upgrade in progress")
)

// upgradeMarker records an upgrade in progress.
type upgradeMarker struct {
	State string    `json:"state"` // swapping, swapped
	Exe   string    `json:"exe"`
	From  string    `json:"from_sha256"`
	To    string    `json:"to_sha256"`
	At    time.Time `json:"at"`
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeMarker writes the marker durably (temp file, fsync, rename).
func writeMarker(path string, m upgradeMarker) error {
	b, _ := json.Marshal(m)
	f, err := os.CreateTemp(filepath.Dir(path), ".upgrade-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func readMarker(path string) (upgradeMarker, error) {
	var m upgradeMarker
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return m, errExeNoMarker
	}
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

func copyFileSynced(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// stageUpgrade copies src into stagingDir and checks it has wantSHA.
func stageUpgrade(src, stagingDir, wantSHA string) (string, error) {
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(stagingDir, "gubern.staged")
	if err := copyFileSynced(src, dst); err != nil {
		return "", err
	}
	got, err := fileSHA256(dst)
	if err != nil {
		return "", err
	}
	if got != wantSHA {
		_ = os.Remove(dst)
		return "", fmt.Errorf("%w: staged %s, want %s", errExeHash, got[:12], wantSHA[:12])
	}
	return dst, nil
}

// applyUpgrade swaps exe for staged after re-checking both hashes.
func applyUpgrade(exe, staged, fromSHA, toSHA, markerPath string) error {
	if cur, err := fileSHA256(exe); err != nil || cur != fromSHA {
		return fmt.Errorf("%w: the running binary changed since approval", errExeHash)
	}
	if st, err := fileSHA256(staged); err != nil || st != toSHA {
		return fmt.Errorf("%w: the staged binary changed since approval", errExeHash)
	}
	m := upgradeMarker{State: "swapping", Exe: exe, From: fromSHA, To: toSHA, At: time.Now().UTC()}
	if err := writeMarker(markerPath, m); err != nil {
		return err
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		_ = os.Remove(markerPath)
		return err
	}
	if err := copyFileSynced(staged, exe); err != nil {
		_ = os.Remove(exe)
		_ = os.Rename(old, exe)
		_ = os.Remove(markerPath)
		return err
	}
	m.State = "swapped"
	return writeMarker(markerPath, m)
}

// recoverUpgrade finishes or undoes an upgrade at start. selfCheck runs the
// new binary's checks (config loads, stores open, audit verifies). It
// returns the outcome: "none", "rolled-back" (swap cut off, or the
// self-check failed) or "confirmed".
func recoverUpgrade(markerPath string, selfCheck func() error) (string, error) {
	m, err := readMarker(markerPath)
	if errors.Is(err, errExeNoMarker) {
		return "none", nil
	}
	if err != nil {
		return "", err
	}
	old := m.Exe + ".old"
	rollback := func(why error) (string, error) {
		if _, serr := os.Stat(old); serr == nil {
			_ = os.Remove(m.Exe)
			if rerr := os.Rename(old, m.Exe); rerr != nil {
				return "", fmt.Errorf("maintenance: rollback failed (%v) after: %w", rerr, why)
			}
		}
		if cur, _ := fileSHA256(m.Exe); cur != m.From {
			return "", fmt.Errorf("maintenance: after rollback the binary isn't the approved old one: %w", why)
		}
		_ = os.Remove(markerPath)
		return "rolled-back", why
	}
	switch m.State {
	case "swapping":
		return rollback(errors.New("the upgrade was interrupted mid-swap"))
	case "swapped":
		if cur, _ := fileSHA256(m.Exe); cur != m.To {
			return rollback(fmt.Errorf("%w: the binary in place isn't the approved new one", errExeHash))
		}
		if selfCheck != nil {
			if err := selfCheck(); err != nil {
				return rollback(fmt.Errorf("the new binary failed its self-check: %w", err))
			}
		}
		_ = os.Remove(old)
		if err := os.Remove(markerPath); err != nil {
			return "", err
		}
		return "confirmed", nil
	default:
		return "", fmt.Errorf("maintenance: unknown upgrade state %q", m.State)
	}
}
