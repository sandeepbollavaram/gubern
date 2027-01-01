package sandbox

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Record the decision without failing or skipping the test that checks it.
type prerequisiteResult struct {
	failure string
	skip    string
}

func (*prerequisiteResult) Helper() {}
func (r *prerequisiteResult) Fatalf(format string, args ...any) {
	r.failure = fmt.Sprintf(format, args...)
}
func (r *prerequisiteResult) Skipf(format string, args ...any) {
	r.skip = fmt.Sprintf(format, args...)
}

func TestRequireSandbox(t *testing.T) {
	for _, tc := range []struct {
		name, required string
		available      bool
		failure, skip  string
	}{
		{"optional missing", "", false, "", "no sandbox: unavailable"},
		{"required missing", "1", false, "no sandbox: unavailable", ""},
		{"optional available", "", true, "", ""},
		{"required available", "1", true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GUBERN_SANDBOX_REQUIRED", tc.required)
			var result prerequisiteResult
			requireSandbox(&result, tc.available, "unavailable")
			if result.failure != tc.failure || result.skip != tc.skip {
				t.Fatalf("got %+v, want failure %q skip %q", result, tc.failure, tc.skip)
			}
		})
	}
}

func TestModeWithoutAdapter(t *testing.T) {
	missing := func(Config) (Sandbox, error) { return nil, ErrUnavailable }
	for _, mode := range []Mode{ModeRequired, ModeIsolated} {
		box, _, err := newWithAdapter(Config{Mode: mode}, missing)
		if box != nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), string(mode)) {
			t.Errorf("%s: got %v, %v", mode, box, err)
		}
	}
	for _, mode := range []Mode{"", ModeAuto} {
		box, info, err := newWithAdapter(Config{Mode: mode}, missing)
		if err != nil || box != nil || info.Level != LevelNone || info.Mode != ModeAuto || info.Reason == "" {
			t.Errorf("auto: got %v, %+v, %v", box, info, err)
		}
	}
}

func TestModeOffAndUnknownNeverProbe(t *testing.T) {
	probe := func(Config) (Sandbox, error) {
		t.Fatal("unexpected adapter probe")
		return nil, ErrUnavailable
	}
	if box, info, err := newWithAdapter(Config{Mode: ModeOff}, probe); err != nil || box != nil || info.Level != LevelNone {
		t.Fatalf("off: got %v, %+v, %v", box, info, err)
	}
	if _, _, err := newWithAdapter(Config{Mode: "unknown"}, probe); err == nil {
		t.Fatal("unknown mode accepted")
	}
}
