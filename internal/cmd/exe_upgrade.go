package cmd

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/update"
)

// Governed executable upgrade (doc 36 §3): the lifecycle around the core in
// exe_maintenance.go. NOT wired into startup or the API in this build: it is
// exercised end to end with disposable fake binaries only; wiring it is its
// own owner decision (it replaces the running program).
//
//  1. discover: a local release bundle folder (version.txt, checksums.txt,
//     checksums.txt.sig, the binary);
//  2. provenance: checksums.txt is signed by the pinned release key; with no
//     pinned key the upgrade is refused (there is no unsigned override);
//  3. digest: the binary's SHA-256 is the signed one;
//  4. platform and static checks: the right executable format and machine
//     for this OS and CPU, sane size, not the running binary again;
//  5. stage: copied into the staging folder and re-hashed;
//  6. approval: a HIGH, human-only approval bound to the running binary's
//     hash, the staged binary's hash and both versions;
//  7. apply (on approval, used once): the audit intent is written first
//     (fail closed); both hashes re-checked; durable marker; rollback copy;
//     swap; marker "swapped";
//  8. controlled restart (a hook: the service manager or a re-exec);
//  9. at the next start, recoverUpgrade: self-check passes → finalize; fails
//     or the swap was cut off → roll back to the approved old binary.

var (
	errUpgradeCandidate = errors.New("maintenance: the upgrade candidate didn't verify")
	errUpgradeSame      = errors.New("maintenance: the candidate is the binary already running")
)

// exeCandidate is a verified bundle.
type exeCandidate struct {
	Dir, Version, Binary, SHA256 string
}

var versionRE = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]{1,40})?$`)

const maxCandidateSize = 512 << 20

// readSmall reads a bundle metadata file with a size cap.
func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is too large", filepath.Base(path))
	}
	return b, nil
}

// verifyCandidate runs steps 2–4 on the bundle in dir.
func verifyCandidate(dir, pubKey, goos, goarch string, minSize int64) (exeCandidate, error) {
	fail := func(format string, a ...any) (exeCandidate, error) {
		return exeCandidate{}, fmt.Errorf("%w: "+format, append([]any{errUpgradeCandidate}, a...)...)
	}
	if pubKey == "" {
		return exeCandidate{}, update.ErrNoPinnedKey
	}
	ver, err := readSmall(filepath.Join(dir, "version.txt"), 64)
	if err != nil {
		return fail("version.txt: %v", err)
	}
	version := strings.TrimSpace(string(ver))
	if !versionRE.MatchString(version) {
		return fail("version %q isn't a release version", version)
	}
	sums, err := readSmall(filepath.Join(dir, "checksums.txt"), 64<<10)
	if err != nil {
		return fail("checksums.txt: %v", err)
	}
	sig, err := readSmall(filepath.Join(dir, "checksums.txt.sig"), 1<<10)
	if err != nil {
		return fail("checksums.txt.sig: %v", err)
	}
	table, err := update.VerifyLocalChecksums(pubKey, sums, sig)
	if err != nil {
		return fail("provenance: %v", err)
	}
	name := update.BinaryNames(goos)[0]
	want := strings.ToLower(table[name])
	if want == "" {
		return fail("the signed checksums don't list %s", name)
	}
	bin := filepath.Join(dir, name)
	fi, err := os.Lstat(bin)
	if err != nil || !fi.Mode().IsRegular() {
		return fail("%s is missing or not a regular file", name)
	}
	if fi.Size() < minSize || fi.Size() > maxCandidateSize {
		return fail("%s is %d bytes, outside the expected size", name, fi.Size())
	}
	got, err := fileSHA256(bin)
	if err != nil {
		return fail("hashing %s: %v", name, err)
	}
	if got != want {
		return fail("%s has SHA-256 %s…, the signed checksum is %s…", name, got[:12], want[:min(12, len(want))])
	}
	if err := checkPlatform(bin, goos, goarch); err != nil {
		return fail("%v", err)
	}
	return exeCandidate{Dir: dir, Version: version, Binary: bin, SHA256: got}, nil
}

// checkPlatform reads the executable header: PE on Windows (machine AMD64 or
// ARM64), ELF on Linux, Mach-O on macOS. A script, archive or a binary for
// another platform is refused.
func checkPlatform(path, goos, goarch string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	hdr := make([]byte, 4096)
	n, _ := io.ReadFull(f, hdr)
	hdr = hdr[:n]
	switch goos {
	case "windows":
		if len(hdr) < 0x40 || !bytes.HasPrefix(hdr, []byte("MZ")) {
			return errors.New("not a Windows executable (no MZ header)")
		}
		off := int(binary.LittleEndian.Uint32(hdr[0x3C:]))
		if off < 0x40 || off+6 > len(hdr) || !bytes.Equal(hdr[off:off+4], []byte("PE\x00\x00")) {
			return errors.New("not a Windows executable (no PE header)")
		}
		machine := binary.LittleEndian.Uint16(hdr[off+4:])
		want := map[string]uint16{"amd64": 0x8664, "arm64": 0xAA64, "386": 0x14c}[goarch]
		if want == 0 || machine != want {
			return fmt.Errorf("built for machine 0x%x, this is %s", machine, goarch)
		}
	case "linux":
		if !bytes.HasPrefix(hdr, []byte("\x7fELF")) || len(hdr) < 20 {
			return errors.New("not a Linux executable (no ELF header)")
		}
		machine := binary.LittleEndian.Uint16(hdr[18:])
		want := map[string]uint16{"amd64": 62, "arm64": 183, "386": 3}[goarch]
		if want == 0 || machine != want {
			return fmt.Errorf("built for ELF machine %d, this is %s", machine, goarch)
		}
	case "darwin":
		if len(hdr) < 8 || !(bytes.HasPrefix(hdr, []byte{0xcf, 0xfa, 0xed, 0xfe}) || bytes.HasPrefix(hdr, []byte{0xca, 0xfe, 0xba, 0xbe})) {
			return errors.New("not a macOS executable (no Mach-O header)")
		}
	default:
		return fmt.Errorf("unsupported platform %s", goos)
	}
	return nil
}

// exeMaintenance proposes and applies upgrades of exe.
type exeMaintenance struct {
	exe, version         string // the running binary and its version
	stagingDir, marker   string
	pubKey, goos, goarch string
	minSize              int64
	approvals            *approvals.Service
	// audit records durably; an error means the step doesn't run (D19).
	audit func(action, resource string, detail map[string]any) error
	// restart restarts into the new binary (the service manager, or a
	// re-exec); tests record the call.
	restart func(exe string) error
	logger  *slog.Logger
	mu      *sync.Mutex
}

type exePlan struct {
	FromSHA, ToSHA, FromVersion, ToVersion, Staged, Reason string
	// Action is exactly what the approval shows; its hash binds the approval.
	Action approvals.Action
}

// ProposeUpgrade verifies and stages the bundle in dir and opens the
// approval that will install it.
func (m exeMaintenance) ProposeUpgrade(ctx context.Context, dir, reason, sessionID, by string) (string, exePlan, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) < 10 || len(reason) > 500 {
		return "", exePlan{}, errors.New("maintenance: give a reason of 10–500 characters for the upgrade")
	}
	c, err := verifyCandidate(dir, m.pubKey, m.goos, m.goarch, m.minSize)
	if err != nil {
		_ = m.audit("maintenance.exe.upgrade_refused", m.exe, map[string]any{"bundle": dir, "why": err.Error(), "by": by})
		return "", exePlan{}, err
	}
	from, err := fileSHA256(m.exe)
	if err != nil {
		return "", exePlan{}, err
	}
	if from == c.SHA256 {
		return "", exePlan{}, errUpgradeSame
	}
	staged, err := stageUpgrade(c.Binary, m.stagingDir, c.SHA256)
	if err != nil {
		return "", exePlan{}, err
	}
	plan := exePlan{FromSHA: from, ToSHA: c.SHA256, FromVersion: m.version, ToVersion: c.Version, Staged: staged, Reason: reason}
	plan.Action = approvals.Action{
		Tool: "exe_upgrade",
		Params: map[string]any{"from_sha256": from, "to_sha256": c.SHA256, "from_version": m.version, "to_version": c.Version,
			"reason": reason, "requested_by": by},
		Command:     fmt.Sprintf("replace the Gubern executable %s → %s", m.version, c.Version),
		Description: fmt.Sprintf("Upgrade Gubern from %s to %s. The release is signed by the pinned key; the old binary is kept for rollback until the new one passes its self-check.", m.version, c.Version),
		Preview:     fmt.Sprintf("Running: %s (sha256 %s)\nNew:     %s (sha256 %s)\nReason:  %s", m.version, from, c.Version, c.SHA256, reason),
	}
	a, err := m.approvals.Create(ctx, approvals.CreateRequest{SessionID: sessionID, Risk: "HIGH RISK", HumanRequired: true, Action: plan.Action})
	if err != nil {
		return "", exePlan{}, err
	}
	_ = m.audit("maintenance.exe.upgrade_proposed", m.exe, map[string]any{"approval": a.ID, "from_sha256": from, "to_sha256": c.SHA256, "to_version": c.Version, "by": by})
	return a.ID, plan, nil
}

// ApplyApproved installs an approved upgrade once: the approval is used up,
// the audit intent written first, both hashes re-checked, the swap made
// recoverable, then the controlled restart.
func (m exeMaintenance) ApplyApproved(ctx context.Context, approvalID string, plan exePlan) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.approvals.Get(approvalID)
	if err != nil {
		return err
	}
	if a.Status != approvals.Approved || a.Tool != "exe_upgrade" || a.ActionHash != approvals.HashAction(plan.Action) ||
		plan.Action.Params["from_sha256"] != plan.FromSHA || plan.Action.Params["to_sha256"] != plan.ToSHA {
		return errors.New("maintenance: the approval doesn't cover this upgrade")
	}
	if _, err := m.approvals.Consume(ctx, a.ID, "exe-upgrade:"+a.ID); err != nil {
		return fmt.Errorf("approval already used: %w", err)
	}
	if err := m.audit("maintenance.exe.upgrade_applying", m.exe, map[string]any{"approval": a.ID, "from_sha256": plan.FromSHA, "to_sha256": plan.ToSHA, "decided_by": a.DecidedBy}); err != nil {
		return fmt.Errorf("maintenance: the audit can't record the upgrade, so it wasn't done: %w", err)
	}
	if err := applyUpgrade(m.exe, plan.Staged, plan.FromSHA, plan.ToSHA, m.marker); err != nil {
		_ = m.audit("maintenance.exe.upgrade_failed", m.exe, map[string]any{"approval": a.ID, "why": err.Error()})
		return err
	}
	_ = m.audit("maintenance.exe.swapped", m.exe, map[string]any{"approval": a.ID, "to_sha256": plan.ToSHA})
	if m.restart != nil {
		if err := m.restart(m.exe); err != nil {
			// Not restarted: the old process keeps running; the next start
			// still finalizes or rolls back from the marker.
			m.logger.Warn("upgrade swapped but the restart failed", "err", err)
		}
	}
	return nil
}

// RecoverAtStart finishes or undoes an upgrade left by a previous process,
// and records the outcome.
func (m exeMaintenance) RecoverAtStart(selfCheck func() error) (string, error) {
	out, err := recoverUpgrade(m.marker, selfCheck)
	if out != "none" {
		detail := map[string]any{"outcome": out}
		if err != nil {
			detail["why"] = err.Error()
		}
		_ = m.audit("maintenance.exe.upgrade_"+strings.ReplaceAll(out, "-", "_"), m.exe, detail)
	}
	return out, err
}
