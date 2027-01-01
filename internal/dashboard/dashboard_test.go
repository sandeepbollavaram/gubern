package dashboard

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dashboardui "github.com/sandeepbollavaram/vortex/web/dashboard"
)

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// TestHandler_ServesEveryBuiltAsset: the index and every chunk the build
// produced are served as real files (pages load as separate chunks).
func TestHandler_ServesEveryBuiltAsset(t *testing.T) {
	sub, err := fs.Sub(dashboardui.DistFS, "dist")
	if err != nil {
		t.Fatal(err)
	}
	assets, err := fs.ReadDir(sub, "assets")
	if err != nil || len(assets) == 0 {
		t.Fatalf("no built assets: %v", err)
	}
	for _, a := range assets {
		rec := get(t, "/dashboard/assets/"+a.Name())
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<div id=\"root\">") {
			t.Errorf("%s: code %d", a.Name(), rec.Code)
		}
	}
	if rec := get(t, "/dashboard/"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "id=\"root\"") {
		t.Errorf("index: %d", rec.Code)
	}
}

func TestHandler_DeepLinkGetsIndex(t *testing.T) {
	rec := get(t, "/dashboard/agents")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "id=\"root\"") {
		t.Errorf("deep link: %d", rec.Code)
	}
}

// TestHandler_MissingAssetIs404: a chunk name from an older build must not be
// answered with index.html (the browser would try to run HTML as a script).
func TestHandler_MissingAssetIs404(t *testing.T) {
	if rec := get(t, "/dashboard/assets/Overview-OLDHASH.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing asset: %d, want 404", rec.Code)
	}
}

// TestHandler_SecurityHeaders: every dashboard response forbids framing and
// inline scripts, and the built page has no inline script the policy would
// block (or that an injected one could hide behind).
func TestHandler_SecurityHeaders(t *testing.T) {
	for _, path := range []string{"/dashboard/", "/dashboard/inbox", "/dashboard/favicon.svg"} {
		rec := get(t, path)
		h := rec.Header()
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "object-src 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", path, csp, want)
			}
		}
		if strings.Contains(strings.SplitN(strings.SplitN(csp, "script-src", 2)[1], ";", 2)[0], "unsafe") {
			t.Errorf("%s: scripts may run inline: %q", path, csp)
		}
		if h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers %v", path, h)
		}
	}
	body := get(t, "/dashboard/").Body.String()
	for _, tag := range strings.Split(body, "<script")[1:] {
		if !strings.Contains(strings.SplitN(tag, ">", 2)[0], "src=") {
			t.Errorf("index.html has an inline script: <script%s", strings.SplitN(tag, "</script>", 2)[0])
		}
	}
}
