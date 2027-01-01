package forge

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

type fakeBox struct{ level sandbox.Level }

func (f fakeBox) Info() sandbox.Info {
	return sandbox.Info{Adapter: "fake-" + string(f.level), Level: f.level, Platform: "Testland"}
}
func (fakeBox) Prepare(*exec.Cmd, sandbox.Policy) (sandbox.Process, error) { return nil, nil }

func TestSandboxPlan(t *testing.T) {
	home := t.TempDir()
	cfg := sandbox.Config{Limits: sandbox.Limits{MaxProcesses: 64, Home: home}}
	if box, _, _, label, err := (sandboxSet{}).plan("go", "/w"); err != nil || box != nil || label != "none" {
		t.Errorf("no box: %v %q", box, label)
	}
	// Contained: every build, network on, the build folder writable.
	box, p, env, label, err := sandboxSet{box: fakeBox{sandbox.LevelContained}, cfg: cfg}.plan("flutter", "/w")
	if err != nil || box == nil || label != "fake-contained" || p.Writable != "/w" || p.Network != sandbox.NetworkOn || len(env) != 0 {
		t.Errorf("contained flutter: %v %+v %v %q", box, p, env, label)
	}
	// Isolated: go builds get their caches in a private home that no workspace
	// shares...
	box, p, env, label, err = sandboxSet{box: fakeBox{sandbox.LevelIsolated}, cfg: cfg}.plan("go", "/w")
	if err != nil || box == nil || label != "fake-isolated" || !strings.Contains(strings.Join(env, " "), "GOMODCACHE="+filepath.Join(p.Home, "go", "pkg", "mod")) ||
		filepath.Dir(p.Home) != filepath.Clean(home) || p.Home == cfg.Limits.ForWorkspace("/w").Home {
		t.Errorf("isolated go: %v %+v %v %q", box, p, env, label)
	}
	// ...flutter builds can't be isolated, and the label says why.
	box, _, _, label, err = sandboxSet{box: fakeBox{sandbox.LevelIsolated}, cfg: cfg}.plan("flutter", "/w")
	if err != nil || box != nil || !strings.HasPrefix(label, "none (flutter writes into its own SDK") {
		t.Errorf("isolated flutter: %v %q", box, label)
	}
}

// Sandbox prepares a process before launch and receives Started just after it.
type recordingBox struct {
	fakeBox
	prepared int
	started  int
}

func (b *recordingBox) Prepare(*exec.Cmd, sandbox.Policy) (sandbox.Process, error) {
	b.prepared++
	return b, nil
}

func (b *recordingBox) Started(*exec.Cmd) error {
	b.started++
	return nil
}

func (*recordingBox) Close() {}
func (*recordingBox) Kill()  {}

func TestIsolatedBuildRefusal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		level sandbox.Level
		stack StackChoice
	}{
		{"missing", sandbox.LevelNone, StackChoice{Backend: "go"}},
		{"contained", sandbox.LevelContained, StackChoice{Backend: "go"}},
		{"flutter", sandbox.LevelIsolated, StackChoice{Frontend: "flutter"}},
		{"mixed", sandbox.LevelIsolated, StackChoice{Backend: "go", Frontend: "flutter"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "go.mod", "module example.com/test\n\ngo 1.26\n")
			rec := &recordingBox{fakeBox: fakeBox{tc.level}}
			set := sandboxSet{cfg: sandbox.Config{Mode: sandbox.ModeIsolated}}
			if tc.level != sandbox.LevelNone {
				set.box = rec
			}
			builder := NewBuildAgent(BuildConfig{SandboxDir: dir, Stack: tc.stack, box: set})
			command, _, _ := builder.buildCommand()
			if _, _, _, _, err := set.plan(command, dir); !errors.Is(err, ErrBuildIsolationRequired) {
				t.Fatalf("plan: %v", err)
			}
			out, err := builder.Build(t.Context())
			if out.Success || !errors.Is(err, ErrBuildIsolationRequired) || !strings.Contains(err.Error(), command) {
				t.Fatalf("build: %+v, %v", out, err)
			}
			deps := NewDependencyAgent(DepConfig{SandboxDir: dir, box: set})
			if err := deps.Install(t.Context(), tc.stack); !errors.Is(err, ErrBuildIsolationRequired) {
				t.Fatalf("dependencies: %v", err)
			}
			if rec.prepared != 0 || rec.started != 0 {
				t.Fatalf("refused build prepared %d, started %d", rec.prepared, rec.started)
			}
		})
	}
}

func TestIsolatedGoBuild(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/test\n\ngo 1.26\n")
	writeFile(t, dir, "test.go", "package example\n")
	rec := &recordingBox{fakeBox: fakeBox{sandbox.LevelIsolated}}
	set := sandboxSet{box: rec, cfg: sandbox.Config{Mode: sandbox.ModeIsolated}}
	stack := StackChoice{Backend: "go"}
	deps := NewDependencyAgent(DepConfig{SandboxDir: dir, box: set})
	if err := deps.Install(t.Context(), stack); err != nil {
		t.Fatal(err)
	}
	builder := NewBuildAgent(BuildConfig{SandboxDir: dir, Stack: stack, box: set})
	out, err := builder.Build(t.Context())
	if err != nil || !out.Success || out.Sandbox != "fake-isolated" {
		t.Fatalf("build: %+v, %v", out, err)
	}
	// go mod tidy, go version and go build all use the adapter.
	if rec.prepared != 3 || rec.started != 3 {
		t.Fatalf("prepared %d, started %d", rec.prepared, rec.started)
	}
}

func TestLegacyBuildModes(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.ModeAuto, sandbox.ModeRequired, sandbox.ModeOff} {
		set := sandboxSet{cfg: sandbox.Config{Mode: mode}}
		if box, _, _, label, err := set.plan("go", "/w"); err != nil || box != nil || label != "none" {
			t.Errorf("%s without adapter: %q, %v", mode, label, err)
		}
		set.box = fakeBox{sandbox.LevelContained}
		if box, _, _, _, err := set.plan("flutter", "/w"); err != nil || box == nil {
			t.Errorf("%s contained flutter: %v, %v", mode, box, err)
		}
		set.box = fakeBox{sandbox.LevelIsolated}
		if box, _, _, label, err := set.plan("flutter", "/w"); err != nil || box != nil || !strings.HasPrefix(label, "none (") {
			t.Errorf("%s flutter fallback: %q, %v", mode, label, err)
		}
	}
}

// A real go build under this platform's sandbox succeeds and says where it ran.
func TestBuild_GoInTheRealSandbox(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	box, info, err := sandbox.New(sandbox.Config{Mode: sandbox.ModeAuto, Limits: sandbox.Limits{MaxProcesses: 256}})
	if err != nil || box == nil {
		t.Skipf("no sandbox here: %v %s", err, info.Reason)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":  "module example.com/hello\n\ngo 1.21\n",
		"main.go": "package main\n\nfunc main() { println(\"hi\") }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b := NewBuildAgent(BuildConfig{SandboxDir: dir, Stack: StackChoice{Backend: "go"},
		box: sandboxSet{box: box, cfg: sandbox.Config{Limits: sandbox.Limits{MaxProcesses: 256, Home: t.TempDir()}}}})
	out, err := b.Build(context.Background())
	if err != nil || !out.Success || out.Sandbox != info.Adapter {
		t.Fatalf("build: %+v %v", out, err)
	}
}
