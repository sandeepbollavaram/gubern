// Package dashboard serves the embedded Gubern management dashboard (build plan
// M7): a React single-page app, built by Vite and embedded into the binary, so
// the management UI ships with Gubern and needs no separate server. It is mounted
// at /dashboard/ by the management API.
package dashboard

import (
	"io/fs"
	"net/http"
	"strings"

	dashboardui "github.com/sandeepbollavaram/vortex/web/dashboard"
)

// indexPath is the SPA entry document served for any non-asset route.
const indexPath = "index.html"

// Handler returns an http.Handler serving the embedded dashboard under
// /dashboard/. Requests for existing files are served directly with long cache
// lifetimes; any other path falls back to index.html (with no-cache) so client-
// side routing (React Router) works on deep links and refreshes.
func Handler() http.Handler {
	// The dist/ subtree is the web root; strip the "dist" prefix so URLs map to
	// dist/<path>.
	sub, err := fs.Sub(dashboardui.DistFS, "dist")
	if err != nil {
		// A build error here means the embed is broken; serve a clear 500.
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "dashboard assets unavailable", http.StatusInternalServerError)
		})
	}

	fileServer := http.FileServer(http.FS(sub))
	return withSecurityHeaders(http.StripPrefix("/dashboard/", spaHandler(sub, fileServer)))
}

// contentSecurityPolicy allows only this origin's own scripts, styles,
// fonts and API, and images from here or inline data (agent browser
// screenshots). No page may frame the dashboard. Styles allow inline
// attributes, which charts set; scripts never run inline.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// withSecurityHeaders sets the browser protections on every dashboard
// response.
func withSecurityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", contentSecurityPolicy)
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Cross-Origin-Opener-Policy", "same-origin")
		hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.ServeHTTP(w, r)
	})
}

// spaHandler serves a file when it exists, otherwise falls back to index.html.
func spaHandler(root fs.FS, fileServer http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqPath := strings.TrimPrefix(r.URL.Path, "/")
		if reqPath == "" {
			serveIndex(w, r, root)
			return
		}
		if _, err := fs.Stat(root, reqPath); err != nil {
			// A missing build asset is a 404, never index.html: pages load as
			// separate chunks, and a tab opened before an upgrade asks for the
			// old chunk names. HTML served as a script fails with a confusing
			// MIME error; a 404 fails cleanly (and a reload fetches the new index).
			if strings.HasPrefix(reqPath, "assets/") {
				http.NotFound(w, r)
				return
			}
			// Not a real file: SPA route, serve index.html.
			serveIndex(w, r, root)
			return
		}
		// Real asset: cache aggressively (content-hashed filenames from Vite).
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fileServer.ServeHTTP(w, r)
	})
}

// serveIndex writes index.html with a no-cache header so a redeploy is picked up
// immediately while hashed assets stay cached.
func serveIndex(w http.ResponseWriter, _ *http.Request, root fs.FS) {
	data, err := fs.ReadFile(root, indexPath)
	if err != nil {
		http.Error(w, "dashboard index unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}
