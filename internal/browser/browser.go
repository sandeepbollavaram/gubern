package browser

import (
	"context"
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
	defer px.close()
	profile, err := os.MkdirTemp("", "gubern-browser-")
	if err != nil {
		return Page{}, err
	}
	defer os.RemoveAll(profile)

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(b.Exec),
		chromedp.UserDataDir(profile),
		chromedp.ProxyServer("http://"+px.addr()),
		// Everything through the proxy, loopback included.
		chromedp.Flag("proxy-bypass-list", "<-loopback>"),
		chromedp.Flag("disable-quic", true),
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
		chromedp.WindowSize(1280, 800),
	)
	vctx, cancel := context.WithTimeout(ctx, visitTimeout)
	defer cancel()
	actx, cancelA := chromedp.NewExecAllocator(vctx, opts...)
	defer cancelA()
	cctx, cancelC := chromedp.NewContext(actx)
	defer cancelC()

	if err := chromedp.Do(cctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny})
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

// DataURL is the screenshot as a data URL for events and the dashboard.
func (p Page) DataURL() string {
	if len(p.Screenshot) == 0 {
		return ""
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(p.Screenshot)
}
