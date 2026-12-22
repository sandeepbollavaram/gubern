package browser

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/inspector"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// The persistent browser runtime (doc 37 §5): sessions that keep one
// controlled Chrome alive across the steps of an authorized run.
//
//   - session manager: Manager (identity, ownership, limits, lifecycle);
//   - process manager: each session owns one Chrome process, started with a
//     fresh profile under the manager's root, stopped and verified gone on
//     close; a crashed browser marks its session crashed and is cleaned up;
//   - cleanup and recovery: profiles are deleted on every close path; a
//     manager sweeps profiles left by Gubern processes that died; nothing is
//     restored across a restart;
//   - navigation control: every top-level document request (navigation,
//     redirect hop, form post, link) is held by the Fetch domain and allowed
//     only to an origin the session's approvals cover; the filtering proxy
//     still refuses private, internal and loopback destinations at dial time
//     for every connection;
//   - page behaviour: downloads denied, file choosers refused (no uploads),
//     JavaScript dialogs dismissed, pop-up windows closed (one tab).
//
// Observation, actions and the tools are in observe.go, exec.go and
// tools.go.

// Limits.
const (
	MaxSessions = 4
	// MaxSessionsPerPrincipal keeps one user from taking every slot (BR-L5).
	MaxSessionsPerPrincipal = 3
	// MaxSessionMemory is the private memory a session's browser (all its
	// processes) may use; over it the session is closed.
	MaxSessionMemory = 1536 << 20
	IdleTimeout      = 5 * time.Minute
	ActionTimeout    = 20 * time.Second
	startTimeout     = 30 * time.Second
	maxHistory       = 200
	reapEvery        = 30 * time.Second
	navSettle        = 600 * time.Millisecond
	sessionIDPrefix  = "bs_"
)

// Session states.
const (
	StateReady   = "ready"
	StateCrashed = "crashed"
	StateClosed  = "closed"
)

// Errors.
var (
	ErrNoSession       = errors.New("browser: no such browser session")
	ErrNotYourSession  = errors.New("browser: the browser session belongs to another run or user")
	ErrTooManySessions = errors.New("browser: too many browser sessions are open; close one first")
	ErrSessionClosed   = errors.New("browser: the browser session was closed")
	ErrSessionCrashed  = errors.New("browser: the browser stopped unexpectedly; open the page again (it will ask for approval)")
	ErrStopped         = errors.New("browser: Gubern is in emergency stop")
	// ErrNoOwner: a session needs an authenticated owner and a recorded run
	// (doc 38 BR-M3); a conversation alone never identifies who owns it.
	ErrNoOwner = errors.New("browser: browser sessions need an authenticated owner and a recorded run; start the run from the dashboard, the app or the API")
	// ErrTakeoverNeedsApproval: the session belongs to an earlier run of this
	// conversation; continuing it is an approved browser_open.
	ErrTakeoverNeedsApproval = errors.New("browser: this session belongs to an earlier run; continue it with browser_open and this browser_session (it asks you first)")
)

// Binding is who a session belongs to: the principal and the run that
// opened it, and the run's workspace.
type Binding struct {
	Principal string `json:"principal"`
	RunID     string `json:"run_id"`
	// Conversation is the chat session the run belongs to: after the run
	// ends normally, the next run of the same conversation (and principal)
	// may take the session over (resume after the agent stopped).
	Conversation string `json:"conversation,omitempty"`
	Workspace    string `json:"workspace,omitempty"`
}

// HistoryEntry is one observation or action in a session.
type HistoryEntry struct {
	At       time.Time `json:"at"`
	ActionID string    `json:"action_id,omitempty"`
	Kind     string    `json:"kind"`   // open, snapshot, inspect, click, …, close, crash, blocked-navigation
	Status   string    `json:"status"` // observed, executed, refused, stale, failed, blocked, closed
	Origin   string    `json:"origin,omitempty"`
	Detail   string    `json:"detail,omitempty"`
}

// Session is one controlled browser.
type Session struct {
	ID      string
	Binding Binding
	Created time.Time

	mgr     *Manager
	profile string
	px      *proxy
	allocCx context.Context
	cancelA context.CancelFunc
	ctx     context.Context // the page target
	cancelB context.CancelFunc
	pid     int

	mu       sync.Mutex
	state    string
	detached bool // the owning run ended normally; its conversation may resume
	lastUsed time.Time
	pointer  [2]int
	origins  map[string]bool // origins approved for top-level navigation
	executed map[string]bool // action IDs already executed (once only)
	// Refusal throttling (doc 38 §13.13): a hostile page can trigger
	// refusals without limit; records (and the signed audit log behind
	// them) take the first few per kind and origin and a bounded number per
	// minute; the rest are counted and summarised when the session stops.
	refusals      map[string]int
	refusalWindow time.Time
	refusalCount  int
	suppressed    int
	// prepared holds each preview's binding: Execute runs only a binding
	// identical to one this session prepared (never one decoded from
	// elsewhere with a different class, origin or descriptor).
	prepared map[string]Bound
	history  []HistoryEntry
	url      string
	title    string
	blocked  int64 // navigations refused by origin policy
	// grant is the one form submission the executing consequential action
	// may send (nil: none); other non-GET document requests are blocked.
	grant    *postGrant
	memBytes uint64
	procs    int
}

// acceptanceLoopback is set only in binaries built with the
// browseracceptance tag (acceptance_loopback.go).
var acceptanceLoopback bool

// Manager owns every browser session of this process.
type Manager struct {
	Exec string
	// Root is where profiles live; each process gets its own subfolder.
	Root string
	// allowLoopback is for tests serving pages from httptest.
	allowLoopback bool
	// upstreamRoots, tests only: the roots the session proxy verifies
	// servers against (nil: the system roots).
	upstreamRoots *x509.CertPool
	// Halted reports the emergency stop (nil: never).
	Halted func() bool
	// OnEvent receives history entries as they happen (events, audit).
	OnEvent func(s *Session, e HistoryEntry)

	mu       sync.Mutex
	sessions map[string]*Session
	// openPrepared: bindings of opens that start a new session, prepared
	// before the session exists (consumed by the approved open).
	openPrepared map[string]Bound
	procDir      string
	stopReap     chan struct{}
	now          func() time.Time
}

// NewManager makes a manager whose profiles live under root (a folder only
// Gubern uses). Profiles left there by Gubern processes that are no longer
// running are deleted now: a crash never leaves browsing data behind for
// long, and no session is ever restored.
func NewManager(exec, root string) (*Manager, error) {
	if exec == "" {
		return nil, errors.New("browser: no Chrome or Edge to run")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	swept := SweepOrphanProfiles(root)
	_ = swept
	procDir := filepath.Join(root, fmt.Sprintf("p%d-%s", os.Getpid(), randomID(6)))
	if err := os.MkdirAll(procDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(procDir, "owner.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return nil, err
	}
	m := &Manager{Exec: exec, Root: root, sessions: map[string]*Session{}, procDir: procDir, stopReap: make(chan struct{}), now: time.Now,
		allowLoopback: acceptanceLoopback}
	go m.reaper()
	return m, nil
}

// SweepOrphanProfiles deletes the profile folders of Gubern processes that
// are no longer running and returns how many it removed.
func SweepOrphanProfiles(root string) int {
	ents, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "p") {
			continue
		}
		dir := filepath.Join(root, e.Name())
		b, err := os.ReadFile(filepath.Join(dir, "owner.pid"))
		pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
		if err == nil && perr == nil && pid != os.Getpid() && processAlive(pid) {
			continue
		}
		if err == nil && pid == os.Getpid() {
			continue
		}
		removeProfile(dir)
		if _, serr := os.Stat(dir); os.IsNotExist(serr) {
			n++
		}
	}
	return n
}

func randomID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Shutdown stops every session and removes this process's profiles.
func (m *Manager) Shutdown() {
	m.CloseAll("Gubern is stopping")
	select {
	case <-m.stopReap:
	default:
		close(m.stopReap)
	}
	removeProfile(m.procDir)
}

func (m *Manager) reaper() {
	t := time.NewTicker(reapEvery)
	defer t.Stop()
	for {
		select {
		case <-m.stopReap:
			return
		case <-t.C:
			m.reapIdle()
		}
	}
}

func (m *Manager) reapIdle() {
	now := m.now()
	m.mu.Lock()
	var idle, all []*Session
	for _, s := range m.sessions {
		all = append(all, s)
		s.mu.Lock()
		if now.Sub(s.lastUsed) > IdleTimeout {
			idle = append(idle, s)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	for _, s := range idle {
		_ = m.closeSession(s, "idle timeout")
	}
	// Resource monitoring: each browser's private memory (all processes).
	for _, s := range all {
		mem, procs := treePrivateBytes(s.pid)
		s.mu.Lock()
		s.memBytes, s.procs = mem, procs
		s.mu.Unlock()
		if mem > MaxSessionMemory {
			_ = m.closeSession(s, fmt.Sprintf("memory limit: the browser used %d MiB (limit %d MiB)", mem>>20, MaxSessionMemory>>20))
		}
	}
}

// Open starts a new session bound to b.
func (m *Manager) Open(b Binding) (*Session, error) {
	if m.Halted != nil && m.Halted() {
		return nil, ErrStopped
	}
	if b.RunID == "" || b.Principal == "" {
		return nil, ErrNoOwner
	}
	m.evictDetachedIfFull(b.Principal)
	m.mu.Lock()
	mine := 0
	for _, x := range m.sessions {
		if x.Binding.Principal == b.Principal {
			mine++
		}
	}
	if len(m.sessions) >= MaxSessions || mine >= MaxSessionsPerPrincipal {
		m.mu.Unlock()
		return nil, ErrTooManySessions
	}
	s := &Session{ID: sessionIDPrefix + randomID(18), Binding: b, Created: m.now(), mgr: m, state: StateReady,
		origins: map[string]bool{}, executed: map[string]bool{}, prepared: map[string]Bound{}, pointer: [2]int{ViewportW / 2, ViewportH / 2}}
	s.lastUsed = s.Created
	m.sessions[s.ID] = s
	m.mu.Unlock()
	if err := s.start(); err != nil {
		m.mu.Lock()
		delete(m.sessions, s.ID)
		m.mu.Unlock()
		s.stopProcess()
		return nil, err
	}
	m.record(s, HistoryEntry{Kind: "open", Status: "executed", Detail: "new browser session (fresh profile)"})
	return s, nil
}

// evictDetachedIfFull makes room at the limit by closing the least recently
// used session whose run already ended (detached). Sessions of live runs are
// never evicted.
func (m *Manager) evictDetachedIfFull(principal string) {
	m.mu.Lock()
	mine := 0
	for _, s := range m.sessions {
		if s.Binding.Principal == principal {
			mine++
		}
	}
	ownFull := mine >= MaxSessionsPerPrincipal
	if len(m.sessions) < MaxSessions && !ownFull {
		m.mu.Unlock()
		return
	}
	var victim *Session
	for _, s := range m.sessions {
		s.mu.Lock()
		// At the principal's own cap only its own detached sessions go; at
		// the global cap, anyone's detached session (least recently used).
		eligible := s.detached && (!ownFull || s.Binding.Principal == principal)
		if eligible && (victim == nil || s.lastUsed.Before(victim.lastUsed)) {
			victim = s
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	if victim != nil {
		_ = m.closeSession(victim, "closed to make room: its run had ended and a new session was needed")
	}
}

// start launches Chrome for the session.
func (s *Session) start() error {
	m := s.mgr
	prof, err := os.MkdirTemp(m.procDir, "s-")
	if err != nil {
		return err
	}
	s.profile = prof
	px, err := startProxy(m.allowLoopback)
	if err != nil {
		return err
	}
	px.open.Store(true) // the session's own navigation policy decides (Fetch); the proxy still filters destinations
	// Every request the page makes (documents, scripts, images, fetch/XHR,
	// beacons, WebSockets, workers) goes only to approved origins (BR-M5),
	// besides the private-address filter.
	px.restrictTo(map[string]bool{})
	// TLS inspection (mitm.go): the proxy sees every request of every
	// context and records what it decides; a write to another origin passes
	// only as the approved submission.
	px.roots = m.upstreamRoots
	px.writeAllowed = s.proxyWriteAllowed
	px.onRecord = s.proxyRecord
	s.px = px
	opts := append(chromedp.DefaultExecAllocatorOptions[:], browserFlags(m.Exec, prof, px.addr(), px.spki())...)
	s.allocCx, s.cancelA = chromedp.NewExecAllocator(context.Background(), opts...)
	s.ctx, s.cancelB = chromedp.NewContext(s.allocCx)
	sctx, cancel := context.WithTimeout(s.ctx, startTimeout)
	defer cancel()
	// Listen first (this starts the browser), so no paused navigation or
	// opened window is missed once the policies below are on.
	if err := chromedp.Listen(s.ctx, s.onTargetEvent); err != nil {
		return fmt.Errorf("browser: starting the browser: %w", err)
	}
	if err := chromedp.ListenBrowser(s.ctx, s.onBrowserEvent); err != nil {
		return fmt.Errorf("browser: starting the browser: %w", err)
	}
	if err := chromedp.Do(sctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.CallBrowser(ctx, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDeny})
			return err
		}),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.SetInterceptFileChooserDialog, page.SetInterceptFileChooserDialogParams{Enabled: true})
			return err
		}),

		// The navigation gate is on the BROWSER target, so it holds every
		// document request of every target: the page, pop-up windows and
		// out-of-process (cross-site) frames, which a page-level gate never
		// sees (doc 38 §13.3: a target=_blank or cross-site-frame form POST
		// went out unchecked).
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			// Every request, not only documents: page-initiated cross-origin
			// writes (fetch, XHR, sendBeacon, workers) are decided here too
			// (owner decision 2026-11-15, doc 38 §13.5).
			_, err := chromedp.CallBrowser(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*"}}})
			return err
		}),
		// The page behaves as if its window had focus, as a person's browser
		// would: focus handlers run, so the atomic actions' focus checks
		// face what a hostile page really does (doc 38 BR-H2).
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true})
			return err
		}),
	); err != nil {
		return fmt.Errorf("browser: starting the browser: %w", err)
	}
	if c := chromedp.FromContext(s.ctx); c != nil && c.Browser != nil {
		if p := c.Browser.Process(); p != nil {
			s.pid = p.Pid
		}
	}
	// Health: the connection to Chrome drops when the process dies or
	// crashes; the page's target detaches when the tab crashes or closes.
	var lost <-chan struct{}
	if c := chromedp.FromContext(s.ctx); c != nil && c.Browser != nil {
		lost = c.Browser.LostConnection
	}
	detached, _ := chromedp.Detached(s.ctx)
	go func() {
		select {
		case <-lost:
			s.crashed("the browser process ended")
		case <-detached:
			s.crashed("the page was closed or crashed")
		case <-s.allocCx.Done():
		}
	}()
	return nil
}

// browserFlags are Visit's hardening flags plus the session's profile and
// proxy.
func browserFlags(exec, profile, proxyAddr, caSPKI string) []chromedp.ExecAllocatorOption {
	opts := []chromedp.ExecAllocatorOption{chromedp.ExecPath(exec), chromedp.UserDataDir(profile), chromedp.WindowSize(ViewportW, ViewportH)}
	for name, v := range sessionFlagValues(proxyAddr, caSPKI) {
		opts = append(opts, chromedp.Flag(name, v))
	}
	return opts
}

// sessionFlagValues are the session's Chrome switches (a plain map, so a
// test can check exactly what Chrome is told).
func sessionFlagValues(proxyAddr, caSPKI string) map[string]any {
	return map[string]any{
		"proxy-server": "http://" + proxyAddr,
		// Trust exactly this session's inspection key, in this profile only:
		// errors are ignored only for chains containing it (no general
		// certificate-error bypass; nothing installed anywhere).
		"ignore-certificate-errors-spki-list": caSPKI,
		"proxy-bypass-list":                   "<-loopback>",
		"disable-quic":                        true,
		// WebRTC may use only proxied TCP (the proxy's allow-list and address
		// filter apply). This Chrome honours webrtc-ip-handling-policy; the
		// force- spelling alone let pages send UDP to any address (doc 38
		// re-review, BR-M5). Both are kept for older builds.
		"webrtc-ip-handling-policy":              "disable_non_proxied_udp",
		"force-webrtc-ip-handling-policy":        "disable_non_proxied_udp",
		"disable-extensions":                     true,
		"disable-background-networking":          true,
		"disable-sync":                           true,
		"no-first-run":                           true,
		"disable-component-update":               true,
		"disable-domain-reliability":             true,
		"disable-client-side-phishing-detection": true,
		"safebrowsing-disable-auto-update":       true,
		"no-default-browser-check":               true,
		"disable-default-apps":                   true,
		"allow-browser-signin":                   "false",
		"password-store":                         "basic",
		"disable-features":                       "Translate,OptimizationHints,MediaRouter,DialMediaRouteProvider,AutofillServerCommunication,CertificateTransparencyComponentUpdater,OptimizationGuideModelDownloading,InterestFeedContentSuggestions,PasswordManagerOnboarding",
		// Background APIs carry requests outside the page's targets (doc 38
		// §13.10); service-worker registration is also refused at the gate.
		"disable-blink-features": "BackgroundFetch,BackgroundSync,PeriodicBackgroundSync,NotificationTriggers",
	}
}

// onTargetEvent enforces page behaviour: navigation by origin, no file
// choosers, no dialogs left open.
func (s *Session) onTargetEvent(ev any) {
	switch e := ev.(type) {
	case *fetch.EventRequestPaused:
		go s.decideRequest(e)
	case *page.EventFileChooserOpened:
		s.mgr.record(s, HistoryEntry{Kind: "upload", Status: "refused", Detail: "a file chooser opened; uploads aren't allowed for agents"})
	case *page.EventJavascriptDialogOpening:
		go func() {
			_, _ = chromedp.Call(s.ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: false})
		}()
		s.mgr.record(s, HistoryEntry{Kind: "dialog", Status: "refused", Detail: "a JavaScript dialog was dismissed"})
	case *inspector.EventTargetCrashed:
		go s.crashed("the page crashed")
	}
}

// proxyWriteAllowed lets a write to another origin through the proxy only
// as the approved submission: the grant the Fetch gate already matched and
// released after the action was verified, once (doc 38 §13.11).
func (s *Session) proxyWriteAllowed(method, url string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.grant
	if g == nil || !g.used || !g.ok || g.proxied || g.method != method || g.url != stripFragment(url) {
		return false
	}
	g.proxied = true
	return true
}

// proxyRecord keeps what the inspection decided in the session history (and
// so the signed audit log): kinds websocket, cross-origin-write, tls,
// upstream. URLs keep only their origin and a hash of the path.
func (s *Session) proxyRecord(kind, status, origin, url, detail string) {
	s.mgr.record(s, HistoryEntry{Kind: kind, Status: status, Origin: origin,
		Detail: detail + " — " + s.recordFullURL(url)})
}

// onBrowserEvent closes any other page the site opens (one tab per session).
func (s *Session) onBrowserEvent(ev any) {
	if e, ok := ev.(*fetch.EventRequestPaused); ok {
		go s.decideRequest(e)
		return
	}
	if e, ok := ev.(*target.EventTargetCreated); ok && e.TargetInfo != nil && e.TargetInfo.Type == "page" {
		c := chromedp.FromContext(s.ctx)
		if c != nil && c.Target != nil && e.TargetInfo.TargetID != c.Target.TargetID {
			go func() {
				_, _ = chromedp.CallBrowser(s.ctx, target.CloseTarget, target.CloseTargetParams{TargetID: e.TargetInfo.TargetID})
			}()
			s.mgr.record(s, HistoryEntry{Kind: "popup", Status: "refused", Detail: "a new window was closed (one tab per session)"})
		}
	}
}

// decideRequest routes a paused request: documents (navigations and form
// submissions) to decideNavigation, everything else to decideWrite.
func (s *Session) decideRequest(e *fetch.EventRequestPaused) {
	if serviceWorkerScript(e.Request.Headers) {
		// No service workers in agent sessions (doc 38 §13.10): through
		// them Background Fetch sent credentialed cross-origin writes past
		// this gate (the download service isn't a target the gate sees).
		_, _ = chromedp.CallBrowser(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		s.mu.Lock()
		s.blocked++
		s.mu.Unlock()
		s.mgr.record(s, HistoryEntry{Kind: "service-worker", Status: "refused", Origin: s.recordOrigin(OriginOf(e.Request.URL)),
			Detail: "a page tried to register a service worker; agent sessions don't run them"})
		return
	}
	if e.ResourceType == network.ResourceTypeDocument {
		s.decideNavigation(e)
		return
	}
	s.decideWrite(e)
}

// safeMethod: requests that don't change anything by their method.
func safeMethod(m string) bool {
	return m == "" || m == "GET" || m == "HEAD" || m == "OPTIONS"
}

// requestOrigin is the Origin header the browser set on a request ("" if
// none). Case-insensitive.
func requestOrigin(h network.Headers) string {
	for k, v := range h {
		if strings.EqualFold(k, "Origin") {
			s, _ := v.(string)
			return s
		}
	}
	return ""
}

// decideWrite lets a page's subresource request through unless it is a
// cross-origin write: a POST, PUT, PATCH, DELETE (any unsafe method) from
// fetch, XHR, sendBeacon or a worker whose destination isn't the origin
// that sent it. Those are blocked (owner decision 2026-11-15, doc 38
// §13.5); a person's approved form submission is a document request and
// goes through decideNavigation's allowance instead. An unknown or opaque
// initiator ("null", no Origin) counts as cross-origin: fail closed.
// Destinations outside the approved origins never get this far (the
// proxy's allow-list refuses them).
func (s *Session) decideWrite(e *fetch.EventRequestPaused) {
	method := strings.ToUpper(e.Request.Method)
	cont := func() {
		_, _ = chromedp.CallBrowser(s.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
	}
	to := OriginOf(e.Request.URL)
	from := requestOrigin(e.Request.Headers)
	if (safeMethod(method) && !(method == "OPTIONS" && e.Request.HasPostData)) || (from != "" && from != "null" && from == to) {
		cont()
		return
	}
	// A subresource write never takes an approved submission's allowance:
	// that belongs to the form submission (a document request), so a page
	// or worker fetch to the same URL can't steal it (doc 38 §13.6). Every
	// cross-origin write from a page is blocked.
	s.mu.Lock()
	s.blocked++
	s.mu.Unlock()
	_, _ = chromedp.CallBrowser(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
	s.mgr.record(s, HistoryEntry{Kind: "cross-origin-write", Status: "blocked", Origin: to,
		Detail: "a page request that writes to another origin was blocked: " + method + " " + s.recordFullURL(e.Request.URL) +
			" (" + string(e.ResourceType) + ", from " + s.recordSender(from) + ")"})
}

// recordURL is what records keep of a request URL: origin and path, never
// the query (a page can put typed text there; doc 38 §13.6).
func recordURL(u string) string {
	u = stripFragment(u)
	o := OriginOf(u)
	if o == "" {
		if i := strings.Index(u, "://"); i >= 0 {
			if j := strings.IndexByte(u[i+3:], '/'); j >= 0 {
				o = u[:i+3+j]
			}
		}
	}
	rest := strings.TrimPrefix(u, o)
	if rest == "" || rest == "/" {
		return clip(o+"/", 200)
	}
	// The path and query are page-built (they can carry typed text, doc 38
	// §13.10): records keep a short hash, enough to tell requests apart.
	sum := sha256.Sum256([]byte(rest))
	return clip(o, 160) + "/…#" + hex.EncodeToString(sum[:4])
}

// recordFullURL is recordURL with the origin kept only if approved.
func (s *Session) recordFullURL(u string) string {
	o := OriginOf(u)
	r := recordURL(u)
	if o == "" {
		return r
	}
	return strings.Replace(r, o, s.recordOrigin(o), 1)
}

// recordSender is what records keep of a request's Origin header.
func (s *Session) recordSender(from string) string {
	if from == "" || from == "null" {
		return nonEmptyOrigin(from)
	}
	return s.recordOrigin(from)
}

// recordOrigin is what records keep of an origin: an approved one as is,
// any other only as a short hash (a page can put typed text in a hostname).
func (s *Session) recordOrigin(o string) string {
	if o == "" {
		return ""
	}
	s.mu.Lock()
	ok := s.origins[o]
	s.mu.Unlock()
	if ok {
		return o
	}
	sum := sha256.Sum256([]byte(o))
	return "an unapproved origin #" + hex.EncodeToString(sum[:4])
}

// serviceWorkerScript reports a service worker's script request (the browser
// sets "Service-Worker: script" on it).
func serviceWorkerScript(h network.Headers) bool {
	for k, v := range h {
		if strings.EqualFold(k, "Service-Worker") {
			sv, _ := v.(string)
			return strings.EqualFold(strings.TrimSpace(sv), "script")
		}
	}
	return false
}

func nonEmptyOrigin(o string) string {
	if o == "" {
		return "an unknown origin"
	}
	return o
}

// decideNavigation lets a top-level document load continue only to an
// approved origin (the first hop and every redirect hop alike).
func (s *Session) decideNavigation(e *fetch.EventRequestPaused) {
	o := OriginOf(e.Request.URL)
	method := strings.ToUpper(e.Request.Method)
	s.mu.Lock()
	ok := o != "" && s.origins[o]
	post := method != "" && method != "GET" && method != "HEAD"
	// A form submission passes only as the approved one (doc 38 §13.4):
	// same method and destination, from the page's main frame, once.
	var g *postGrant
	if ok && post {
		if pg := s.grant; pg != nil && !pg.used && pg.method == method && pg.url == stripFragment(e.Request.URL) && s.isMainFrame(e.FrameID) {
			pg.used, g = true, pg
		}
	}
	if !ok || (post && g == nil) {
		s.blocked++
	}
	s.mu.Unlock()
	fail := func(kind, detail string) {
		_, _ = chromedp.CallBrowser(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		s.mgr.record(s, HistoryEntry{Kind: kind, Status: "blocked", Origin: o, Detail: detail})
	}
	if ok && post && g == nil {
		fail("form-submission", "a form submission ("+method+" "+recordURL(e.Request.URL)+") wasn't the one a person approved; it was blocked")
		return
	}
	if g != nil {
		// Held until the approved action is verified and done: a POST the
		// page sends while verification fails never goes out.
		select {
		case <-g.done:
		case <-time.After(ActionTimeout):
		}
		s.mu.Lock()
		verified := g.ok
		s.mu.Unlock()
		if !verified {
			fail("form-submission", "a form submission arrived but the approved action didn't complete; it was blocked")
			return
		}
		_, _ = chromedp.CallBrowser(s.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
		s.mgr.record(s, HistoryEntry{Kind: "form-submission", Status: "sent", Origin: o,
			Detail: "the approved form submission: " + method + " " + recordURL(e.Request.URL)})
		return
	}
	if ok {
		_, _ = chromedp.CallBrowser(s.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
		return
	}
	_, _ = chromedp.CallBrowser(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
	s.mgr.record(s, HistoryEntry{Kind: "navigation", Status: "blocked", Origin: s.recordOrigin(o),
		Detail: "a navigation to an origin not approved for this session was blocked; it needs its own approval"})
}

// removeOrigin withdraws an origin added for an action that didn't happen.
func (s *Session) removeOrigin(o string) {
	s.mu.Lock()
	delete(s.origins, o)
	s.mu.Unlock()
	if s.px != nil {
		s.px.disallowOrigin(o)
	}
}

// addOrigin approves o for navigation and for the proxy's allow-list.
func (s *Session) addOrigin(o string) {
	s.mu.Lock()
	s.origins[o] = true
	s.mu.Unlock()
	if s.px != nil {
		s.px.allowOrigin(o)
	}
}

// postGrant is one approved form submission.
type postGrant struct {
	method, url string
	used, ok    bool // used: a request took it; ok: the action completed
	proxied     bool // the proxy let it through (once)
	done        chan struct{}
}

func (s *Session) setGrant(g *postGrant) {
	s.mu.Lock()
	s.grant = g
	s.mu.Unlock()
}

// isMainFrame: Chrome's main frame of a page target has the target's ID.
func (s *Session) isMainFrame(f cdp.FrameID) bool {
	c := chromedp.FromContext(s.ctx)
	return c != nil && c.Target != nil && string(f) == string(c.Target.TargetID)
}

// OriginOf returns scheme://host[:port] for http(s) URLs, or "".
func OriginOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// crashed marks the session crashed (once) and cleans it up.
func (s *Session) crashed(why string) {
	s.mu.Lock()
	if s.state != StateReady {
		s.mu.Unlock()
		return
	}
	s.state = StateCrashed
	s.mu.Unlock()
	s.mgr.record(s, HistoryEntry{Kind: "crash", Status: "failed", Detail: why})
	s.stopProcess()
	s.mgr.mu.Lock()
	delete(s.mgr.sessions, s.ID)
	s.mgr.mu.Unlock()
}

// stopProcess stops Chrome, waits for it, and deletes the profile.
// Refusal record limits.
const (
	refusalsPerKey    = 3
	refusalsPerMinute = 60
	refusalKeysMax    = 4096
)

// admitRefusal decides whether a refusal is recorded: the first few per
// kind and origin, at most refusalsPerMinute in all; the rest are counted.
func (s *Session) admitRefusal(e HistoryEntry, now time.Time) (HistoryEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusals == nil {
		s.refusals = map[string]int{}
	}
	if now.Sub(s.refusalWindow) >= time.Minute {
		s.refusalWindow, s.refusalCount = now, 0
	}
	key := e.Kind + "|" + e.Status + "|" + e.Origin
	n, known := s.refusals[key]
	if !known && len(s.refusals) >= refusalKeysMax {
		s.suppressed++
		return e, false
	}
	n++
	s.refusals[key] = n
	if n > refusalsPerKey || s.refusalCount >= refusalsPerMinute {
		s.suppressed++
		return e, false
	}
	s.refusalCount++
	if n == refusalsPerKey {
		e.Detail += " (further identical refusals are counted, not recorded)"
	}
	return e, true
}

// recordSuppressed writes one summary of the refusals that were counted
// but not recorded.
func (s *Session) recordSuppressed() {
	s.mu.Lock()
	n := s.suppressed
	s.suppressed = 0
	s.mu.Unlock()
	if n > 0 {
		s.mgr.record(s, HistoryEntry{Kind: "refusals", Status: "summary",
			Detail: fmt.Sprintf("%d further page-initiated records (refusals, WebSockets) were counted but not recorded individually", n)})
	}
}

func (s *Session) stopProcess() {
	s.recordSuppressed()
	if s.cancelB != nil {
		s.cancelB()
	}
	if s.cancelA != nil {
		s.cancelA() // kills the browser and waits for it
	}
	if s.px != nil {
		s.px.close()
	}
	if s.pid > 0 {
		deadline := time.Now().Add(5 * time.Second)
		for processAlive(s.pid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if s.profile != "" {
		// Helpers orphaned by a killed or crashed browser hold the profile's
		// files: terminate them, then delete; repeat until it is gone.
		for i := 0; i < 100; i++ {
			killTree(s.pid)
			if err := os.RemoveAll(s.profile); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// ProfileGone reports whether the session's profile folder no longer exists
// (verified cleanup).
func (s *Session) ProfileGone() bool {
	_, err := os.Stat(s.profile)
	return os.IsNotExist(err)
}

// ProcessGone reports whether the session's browser process and every
// helper it started have exited (no orphans).
func (s *Session) ProcessGone() bool {
	return s.pid == 0 || (!processAlive(s.pid) && liveDescendants(s.pid) == 0)
}

// closeSession closes s for reason.
func (m *Manager) closeSession(s *Session, reason string) error {
	s.mu.Lock()
	if s.state == StateClosed {
		s.mu.Unlock()
		return nil
	}
	s.state = StateClosed
	s.mu.Unlock()
	m.mu.Lock()
	delete(m.sessions, s.ID)
	m.mu.Unlock()
	s.stopProcess()
	detail := reason
	if !s.ProfileGone() {
		detail += "; WARNING: the profile folder could not be removed"
	}
	m.record(s, HistoryEntry{Kind: "close", Status: "closed", Detail: detail})
	return nil
}

// Close closes the session (explicit termination by its run or owner).
func (m *Manager) Close(id string, b Binding, reason string) error {
	s, err := m.Get(id, b)
	if err != nil {
		return err
	}
	return m.closeSession(s, reason)
}

// CloseRun closes every session of runID (run finished or cancelled).
func (m *Manager) CloseRun(runID, reason string) {
	for _, s := range m.list(func(s *Session) bool { return s.Binding.RunID == runID }) {
		_ = m.closeSession(s, reason)
	}
}

// RunEnded applies a run's end to its sessions: cancelled or failed runs
// close them (cleanup); a run that ended normally or was interrupted leaves
// them detached until the idle timeout, for the next run of the same
// conversation to resume.
func (m *Manager) RunEnded(runID, status string) {
	switch status {
	case "done", "completed", "partial", "interrupted":
		for _, s := range m.list(func(s *Session) bool { return s.Binding.RunID == runID }) {
			s.mu.Lock()
			s.detached = true
			s.mu.Unlock()
			m.record(s, HistoryEntry{Kind: "run-ended", Status: "detached", Detail: "run " + runID + " ended (" + status + "); the conversation may resume this session until it goes idle"})
		}
	default:
		m.CloseRun(runID, "run "+runID+" ended ("+status+")")
	}
}

// CloseAll closes every session (emergency stop, shutdown, revocation).
func (m *Manager) CloseAll(reason string) {
	for _, s := range m.list(func(*Session) bool { return true }) {
		_ = m.closeSession(s, reason)
	}
}

// ClosePrincipal closes every session of a principal (revocation).
func (m *Manager) ClosePrincipal(principal, reason string) {
	for _, s := range m.list(func(s *Session) bool { return s.Binding.Principal == principal }) {
		_ = m.closeSession(s, reason)
	}
}

func (m *Manager) list(keep func(*Session) bool) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if keep(s) {
			out = append(out, s)
		}
	}
	return out
}

// Get returns session id if b may use it: the same principal and the same
// run, or a run explicitly resuming the session's run (resumeFrom: a person
// asked to resume it), which then takes the session over.
func (m *Manager) Get(id string, b Binding) (*Session, error) {
	return m.get(id, b, "", false)
}

// GetForRun is Get for a run that may be resuming resumeFrom.
func (m *Manager) GetForRun(id string, b Binding, resumeFrom string) (*Session, error) {
	return m.get(id, b, resumeFrom, false)
}

// TakeOver hands a detached session of the same principal and conversation
// to run b. Only an approved browser_open calls it: sharing a conversation
// alone never gives a run the session (BR-M3).
func (m *Manager) TakeOver(id string, b Binding, resumeFrom string) (*Session, error) {
	return m.get(id, b, resumeFrom, true)
}

// Takeable reports whether b could take session id over (for the approval
// preview; nothing changes).
func (m *Manager) Takeable(id string, b Binding) (string, bool) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Binding.RunID, s.state == StateReady && s.detached && b.Principal != "" && s.Binding.Principal == b.Principal &&
		b.Conversation != "" && b.Conversation == s.Binding.Conversation
}

func (m *Manager) get(id string, b Binding, resumeFrom string, takeover bool) (*Session, error) {
	if b.Principal == "" || b.RunID == "" {
		return nil, ErrNoOwner
	}
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNoSession
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Binding.Principal != b.Principal {
		return nil, ErrNotYourSession
	}
	if s.Binding.RunID != b.RunID {
		resumed := resumeFrom != "" && resumeFrom == s.Binding.RunID
		handoff := s.detached && b.Conversation != "" && b.Conversation == s.Binding.Conversation
		if !resumed && !handoff {
			return nil, ErrNotYourSession
		}
		if !resumed && !takeover {
			return nil, ErrTakeoverNeedsApproval
		}
		s.history = appendHistory(s.history, HistoryEntry{At: m.now(), Kind: "resume", Status: "executed",
			Detail: "run " + s.Binding.RunID + " handed the session to run " + b.RunID})
		s.Binding.RunID, s.detached = b.RunID, false
	}
	switch s.state {
	case StateCrashed:
		return nil, ErrSessionCrashed
	case StateClosed:
		return nil, ErrSessionClosed
	}
	s.lastUsed = m.now()
	return s, nil
}

// Info is a session's state for the dashboard and tools (never cookies,
// storage or field values).
type Info struct {
	ID        string    `json:"id"`
	Binding   Binding   `json:"binding"`
	State     string    `json:"state"`
	URL       string    `json:"url"`
	Origin    string    `json:"origin"`
	Title     string    `json:"title"`
	Created   time.Time `json:"created"`
	LastUsed  time.Time `json:"last_used"`
	IdleUntil time.Time `json:"idle_until"`
	Origins   []string  `json:"approved_origins"`
	Blocked   int64     `json:"blocked_navigations"`
	Pointer   [2]int    `json:"pointer"`
	Detached  bool      `json:"detached"`
	// MemoryMiB and Processes are the last resource measurement (0: not
	// measured yet, or not on this platform).
	MemoryMiB uint64         `json:"memory_mib"`
	Processes int            `json:"processes"`
	History   []HistoryEntry `json:"history,omitempty"`
}

// Info describes the session.
func (s *Session) Info(withHistory bool) Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := Info{ID: s.ID, Binding: s.Binding, State: s.state, URL: s.url, Origin: OriginOf(s.url), Title: s.title,
		Created: s.Created, LastUsed: s.lastUsed, IdleUntil: s.lastUsed.Add(IdleTimeout), Blocked: s.blocked, Pointer: s.pointer, Detached: s.detached,
		MemoryMiB: s.memBytes >> 20, Processes: s.procs}
	for o := range s.origins {
		in.Origins = append(in.Origins, o)
	}
	if withHistory {
		in.History = append([]HistoryEntry(nil), s.history...)
	}
	return in
}

// Sessions lists the sessions of a principal.
func (m *Manager) Sessions(principal string) []Info {
	var out []Info
	for _, s := range m.list(func(s *Session) bool { return s.Binding.Principal == principal }) {
		out = append(out, s.Info(false))
	}
	return out
}

// Lookup returns a session for its principal (the dashboard: any run of the
// owner may be viewed, never another principal's).
func (m *Manager) Lookup(id, principal string) (*Session, error) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNoSession
	}
	if s.Binding.Principal != principal {
		return nil, ErrNotYourSession
	}
	return s, nil
}

func appendHistory(h []HistoryEntry, e HistoryEntry) []HistoryEntry {
	h = append(h, e)
	if len(h) > maxHistory {
		h = h[len(h)-maxHistory:]
	}
	return h
}

func (m *Manager) record(s *Session, e HistoryEntry) {
	if e.At.IsZero() {
		e.At = m.now()
	}
	// Records are the session history and the signed audit log: an origin
	// in them is kept only if the session approved it, otherwise hashed (a
	// page can put typed text in a hostname; doc 38 §13.12).
	if strings.Contains(e.Origin, "://") {
		e.Origin = s.recordOrigin(e.Origin)
	}
	// Page-initiated records are throttled whatever their status: a page can
	// open same-origin WebSockets without limit too (doc 38 §13.15 N4).
	// Lifecycle and person-approved action records are never throttled.
	if e.Status == "blocked" || e.Status == "refused" || e.Kind == "websocket" {
		var ok bool
		if e, ok = s.admitRefusal(e, m.now()); !ok {
			return
		}
	}
	s.mu.Lock()
	s.history = appendHistory(s.history, e)
	s.mu.Unlock()
	if m.OnEvent != nil {
		m.OnEvent(s, e)
	}
}
