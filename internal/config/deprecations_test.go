package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// secrets.inject_env was removed: it promised to inject secrets into managed
// processes, and nothing ever did. These tests keep old configs loading, make
// the leftover visible, and stop the setting from quietly coming back.

func TestInjectEnv_OldConfigStillLoadsAndIsReported(t *testing.T) {
	unsetEnv(t, "GUBERN_SECRETS_INJECT_ENV", "VORTEX_SECRETS_INJECT_ENV")

	for _, v := range []string{"true", "false"} {
		cfg, err := Load(writeConfig(t, validConfig+"\nsecrets: {inject_env: "+v+"}\n"))
		if err != nil {
			t.Fatalf("inject_env: %s must still load: %v", v, err)
		}
		msgs := Deprecations(cfg)
		if len(msgs) != 1 || !strings.Contains(msgs[0], "inject_env") || !strings.Contains(msgs[0], "ignored") {
			t.Fatalf("inject_env: %s: want one deprecation naming it as ignored, got %q", v, msgs)
		}
	}
}

func TestInjectEnv_AbsentReportsNothing(t *testing.T) {
	unsetEnv(t, "GUBERN_SECRETS_INJECT_ENV", "VORTEX_SECRETS_INJECT_ENV")
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if msgs := Deprecations(cfg); len(msgs) != 0 {
		t.Fatalf("no deprecated settings in use, got %q", msgs)
	}
}

func TestInjectEnv_EnvironmentVariableIsReported(t *testing.T) {
	for _, name := range []string{"GUBERN_SECRETS_INJECT_ENV", "VORTEX_SECRETS_INJECT_ENV"} {
		t.Run(name, func(t *testing.T) {
			unsetEnv(t, "GUBERN_SECRETS_INJECT_ENV", "VORTEX_SECRETS_INJECT_ENV")
			t.Setenv(name, "true")
			cfg, err := Load(writeConfig(t, validConfig))
			if err != nil {
				t.Fatal(err)
			}
			msgs := Deprecations(cfg)
			if len(msgs) != 1 || !strings.Contains(msgs[0], name) {
				t.Fatalf("want a deprecation naming %s, got %q", name, msgs)
			}
		})
	}
}

// TestSecrets_HasNoInjectionSwitch fails if a field that switches secret
// injection on comes back to the config. The only inject_env field allowed is
// the pointer that records a leftover setting for the deprecation warning.
func TestSecrets_HasNoInjectionSwitch(t *testing.T) {
	typ := reflect.TypeOf(Secrets{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag := f.Tag.Get("json")
		if strings.HasPrefix(tag, "inject_env") && f.Name != "DeprecatedInjectEnv" {
			t.Errorf("field %s (%s) maps inject_env; the setting is removed", f.Name, tag)
		}
		if f.Type.Kind() == reflect.Bool && strings.Contains(strings.ToLower(f.Name), "inject") {
			t.Errorf("field %s is an injection switch; secrets are never injected", f.Name)
		}
	}
	if !strings.Contains(string(schemaSource(t)), "inject_env?: bool") {
		t.Error("schema must keep inject_env optional (accepted for old configs, no default)")
	}
	if strings.Contains(string(schemaSource(t)), "inject_env: bool | *true") {
		t.Error("schema must not default inject_env to true again")
	}
}

func unsetEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "") // registers restore
		if err := os.Unsetenv(n); err != nil {
			t.Fatal(err)
		}
	}
}

// An SSH password written in the config is reported, without repeating it.
func TestServerPassword_IsReported(t *testing.T) {
	cfg := &Config{Servers: []Server{{Name: "web", KeyPath: "/keys/web"}, {Name: "db", Password: "hunter2-canary"}}}
	got := strings.Join(Deprecations(cfg), "\n")
	if !strings.Contains(got, `"db"`) || strings.Contains(got, `"web"`) || strings.Contains(got, "canary") {
		t.Fatalf("report: %q", got)
	}
}
