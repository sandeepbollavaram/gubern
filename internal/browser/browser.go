package browser

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	neturl "net/url"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Page is what one visit returns.
type Page struct {
	URL        string `json:"url"` // after redirects
	Title      string `json:"title"`
	Text       string `json:"text"`
	Truncated  bool   `json:"truncated"`
	Screenshot []byte `json:"-"` // JPEG of the viewport
	Blocked    int64  `json:"blocked_requests"`
	// Background counts requests the browser itself tried (update checks,
	// sign-in), all refused.
	Background int64    `json:"background_refused"`
	Hosts      []string `json:"hosts"`
}

const (
	maxText        = 64 << 10
	maxScreenshot  = 200 << 10
	visitTimeout   = 45 * time.Second
	settleAfterNav = 500 * time.Millisecond
)

// Find returns the path of an installed Chrome or Edge, or "".
func Find() string {
	var cands []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if base := os.Getenv(env); base != "" {
				cands = append(cands, filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"))
			}
		}
	case "darwin":
		cands = []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"}
	default:
		for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
			if p, err := exec.LookPath(n); err == nil {
				cands = append(cands, p)
			}
		}
	}
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return ""
}

// Browser opens pages.
type Browser struct {
	Exec string // Chrome or Edge
	// allowLoopback is for tests serving pages from httptest.
	allowLoopback bool
	// upstreamRoots, tests only: roots for verifying servers (nil: system).
	upstreamRoots *x509.CertPool
}

// Visit opens url in a fresh browser and returns its text and a screenshot.
func (b *Browser) Visit(ctx context.Context, url string) (Page, error) {
	if b.Exec == "" {
		return Page{}, errors.New("browser: no Chrome or Edge found")
	}
	px, err := startProxy(b.allowLoopback)
	if err != nil {
		return Page{}, err
	}
	if u, err := neturl.Parse(url); err == nil {
		px.target = strings.ToLower(u.Hostname())
	}
	px.roots = b.upstreamRoots // TLS inspection (mitm.go); a visit never writes
	defer px.close()
	profile, err := os.MkdirTemp("", "gubern-browser-")
	if err != nil {
		return Page{}, err
	}
	defer removeProfile(profile)

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(b.Exec),
		chromedp.UserDataDir(profile),
		chromedp.ProxyServer("http://"+px.addr()),
		chromedp.Flag("ignore-certificate-errors-spki-list", px.spki()), // this visit's inspection key only
		// Everything through the proxy, loopback included.
		chromedp.Flag("proxy-bypass-list", "<-loopback>"),
		chromedp.Flag("disable-quic", true),
		// WebRTC may use only proxied TCP (the proxy's allow-list and address
		// filter apply). This Chrome honours webrtc-ip-handling-policy; the
		// force- spelling alone let pages send UDP to any address (doc 38
		// re-review, BR-M5). Both are kept for older builds.
		chromedp.Flag("webrtc-ip-handling-policy", "disable_non_proxied_udp"),
		chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"),
		chromedp.Flag("disable-extensions", true),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-sync", true),
		chromedp.Flag("no-first-run", true),
		// No browser-initiated traffic: updates, sign-in, safe-browsing
		// lists, metrics and the like (seen in the live check).
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("disable-domain-reliability", true),
		chromedp.Flag("disable-client-side-phishing-detection", true),
		chromedp.Flag("safebrowsing-disable-auto-update", true),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("disable-default-apps", true),
		chromedp.Flag("allow-browser-signin", "false"),
		chromedp.Flag("disable-features", "Translate,OptimizationHints,MediaRouter,DialMediaRouteProvider,AutofillServerCommunication,CertificateTransparencyComponentUpdater,OptimizationGuideModelDownloading,InterestFeedContentSuggestions"),
		chromedp.Flag("disable-blink-features", "BackgroundFetch,BackgroundSync,PeriodicBackgroundSync,NotificationTriggers"),
		chromedp.WindowSize(1280, 800),
	)
	vctx, cancel := context.WithTimeout(ctx, visitTimeout)
	defer cancel()
	actx, cancelA := chromedp.NewExecAllocator(vctx, opts...)
	defer cancelA()
	cctx, cancelC := chromedp.NewContext(actx)
	defer cancelC()

	// A visit is read-only: nothing it loads may write. Page-initiated
	// cross-origin POST/PUT/PATCH/DELETE (fetch, XHR, sendBeacon, workers)
	// and any non-GET document request are blocked (owner decision
	// 2026-11-15, doc 38 §13.5).
	if err := chromedp.ListenBrowser(cctx, func(ev any) {
		if e, ok := ev.(*fetch.EventRequestPaused); ok {
			go visitGate(cctx, px, e)
		}
	}); err != nil {
		return Page{}, fmt.Errorf("browser: starting the browser: %w", err)
	}
	if err := chromedp.Do(cctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny})
			return err
		}),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.CallBrowser(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*"}}})
			return err
		}),
		chromedp.Navigate(url),
		chromedp.Sleep(settleAfterNav),
	); err != nil {
		return Page{Blocked: px.blocked.Load()}, fmt.Errorf("browser: opening %s: %w", url, err)
	}
	var pg Page
	if pg.URL, err = chromedp.Run(cctx, chromedp.Location()); err != nil {
		return pg, err
	}
	pg.Title, _ = chromedp.Run(cctx, chromedp.Title())
	text, _ := chromedp.Run(cctx, chromedp.Evaluate[string](`document.body ? document.body.innerText : ""`))
	text = strings.ToValidUTF8(text, "")
	if len(text) > maxText {
		text, pg.Truncated = text[:maxText]+"…", true
	}
	pg.Text = text
	for _, q := range []int64{50, 30, 15} {
		shot, err := chromedp.Run(cctx, chromedp.Action[[]byte](func(ctx context.Context, _ *chromedp.Target) ([]byte, error) {
			r, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: &q})
			if err != nil {
				return nil, err
			}
			return r.Data, nil
		}))
		if err == nil && len(shot) <= maxScreenshot {
			pg.Screenshot = shot
			break
		}
	}
	pg.Blocked = px.blocked.Load()
	pg.Background = px.background.Load()
	px.mu.Lock()
	for h := range px.hosts {
		pg.Hosts = append(pg.Hosts, h)
	}
	px.mu.Unlock()
	sort.Strings(pg.Hosts)
	return pg, nil
}

// visitGate decides one request of a read-only visit: writes are blocked
// (a non-GET document, or an unsafe method to another origin than the
// sender's, or from an unknown one); everything else continues (the proxy
// still filters destinations).
func visitGate(ctx context.Context, px *proxy, e *fetch.EventRequestPaused) {
	method := strings.ToUpper(e.Request.Method)
	block := serviceWorkerScript(e.Request.Headers) // no service workers in a visit either
	if !block && !safeMethod(method) {
		if e.ResourceType == network.ResourceTypeDocument {
			block = true
		} else {
			from := requestOrigin(e.Request.Headers)
			block = from == "" || from == "null" || from != OriginOf(e.Request.URL)
		}
	}
	if block {
		px.blocked.Add(1)
		_, _ = chromedp.CallBrowser(ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		return
	}
	_, _ = chromedp.CallBrowser(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
}

// DataURL is the screenshot as a data URL for events and the dashboard.
func (p Page) DataURL() string {
	if len(p.Screenshot) == 0 {
		return ""
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(p.Screenshot)
}

// removeProfile deletes the throwaway profile. On Windows the browser's
// helper processes (renderer, GPU, crash handler) can keep files open for a
// moment after the browser is stopped, and a single RemoveAll then fails
// silently and leaves browsing data on disk; so it retries for a few seconds.
func removeProfile(dir string) {
	for i := 0; i < 50; i++ {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
