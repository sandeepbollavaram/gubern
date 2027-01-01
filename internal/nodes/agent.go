package nodes

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/pathguard"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
	gtls "github.com/sandeepbollavaram/vortex/internal/tls"
)

// The node's side: enrol once, then poll the control plane, check each grant
// and run it in the sandbox.

// Node timings. A node that hasn't reached the control plane for lostAfter
// kills what it is running: it could no longer learn of a stop.
const (
	pollHold    = 5 * time.Second
	lostAfter   = 10 * time.Second
	retryEvery  = time.Second
	maxRunning  = 4
	maxResponse = 1 << 20
	// maxOutput caps each of stdout and stderr in a report, so that even
	// fully escaped it fits the server's 1 MiB limit: a command that ran must
	// never look unknown because it printed a lot.
	maxOutput = 64 << 10
)

// clip shortens output for a report, saying so.
func clip(s string) string {
	if len(s) <= maxOutput {
		return s
	}
	return strings.ToValidUTF8(s[:maxOutput], "") + fmt.Sprintf("\n[cut by the node: %d more bytes]", len(s)-maxOutput)
}

// ErrNoIsolation means this machine can't fence a command in, so it can't be
// a node.
var ErrNoIsolation = errors.New("nodes: this machine has no isolating sandbox (Linux: bubblewrap; Windows: agents.local_tools.sandbox.windows \"appcontainer\"); a node runs nothing without one")

// State is what a node keeps after enrolment, in its own state folder.
type State struct {
	Server      string `json:"server"`
	Fingerprint string `json:"fingerprint,omitempty"` // the control plane's TLS certificate
	Cluster     string `json:"cluster"`
	NodeID      string `json:"node_id"`
	Name        string `json:"name"`
	Key         string `json:"key"`       // this node's API key
	GrantKey    string `json:"grant_key"` // the control plane's Ed25519 public key, hex
}

const stateFile = "node.json"

// PrepareStateDir makes dir a private folder for a new node. It must be new
// or empty: its access list is replaced.
func PrepareStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	if len(entries) != 0 {
		return fmt.Errorf("nodes: %s isn't empty; a node needs a new, empty state folder", dir)
	}
	if err := restrict(dir, true); err != nil {
		return err
	}
	return checkPrivate(dir)
}

// SaveState writes the node's state into a new, private folder, usable by this
// account only. It refuses to replace an existing enrolment.
func SaveState(dir string, s State) error {
	if err := PrepareStateDir(dir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, stateFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("nodes: this folder already holds a node (or can't be written): %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("nodes: writing the node state: %w", err)
	}
	return f.Close()
}

// LoadState reads an enrolled node's state.
func LoadState(dir string) (State, error) {
	var s State
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return s, fmt.Errorf("nodes: no node is enrolled here (run: gubern node join): %w", err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("nodes: the node state is damaged: %w", err)
	}
	return s, nil
}

// client builds the HTTP client for server. HTTPS must present the pinned
// certificate; plain HTTP is accepted only to this machine.
func client(server, fingerprint string) (*http.Client, *url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(server), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, nil, fmt.Errorf("nodes: %q isn't a server address like https://host:9443", server)
	}
	tr := &http.Transport{Proxy: nil, MaxIdleConns: 4, ForceAttemptHTTP2: true}
	switch u.Scheme {
	case "http":
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return nil, nil, errors.New("nodes: plain http is allowed only to a loopback address; use https with the certificate fingerprint")
		}
	case "https":
		want := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(fingerprint), ":", ""))
		if b, err := hex.DecodeString(want); err != nil || len(b) != 32 {
			return nil, nil, errors.New("nodes: https needs the server certificate's SHA-256 fingerprint")
		}
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The pinned certificate is the whole check (as the phone app
			// does): the server's certificate is self-issued.
			InsecureSkipVerify: true, //nolint:gosec // replaced by the pin below
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 || gtls.Fingerprint(raw[0]) != want {
					return errors.New("nodes: the server's certificate doesn't match the pinned fingerprint")
				}
				return nil
			},
		}
	default:
		return nil, nil, errors.New("nodes: the server address must start with https:// or http://")
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       pollHold + 3*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, u, nil
}

// EnrollRequest and EnrollResponse are the body of POST /api/nodes/enroll.
type EnrollRequest struct {
	Version int    `json:"version"`
	Code    string `json:"code"`
}

// EnrollResponse is what a node receives once.
type EnrollResponse struct {
	Version  int    `json:"version"`
	Cluster  string `json:"cluster"`
	NodeID   string `json:"node_id"`
	Name     string `json:"name"`
	Key      string `json:"key"`
	GrantKey string `json:"grant_key"`
}

// Enroll redeems a one-time code and returns the state to keep.
func Enroll(ctx context.Context, server, fingerprint, enrollCode string) (State, error) {
	hc, u, err := client(server, fingerprint)
	if err != nil {
		return State{}, err
	}
	var out EnrollResponse
	status, err := post(ctx, hc, u, "/api/nodes/enroll", "", EnrollRequest{Version: ProtocolVersion, Code: strings.TrimSpace(enrollCode)}, &out)
	if err != nil {
		return State{}, err
	}
	if status != http.StatusCreated {
		return State{}, fmt.Errorf("nodes: enrolment refused (HTTP %d)", status)
	}
	if out.Version != ProtocolVersion {
		return State{}, ErrVersion
	}
	if b, derr := hex.DecodeString(out.GrantKey); derr != nil || len(b) != ed25519.PublicKeySize || out.Key == "" || out.NodeID == "" || out.Cluster == "" {
		return State{}, errors.New("nodes: the server's enrolment answer is incomplete")
	}
	return State{Server: u.String(), Fingerprint: fingerprint, Cluster: out.Cluster, NodeID: out.NodeID, Name: out.Name, Key: out.Key, GrantKey: out.GrantKey}, nil
}

func post(ctx context.Context, hc *http.Client, base *url.URL, path, key string, body, out any) (int, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String()+path, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("nodes: reaching the control plane: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(out); err != nil {
			return resp.StatusCode, fmt.Errorf("nodes: reading the answer: %w", err)
		}
	}
	return resp.StatusCode, nil
}

// AgentOptions configure a running node.
type AgentOptions struct {
	StateDir  string
	Workspace string
	Box       sandbox.Sandbox
	Info      sandbox.Info
	// Deny refuses any command containing one of these, whatever was
	// approved: the node owner's own rule.
	Deny []string
	Log  *slog.Logger
}

// Agent is a running node.
type Agent struct {
	state     State
	opts      AgentOptions
	workspace string
	pub       ed25519.PublicKey
	ledger    *Ledger
	hc        *http.Client
	base      *url.URL

	mu      sync.Mutex
	running map[string]context.CancelFunc
	wg      sync.WaitGroup
}

// overlaps reports whether p is root or looks like it is inside it. Case is
// ignored where the platform ignores it, so it errs towards refusing.
func overlaps(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// inside reports whether dir is root or below it. Both come from
// pathguard.Resolve, which gives the spelling on disk, so the comparison is
// exact.
func inside(root, dir string) bool {
	return dir == root || strings.HasPrefix(dir, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// NewAgent checks that this machine can be a node and opens its state.
func NewAgent(opts AgentOptions) (*Agent, error) {
	if opts.Box == nil || opts.Info.Level != sandbox.LevelIsolated {
		return nil, ErrNoIsolation
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Workspace == "" || opts.StateDir == "" {
		return nil, errors.New("nodes: a workspace folder and a state folder are required")
	}
	if fi, err := os.Stat(opts.Workspace); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("nodes: the workspace %q isn't a folder", opts.Workspace)
	}
	ws, err := pathguard.Resolve(opts.Workspace)
	if err != nil {
		return nil, fmt.Errorf("nodes: the workspace: %w", err)
	}
	st, err := pathguard.Resolve(opts.StateDir)
	if err != nil {
		return nil, fmt.Errorf("nodes: the state folder: %w", err)
	}
	// A command writes the workspace, so the node's key, pinned control-plane
	// key and ledger must be nowhere in it.
	if sandbox.Exposed(st) {
		return nil, errors.New("nodes: the state folder is somewhere every sandboxed command can read (a system folder); put it in a private folder")
	}
	if overlaps(ws, st) || overlaps(st, ws) {
		return nil, errors.New("nodes: the state folder and the workspace must not contain each other")
	}
	// Nor this program: a command that could replace it would run unfenced at
	// the next start.
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("nodes: finding this program: %w", err)
	}
	if exe, err = pathguard.Resolve(exe); err != nil {
		return nil, fmt.Errorf("nodes: finding this program: %w", err)
	}
	if overlaps(ws, exe) {
		return nil, fmt.Errorf("nodes: the workspace holds the Gubern program (%s); choose another folder", exe)
	}
	// The key, the pinned control-plane key and the ledger: private, or
	// another account could point this node at its own server.
	for _, p := range []string{opts.StateDir, filepath.Join(opts.StateDir, stateFile)} {
		if _, serr := os.Stat(p); serr == nil {
			if err := checkPrivate(p); err != nil {
				return nil, err
			}
		}
	}
	state, err := LoadState(opts.StateDir)
	if err != nil {
		return nil, err
	}
	pub, err := hex.DecodeString(state.GrantKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("nodes: the pinned control-plane key is damaged")
	}
	hc, base, err := client(state.Server, state.Fingerprint)
	if err != nil {
		return nil, err
	}
	ledger, err := OpenLedger(filepath.Join(opts.StateDir, "ledger"))
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(filepath.Join(opts.StateDir, "ledger")); err != nil {
		_ = ledger.Close()
		return nil, err
	}
	return &Agent{state: state, opts: opts, workspace: ws, pub: pub, ledger: ledger, hc: hc, base: base, running: map[string]context.CancelFunc{}}, nil
}

// killAll stops every running command.
func (a *Agent) killAll(why string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, cancel := range a.running {
		a.opts.Log.Warn("node: stopping a command", "grant", id, "why", why)
		cancel()
	}
}

// Run polls until ctx ends or the node is revoked. Everything it started is
// stopped before it returns.
func (a *Agent) Run(ctx context.Context) error {
	ctx, cancelAll := context.WithCancel(ctx)
	defer func() {
		cancelAll()
		a.killAll("the node is stopping")
		a.wg.Wait()
		_ = a.ledger.Close()
	}()
	var contact sync.Mutex
	last := time.Now()
	touch := func() { contact.Lock(); last = time.Now(); contact.Unlock() }
	go func() {
		t := time.NewTicker(retryEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				contact.Lock()
				lost := time.Since(last) > lostAfter
				contact.Unlock()
				if lost {
					a.killAll("the control plane can't be reached")
				}
			}
		}
	}()
	pause := func() {
		select {
		case <-ctx.Done():
		case <-time.After(retryEvery):
		}
	}
	for ctx.Err() == nil {
		var m Message
		status, err := post(ctx, a.hc, a.base, "/api/node/poll", a.state.Key, map[string]any{"version": ProtocolVersion}, &m)
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return ErrRevoked
		case err != nil:
			pause()
		case status != http.StatusOK:
			a.opts.Log.Warn("node: the control plane refused the poll", "status", status)
			pause()
		case m.Version != ProtocolVersion:
			return ErrVersion
		default:
			touch()
			switch m.Type {
			case "revoked":
				return ErrRevoked
			case "stop":
				a.killAll("emergency stop")
				pause()
			case "cancel":
				a.mu.Lock()
				for _, id := range m.Cancel {
					if c := a.running[id]; c != nil {
						a.opts.Log.Warn("node: stopping a command", "grant", id, "why", "cancelled by the control plane")
						c()
					}
				}
				a.mu.Unlock()
			case "execute":
				if m.Grant != nil {
					a.start(ctx, *m.Grant)
				}
			}
		}
	}
	return ctx.Err()
}

// check runs every node-side check, ending with the ledger claim, and
// returns the grant and the folder to run in.
func (a *Agent) check(sg SignedGrant) (Grant, string, error) {
	g, err := Verify(a.pub, sg, a.state.Cluster, a.state.NodeID, time.Now())
	if err != nil {
		return g, "", err
	}
	if err := checkRelative(g.Call.Cwd); err != nil {
		return g, "", err
	}
	dir, err := pathguard.Resolve(filepath.Join(a.workspace, filepath.FromSlash(g.Call.Cwd)))
	if err != nil || !inside(a.workspace, dir) {
		return g, "", ErrFolder
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return g, "", ErrFolder
	}
	lower := strings.ToLower(g.Call.Command)
	for _, d := range a.opts.Deny {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" && strings.Contains(lower, d) {
			return g, "", ErrDenied
		}
	}
	// Last: once claimed, this grant never runs again.
	if err := a.ledger.Claim(g.ID); err != nil {
		return g, "", err
	}
	return g, dir, nil
}

// checkRelative refuses a working folder that isn't a plain relative path.
func checkRelative(cwd string) error {
	if cwd == "" {
		return nil
	}
	p := strings.ReplaceAll(cwd, "\\", "/")
	if strings.HasPrefix(p, "/") || strings.ContainsAny(p, ":\x00") {
		return ErrFolder
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return ErrFolder
		}
	}
	return nil
}

func (a *Agent) start(ctx context.Context, sg SignedGrant) {
	g, dir, err := a.check(sg)
	if err != nil {
		a.opts.Log.Warn("node: refused a grant", "grant", g.ID, "err", err)
		// A replay is not reported: the first run reports its own result.
		if g.ID != "" && !errors.Is(err, ErrReplay) && !errors.Is(err, ErrSignature) {
			a.report(ctx, g.ID, Result{Status: "refused", Reason: err.Error()})
		}
		return
	}
	a.mu.Lock()
	if len(a.running) >= maxRunning {
		a.mu.Unlock()
		a.report(ctx, g.ID, Result{Status: "refused", Reason: "the node is busy"})
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	a.running[g.ID] = cancel
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		defer cancel()
		a.opts.Log.Info("node: running an approved command", "grant", g.ID, "command_hash", g.CallHash)
		policy := sandbox.Policy{Writable: a.workspace, Dir: dir, Network: sandbox.NetworkOff, Limits: sandbox.DefaultLimits}
		stdout, stderr, exit, runErr := agents.RunShell(cctx, g.Call.Command, dir, time.Duration(g.Call.TimeoutSeconds)*time.Second, a.opts.Box, policy)
		res := Result{Status: "done", ExitCode: exit, Stdout: clip(stdout), Stderr: clip(stderr), Sandbox: a.opts.Info.Adapter}
		if runErr != nil {
			res.Status, res.Reason = "killed", runErr.Error()
		}
		a.mu.Lock()
		delete(a.running, g.ID)
		a.mu.Unlock()
		a.opts.Log.Info("node: command ended", "grant", g.ID, "status", res.Status, "exit", res.ExitCode)
		a.report(ctx, g.ID, res)
	}()
}

// report sends a result, trying a few times. The command is never run again.
func (a *Agent) report(ctx context.Context, grantID string, r Result) {
	body := map[string]any{"version": ProtocolVersion, "grant_id": grantID, "result": r}
	for range 3 {
		status, err := post(ctx, a.hc, a.base, "/api/node/result", a.state.Key, body, nil)
		if err == nil && status < 500 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryEvery):
		}
	}
	a.opts.Log.Warn("node: couldn't report a result", "grant", grantID)
}
