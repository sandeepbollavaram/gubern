package api

import (
	"net"
	"net/http"
	"strings"
)

// burstExceptStaticDashboard applies the per-IP burst ban (mw) to every
// request except reads of the dashboard's own static files.
//
// Opening a freshly built dashboard fetches some sixty hashed asset files at
// once, and on loopback they arrive inside one second: together with the
// page's first API calls that crossed the burst threshold (100 a second) and
// banned the owner's own machine for five minutes (found by the G-12 browser
// run). Those files are embedded, read-only and cheap to serve, so they don't
// count. Every API route, the dashboard's API calls included, still counts,
// and the global request budget and per-key limits apply to everything.
//
// Two more exemptions (pentest PT-1): a flood from any local process (an
// agent-run command among them) banned 127.0.0.1 for five minutes and
// locked the owner out of the API, the emergency stop included.
//   - The emergency stop's routes (its state, stop and release) skip every
//     limiter, the global budget too (raw is the mux without limits). They
//     are still authorized like any route; the stop must always work.
//   - A request from loopback on the plain listener is never burst-banned:
//     the ban exists for network floods, and a local process could stop the
//     server anyway. The TLS listener (other devices) still counts.
func burstExceptStaticDashboard(burst func(http.Handler) http.Handler, next http.Handler, raw ...http.Handler) http.Handler {
	guarded := burst(next)
	unlimited := next
	if len(raw) > 0 && raw[0] != nil {
		unlimited = raw[0]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case emergencyStopRoute(r):
			unlimited.ServeHTTP(w, r)
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/dashboard/"):
			next.ServeHTTP(w, r)
		case plainLoopback(r):
			next.ServeHTTP(w, r)
		default:
			guarded.ServeHTTP(w, r)
		}
	})
}

// emergencyStopRoute reports a request for the emergency stop's own routes.
func emergencyStopRoute(r *http.Request) bool {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/emergency-stop":
		return true
	case r.Method == http.MethodPost && (r.URL.Path == "/api/emergency-stop" || r.URL.Path == "/api/emergency-stop/release"):
		return true
	}
	return false
}

// plainLoopback reports a request from this machine on the plain listener.
func plainLoopback(r *http.Request) bool {
	if r.TLS != nil {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// noStoreAPI marks API responses not cacheable (pentest PT-4): keys, audit
// records and status must not be kept by a browser or a proxy cache. A
// handler that sets its own Cache-Control keeps it.
func noStoreAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/internal/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
