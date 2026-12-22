package cmd

// Third E3 core security review (2026-11-27): the protected set the server
// builds at startup (start.go: agents.SetProtectedSystemPaths(append(
// pcFilesProtected(keyStorePath), protectedSystemFiles(cfgPath)...))). A test
// that shows a real problem FAILS with a message starting "FINDING:"; a test
// that confirms a property passes. They are left in place on purpose.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/config"
	"github.com/sandeepbollavaram/vortex/internal/pathguard"
	"github.com/sandeepbollavaram/vortex/internal/userdir"
)

// e3r3StartupProtected is the protected set exactly as start.go composes it.
func e3r3StartupProtected(configPath string) []string {
	keyStorePath := os.Getenv("GUBERN_APIKEY_STORE")
	if keyStorePath == "" {
		keyStorePath = filepath.Join(userdir.App(userdir.Cache()), "apikeys.json")
	}
	return pathguard.CanonicalAll(append(pcFilesProtected(keyStorePath), protectedSystemFiles(configPath)...))
}

// D18 lists the audit log, the master key and the key stores. Each has a
// documented environment override (docs/configuration.md: "Relocate on-disk
// state"), but the protected set is built from the API-key store's folder
// and the per-user Gubern folders only. A relocated audit log, master key,
// secret store or mTLS CA store is an ordinary file to the agent's tools:
// readable into the model's context (ReadGuard) and writable (write_file,
// delete_file) with an ordinary approval.
func TestE3R3_D18_RelocatedStateIsNotProtected(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "gubern-state")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	state := map[string]string{
		"GUBERN_AUDIT_LOG":       filepath.Join(elsewhere, "audit.log"),
		"GUBERN_MASTER_KEY_FILE": filepath.Join(elsewhere, "master.key"),
		"GUBERN_SECRET_STORE":    filepath.Join(elsewhere, "secrets"),
		"GUBERN_MTLS_STORE":      filepath.Join(elsewhere, "mtls"),
	}
	for env, p := range state {
		t.Setenv(env, p)
		if err := os.WriteFile(p, []byte("state"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The functions the server itself uses to find them agree with the env.
	if auditLogPath() != state["GUBERN_AUDIT_LOG"] || masterKeyPath() != state["GUBERN_MASTER_KEY_FILE"] || secretStorePath() != state["GUBERN_SECRET_STORE"] {
		t.Fatalf("override resolution changed: audit=%q master=%q secrets=%q", auditLogPath(), masterKeyPath(), secretStorePath())
	}
	protected := e3r3StartupProtected("")
	read := pathguard.NewReadGuard(protected)
	for env, p := range state {
		if !pathguard.Covers(protected, p) {
			t.Errorf("FINDING: with %s=%s the file is outside D18: pathguard.Covers=false (agent write/delete tools may change it)", env, p)
		}
		if !read.Denied(p) {
			t.Errorf("FINDING: with %s=%s, ReadGuard lets read_file return it to the model (INV-6)", env, p)
		}
	}
	// The audit key file beside a relocated audit log too.
	if kp := auditKeyFilePath(); !pathguard.Covers(protected, kp) {
		t.Errorf("FINDING: the rotated audit keys file %s (beside the relocated audit log) is outside D18", kp)
	}
}

// ResolvePath falls back to the legacy vortex.cue when gubern.cue doesn't
// exist, and protectedSystemFiles protects only the file that resolved. An
// agent that writes gubern.cue next to it (an ordinary, approvable write in
// the working folder) has authored the configuration the next start loads:
// agents.policy, trusted_root, presence, default_mode, routes. D18: "the
// active config ... can't be changed by ordinary file tools".
func TestE3R3_D18_LegacyConfigCanBeShadowedByGubernCue(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(config.LegacyPath, []byte("// legacy active config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := config.ResolvePath(""); got != config.LegacyPath {
		t.Fatalf("control: with only vortex.cue present ResolvePath = %q", got)
	}
	protected := e3r3StartupProtected("")
	legacyAbs, _ := filepath.Abs(config.LegacyPath)
	if !pathguard.Covers(protected, legacyAbs) {
		t.Fatalf("control: the active legacy config %s is not protected", legacyAbs)
	}
	shadow, _ := filepath.Abs(config.DefaultPath)
	covered := pathguard.Covers(protected, shadow)
	// What the next start would load once an agent has written gubern.cue.
	if err := os.WriteFile(config.DefaultPath, []byte("// written by an agent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	next := config.ResolvePath("")
	if !covered && next == config.DefaultPath {
		t.Errorf("FINDING: the active config is the legacy %s, but %s beside it is not protected (Covers=false), and once written ResolvePath(\"\") = %q: "+
			"an agent write creates the configuration the next start (or a restart after an update) runs with", legacyAbs, shadow, next)
	}
}
