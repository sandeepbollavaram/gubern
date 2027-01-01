//go:build integration

// Package testutil provides helpers for Gubern's integration tests: building
// the binary, starting and stopping a real vortex process, and talking to its
// management API. It is compiled only under the `integration` build tag so it
// never bloats normal builds.
//
// Every server a test starts gets its own free loopback port for the
// management API (GUBERN_API_LISTEN), and every helper talks to that port. No
// test may assume the default :9090: a developer's own server usually holds
// it, and on Windows a test server binding 127.0.0.1:9090 would shadow it
// (both binds succeed) and receive traffic meant for the other process.
package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// freeLoopbackAddr returns 127.0.0.1:<port> for a port the OS reports free.
// The listener is closed before returning; startWithHome then waits until the
// port can be bound again, so a lingering predecessor can't hold it.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding a free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// BuildBinary compiles the vortex binary into a temp directory and returns its
// path. The build runs from the repository root (two levels up from this
// package). The binary is removed when the test finishes.
func BuildBinary(t *testing.T) string {
	t.Helper()
	if sharedBinary != "" {
		return sharedBinary
	}
	dir := t.TempDir()
	name := "gubern"
	if runtime.GOOS == "windows" {
		name = "gubern.exe"
	}
	bin := filepath.Join(dir, name)

	repoRoot := moduleRoot(t)

	cmd := exec.Command("go", "build", "-o", bin, "./cmd/gubern")
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building gubern binary: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = os.Remove(bin) })
	return bin
}

// sharedBinary, when set, is returned by BuildBinary instead of compiling a
// fresh binary for every test.
var sharedBinary string

// SetSharedBinary makes BuildBinary return bin (built once, typically by
// BuildBinaryInto from TestMain). The integration suite calls BuildBinary in
// about a hundred tests, and a full link each time cost minutes per test on
// slow filesystems.
func SetSharedBinary(bin string) { sharedBinary = bin }

// BuildBinaryInto compiles the vortex binary into destDir and returns its path,
// WITHOUT registering any per-test cleanup. Callers own destDir's lifetime —
// use this from TestMain to build a binary once and share it across a whole
// suite (BuildBinary ties the binary to a single test via t.TempDir/t.Cleanup,
// which deletes it when that one test finishes).
func BuildBinaryInto(destDir string) (string, error) {
	name := "gubern"
	if runtime.GOOS == "windows" {
		name = "gubern.exe"
	}
	bin := filepath.Join(destDir, name)

	root, err := moduleRootFromWD()
	if err != nil {
		return "", err
	}
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/gubern")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building gubern binary: %w\n%s", err, out)
	}
	return bin, nil
}

// moduleRootFromWD is the non-testing form of moduleRoot for use outside a test.
func moduleRootFromWD() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate go.mod above %s", dir)
		}
		dir = parent
	}
}

// moduleRoot walks up from the test's working directory until it finds the
// directory containing go.mod, returning its absolute path.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod above %s", dir)
		}
		dir = parent
	}
}

// VortexProcess is a running vortex server under test.
type VortexProcess struct {
	Cmd        *exec.Cmd
	ConfigPath string
	APIAddr    string
	BinaryPath string
	// ConfigHome is the isolated user-config dir shared by the server child
	// AND every CLI invocation via Run — both sides must derive the same
	// master key (audit verify) while the developer's real config stays out.
	ConfigHome string
	// apiListen is the host:port this process's management API binds
	// (GUBERN_API_LISTEN); APIAddr is the same address as a URL.
	apiListen string
	// Env is added to the child's environment (and to Run's).
	Env []string
	// dir is the child's working folder ("" = the test's). The pidfile is
	// kept there, so two servers running at once need one each.
	dir     string
	stopped bool
	logBuf  syncBuffer
}

// env returns the child environment with the isolated config home applied.
// On Windows, UserConfigDir uses APPDATA and UserCacheDir uses LOCALAPPDATA;
// both must be redirected or the child shares the developer's real
// %LocalAppData%\vortex (memory, default apikeys path, audit) across tests.
func (p *VortexProcess) env() []string {
	return append(append(os.Environ(),
		"XDG_CONFIG_HOME="+p.ConfigHome,
		"XDG_CACHE_HOME="+p.ConfigHome,
		"AppData="+p.ConfigHome,
		"APPDATA="+p.ConfigHome,
		"LocalAppData="+p.ConfigHome,
		"LOCALAPPDATA="+p.ConfigHome,
		// Keep every listener on loopback: tests talk to 127.0.0.1 only, and
		// binding all interfaces opens ports to the network (and raises a
		// Windows Firewall prompt per freshly built binary).
		"GUBERN_API_LISTEN="+p.apiListen,
		"GUBERN_EDGE_BIND_HOST=127.0.0.1",
	), p.Env...)
}

// Logs returns the child process's captured stdout+stderr so far.
func (p *VortexProcess) Logs() string { return p.logBuf.String() }

// syncBuffer is a goroutine-safe bytes buffer: the child process writes to it
// concurrently while a test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// StartVortex starts `<bin> start --config <configPath> --log-level debug`,
// waits for /health to answer 200 (up to 5s), and returns the process. The
// process is stopped on test cleanup.
func StartVortex(t *testing.T, bin, configPath string) *VortexProcess {
	return StartVortexWithArgs(t, bin, configPath)
}

// StartVortexWithArgs is StartVortex with extra start flags (e.g. "--team").
func StartVortexWithArgs(t *testing.T, bin, configPath string, extraArgs ...string) *VortexProcess {
	t.Helper()
	return startWithHome(t, bin, configPath, t.TempDir(), freeLoopbackAddr(t), nil, "", extraArgs...)
}

// StartVortexMember starts one member of a cluster: its API listens on
// apiListen, env is added to its environment, and it runs in a folder of its
// own. bin and configPath must be absolute.
func StartVortexMember(t *testing.T, bin, configPath, apiListen string, env []string) *VortexProcess {
	t.Helper()
	return startWithHome(t, bin, configPath, t.TempDir(), apiListen, env, t.TempDir())
}

// Kill ends the server abruptly (SIGKILL / TerminateProcess): no shutdown
// hooks run, like a crash or kill -9.
func (p *VortexProcess) Kill(t *testing.T) {
	t.Helper()
	if p.stopped {
		return
	}
	_ = p.Cmd.Process.Kill()
	_, _ = p.Cmd.Process.Wait()
	p.stopped = true
}

// Restart starts a new server with the same config, config home and API
// address, so it opens the same stores (event log, approvals, keys) as p and
// clients keep the same URL. p must have stopped.
func (p *VortexProcess) Restart(t *testing.T, extraArgs ...string) *VortexProcess {
	t.Helper()
	return startWithHome(t, p.BinaryPath, p.ConfigPath, p.ConfigHome, p.apiListen, p.Env, p.dir, extraArgs...)
}

func startWithHome(t *testing.T, bin, configPath, home, apiListen string, env []string, dir string, extraArgs ...string) *VortexProcess {
	t.Helper()
	// Wait until this server's own port can be bound, so this process (not a
	// lingering predecessor; Restart reuses the port) answers /health.
	if err := waitPortFree(t, apiListen, 10*time.Second); err != nil {
		t.Fatalf("management API port %s still busy after wait: %v", apiListen, err)
	}

	args := append([]string{"start", "--config", configPath, "--log-level", "debug"}, extraArgs...)
	cmd := exec.Command(bin, args...)
	// Isolate the user config dir: the developer's real ai-provider.json (from
	// `gubern setup`) must not leak into the child, or gateway-dependent tests
	// (e.g. forge-disabled-without-AI) behave differently per machine. ONE dir
	// is shared by the server and Run-invoked CLI calls (see env()).
	p := &VortexProcess{
		ConfigPath: configPath,
		APIAddr:    "http://" + apiListen,
		BinaryPath: bin,
		ConfigHome: home,
		apiListen:  apiListen,
		Env:        env,
		dir:        dir,
	}
	cmd.Env, cmd.Dir = p.env(), dir
	// Tee child output to both os.Stderr (visible while debugging) and an
	// in-memory buffer so tests can assert on startup log lines.
	out := io.MultiWriter(os.Stderr, &p.logBuf)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting vortex: %v", err)
	}
	p.Cmd = cmd
	t.Cleanup(func() {
		if !p.stopped {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})

	// Readiness is tied to THIS child's own log output, not just a /health 200
	// (a stale predecessor still holding the port would also answer 200, yielding
	// the wrong server). The management API starts serving before the later
	// subsystems (studio, agents, webhooks) are wired onto it, so waiting for
	// "management API listening" alone races tests that hit those endpoints
	// immediately. "Gubern started" is logged only after all wiring completes.
	wait := startTimeout()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if strings.Contains(p.logBuf.String(), "Gubern started") {
			resp, err := http.Get(p.APIAddr + "/health")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return p
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	dumpStacks(p)
	t.Fatalf("vortex did not become healthy within %s:\n%s", wait, p.logBuf.String())
	return nil
}

// waitPortFree blocks until addr can be bound (a prior server has fully released
// it, including any TIME_WAIT) or returns an error when the timeout elapses.
// It actually listens on the port rather than dialing, so a predecessor in
// TIME_WAIT does not pass. Callers must treat a non-nil error as fatal: starting
// anyway would race a stale listener (health 200 + wrong API key store).
func waitPortFree(t *testing.T, addr string, timeout time.Duration) error {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			_ = ln.Close()
			// Briefly let the kernel release the just-closed listener before the
			// child binds it.
			time.Sleep(50 * time.Millisecond)
			return nil
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	if last == nil {
		last = fmt.Errorf("port %s still in use", addr)
	}
	return fmt.Errorf("waitPortFree(%s): %w", addr, last)
}

// Stop stops the running process and waits up to 10s for it to exit cleanly.
func (p *VortexProcess) Stop(t *testing.T) {
	t.Helper()
	if p.stopped {
		return
	}
	stopProcess(t, p)
	p.stopped = true
}

// MarkStopped records that the process has already exited (e.g. via the
// /internal/shutdown endpoint) so the cleanup hook does not try to kill it.
func (p *VortexProcess) MarkStopped() {
	p.stopped = true
	// Reap the child so it does not linger as a zombie.
	go func() { _, _ = p.Cmd.Process.Wait() }()
}

// Health fetches and parses GET /health, returning the JSON body as a map.
func (p *VortexProcess) Health(t *testing.T) map[string]any {
	t.Helper()
	resp, err := http.Get(p.APIAddr + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading /health body: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("parsing /health JSON: %v\n%s", err, body)
	}
	return m
}

// Run executes the vortex binary with args under the process's isolated
// config home, returning combined output and the exit code. It does not fail
// the test on a non-zero exit — the caller decides.
func (p *VortexProcess) Run(t *testing.T, args ...string) (string, int) {
	t.Helper()
	return runBinary(t, p.BinaryPath, p.env(), "", args...)
}

// RunBinary runs bin with args in an isolated environment (see
// RunBinaryIsolated), returning combined stdout+stderr and the exit code.
func RunBinary(t *testing.T, bin string, args ...string) (string, int) {
	t.Helper()
	out, code, _ := RunBinaryIsolated(t, bin, args...)
	return out, code
}

// RunBinaryIsolated runs bin with args with a fresh, empty config and cache
// home, a management API address no server uses and that home as its working
// directory (so relative paths such as the pidfile resolve there), and also
// returns the address as a URL. A server-less command ("stop", "status", or a
// "start" that fails) therefore can't reach the developer's running server,
// find its pidfile, or touch their real state.
func RunBinaryIsolated(t *testing.T, bin string, args ...string) (string, int, string) {
	t.Helper()
	p := &VortexProcess{ConfigHome: t.TempDir(), apiListen: freeLoopbackAddr(t)}
	out, code := runBinary(t, bin, p.env(), p.ConfigHome, args...)
	return out, code, "http://" + p.apiListen
}

// runBinary runs bin with args and env (nil = inherit) in dir ("" = the test's
// working directory). A 30s context guards against hangs.
func runBinary(t *testing.T, bin string, env []string, dir string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Dir = dir
	// On a hang, ask for goroutine stacks (SIGQUIT on Unix) rather than a
	// silent kill, so the failure output shows where it was stuck.
	cmd.Cancel = func() error { return quitForStacks(cmd.Process) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return string(out), code
}

// WriteTestConfig writes content to a temp file and returns its path; the file
// is removed on cleanup.
func WriteTestConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "gubern.cue")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("writing test config: %v", err)
	}
	return p
}

// startTimeout is how long StartVortex waits for "Gubern started". Startup
// takes ~3s on an idle machine; on a loaded one (e.g. a WSL VM sharing CPU
// with host builds) it can exceed 15s. GUBERN_TEST_START_TIMEOUT (a Go
// duration) raises it for such runs; the default is unchanged for CI.
func startTimeout() time.Duration {
	if v := os.Getenv("GUBERN_TEST_START_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return 15 * time.Second
}
