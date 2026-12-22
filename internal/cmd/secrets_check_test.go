package cmd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// fakeSecretBackend answers presence checks from a fixed set of names.
type fakeSecretBackend struct {
	set  map[string]string
	fail error
	gets int
}

func (f *fakeSecretBackend) Get(_ context.Context, name string) (string, error) {
	f.gets++
	if f.fail != nil {
		return "", f.fail
	}
	v, ok := f.set[name]
	if !ok {
		return "", os.ErrNotExist
	}
	return v, nil
}
func (f *fakeSecretBackend) Set(context.Context, string, string) error { return nil }
func (f *fakeSecretBackend) List(context.Context) ([]string, error)    { return nil, nil }
func (f *fakeSecretBackend) Delete(context.Context, string) error      { return nil }
func (f *fakeSecretBackend) Ping(context.Context) error                { return nil }

func TestCountSetSecrets_CountsSetAndMissing(t *testing.T) {
	b := &fakeSecretBackend{set: map[string]string{"DB_PASSWORD": "s3cret", "JWT_SECRET": "x"}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	n, err := countSetSecrets(context.Background(), b, "local", []string{"DB_PASSWORD", "JWT_SECRET", "REDIS_PASSWORD"}, log)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("set = %d, want 2", n)
	}
	if b.gets != 3 {
		t.Fatalf("each declared key is checked once; got %d lookups", b.gets)
	}
}

func TestCountSetSecrets_BackendErrorIsFatal(t *testing.T) {
	b := &fakeSecretBackend{fail: errors.New("permission denied")}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := countSetSecrets(context.Background(), b, "vault", []string{"DB_PASSWORD"}, log); err == nil ||
		!strings.Contains(err.Error(), "DB_PASSWORD") {
		t.Fatalf("a backend error must stop startup and name the key, got %v", err)
	}
}

// TestCountSetSecrets_NeverLogsValues guards the reason inject_env was
// removed: startup only checks presence and must not carry values anywhere.
func TestCountSetSecrets_NeverLogsValues(t *testing.T) {
	var logged strings.Builder
	b := &fakeSecretBackend{set: map[string]string{"DB_PASSWORD": "value-that-must-not-appear"}}
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if _, err := countSetSecrets(context.Background(), b, "local", []string{"DB_PASSWORD", "MISSING"}, log); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "value-that-must-not-appear") {
		t.Fatalf("a secret value reached the log:\n%s", logged.String())
	}
}

func TestCheck_ReportsDeprecatedInjectEnv(t *testing.T) {
	t.Setenv("GUBERN_SECRETS_INJECT_ENV", "")
	_ = os.Unsetenv("GUBERN_SECRETS_INJECT_ENV")
	t.Setenv("VORTEX_SECRETS_INJECT_ENV", "")
	_ = os.Unsetenv("VORTEX_SECRETS_INJECT_ENV")

	body := strings.Replace(checkValidConfig, `secrets: {keys: ["a", "b", "c"]}`,
		`secrets: {keys: ["a", "b", "c"], inject_env: true}`, 1)
	out, err := runCheck(t, writeCheckConfig(t, body))
	if err != nil {
		t.Fatalf("a config with the old setting must still pass check: %v\n%s", err, out)
	}
	if !strings.Contains(out, "deprecated") || !strings.Contains(out, "inject_env") {
		t.Fatalf("check should warn that inject_env is ignored:\n%s", out)
	}

	out, err = runCheck(t, writeCheckConfig(t, checkValidConfig))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "deprecated") {
		t.Fatalf("no deprecation expected without the setting:\n%s", out)
	}
}
