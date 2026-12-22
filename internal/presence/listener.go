package presence

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The dedicated at-PC listener. It does one thing, confirm a pending
// request, and refuses everything that could make a request arrive from
// somewhere other than a browser tab on this computer that the person
// opened:
//
//   - bound to loopback only: 127.0.0.1 and [::1] on the same port (Bind
//     refuses any other address; see Bind for why both);
//   - the Host must be exactly localhost:<port> (DNS rebinding: a page from
//     another name that resolves here sends its own name);
//   - every POST must carry Origin http://localhost:<port>, Sec-Fetch-Site
//     same-origin when the browser sends it, a JSON body and the
//     X-Gubern-Presence header (CSRF: a cross-site form can't set either);
//   - no forwarding or proxy headers (Forwarded, X-Forwarded-*, Via, ...),
//     no Authorization or X-API-Key: this listener authenticates nothing by
//     key and never reads cookies, so a paired device or a script with the
//     key has nothing to present;
//   - no CORS: no Access-Control-* header is ever sent, OPTIONS is refused;
//   - small bodies, a global rate limit, short single-use challenges;
//   - pages carry a strict CSP (no inline script, no framing, nothing but
//     this origin), no-store, no referrer.
//
// The request ID travels in the URL fragment and in POST bodies, never in a
// path or query string, so it isn't in access logs or a Referer.

//go:embed page
var pageFS embed.FS

// Listen binds and serves the confirmation listener on addr until ctx ends.
func (s *Service) Listen(ctx context.Context, addr string, log *slog.Logger) error {
	ln, err := s.Bind(addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln, log)
}

// Bound is the listener's sockets: 127.0.0.1:<port> and, where this machine
// has IPv6 loopback, [::1]:<port>.
type Bound struct{ lns []net.Listener }

// Close closes every socket.
func (b *Bound) Close() error {
	var errs []error
	for _, l := range b.lns {
		errs = append(errs, l.Close())
	}
	return errors.Join(errs...)
}

// ErrLoopbackTaken is returned when another program holds the confirmation
// port on a loopback address the page's origin can resolve to.
var ErrLoopbackTaken = errors.New("presence: another program holds the confirmation port on a loopback address")

// Bind opens the listener. addr must be 127.0.0.1:<the configured port>:
// loopback only, never a wildcard or another interface.
//
// The page's origin is the NAME localhost, which browsers resolve to ::1
// first on most systems. Whoever holds [::1]:<port> therefore serves that
// origin (review 2026-11-15, finding 1: a local program squatting IPv6
// loopback could show a fake page, read the request ID and the enrollment
// code, and steer the owner's assertion). So the same port is also bound on
// [::1]; if IPv6 loopback exists but that bind fails, Bind fails (closed).
// Only when the machine has no IPv6 loopback at all is 127.0.0.1 alone used.
func (s *Service) Bind(addr string) (*Bound, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || port != strings.TrimPrefix(s.host, "localhost:") {
		return nil, errors.New("presence: the listener must be 127.0.0.1:<the configured port>")
	}
	v4, err := net.Listen("tcp4", addr)
	if err != nil {
		return nil, err
	}
	b := &Bound{lns: []net.Listener{v4}}
	if probe, perr := net.Listen("tcp6", "[::1]:0"); perr == nil {
		_ = probe.Close()
		v6, err := net.Listen("tcp6", net.JoinHostPort("::1", port))
		if err != nil {
			_ = b.Close()
			return nil, fmt.Errorf("%w ([::1]:%s): %v", ErrLoopbackTaken, port, err)
		}
		b.lns = append(b.lns, v6)
	}
	return b, nil
}

// Serve serves the confirmation page on every socket of b until ctx ends.
func (s *Service) Serve(ctx context.Context, b *Bound, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	addrs := make([]string, 0, len(b.lns))
	errc := make(chan error, len(b.lns))
	for _, ln := range b.lns {
		addrs = append(addrs, ln.Addr().String())
		go func(ln net.Listener) { errc <- srv.Serve(ln) }(ln)
	}
	log.Info("at-PC confirmation listener", "addrs", strings.Join(addrs, ","), "origin", s.origin)
	var first error
	for range b.lns {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) && first == nil {
			first = err
			_ = srv.Close() // one socket failed: stop all, nothing half-served
		}
	}
	return first
}

// maxBody bounds a POST body: a WebAuthn response is a few KiB.
const maxBody = 16 << 10

// relayHeaders mark a request that passed through something.
var relayHeaders = []string{
	"Forwarded", "Via", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
	"X-Forwarded-Port", "X-Forwarded-Server", "X-Real-Ip", "X-Client-Ip", "True-Client-Ip",
	"Cf-Connecting-Ip", "Fastly-Client-Ip", "X-Cluster-Client-Ip", "X-Original-Forwarded-For",
}

// limiter is a token bucket over every POST.
type limiter struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

const (
	rateBurst  = 20
	ratePerSec = 1.0
)

func (l *limiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last.IsZero() {
		l.tokens, l.last = rateBurst, now
	}
	l.tokens += now.Sub(l.last).Seconds() * ratePerSec
	if l.tokens > rateBurst {
		l.tokens = rateBurst
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

const csp = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func secureHeaders(h http.Header) {
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "publickey-credentials-get=(self), publickey-credentials-create=(self), camera=(), microphone=(), geolocation=()")
}

// refusal is a listener refusal: a status and a reason the page shows.
func refuse(w http.ResponseWriter, code int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}

// transportOK applies the checks every request passes.
func (s *Service) transportOK(r *http.Request) (int, string) {
	if r.TLS != nil {
		return http.StatusMisdirectedRequest, "wrong listener"
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || (ip != "127.0.0.1" && ip != "::1") {
		return http.StatusForbidden, "only this computer can use this page"
	}
	if !strings.EqualFold(r.Host, s.host) {
		return http.StatusMisdirectedRequest, "open this page as " + s.origin
	}
	for _, h := range relayHeaders {
		if _, ok := r.Header[http.CanonicalHeaderKey(h)]; ok {
			return http.StatusForbidden, "relayed requests are refused"
		}
	}
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-forwarded-") {
			return http.StatusForbidden, "relayed requests are refused"
		}
	}
	if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("Proxy-Authorization") != "" {
		return http.StatusForbidden, "this page takes no keys"
	}
	if r.URL.RawQuery != "" {
		return http.StatusBadRequest, "no query strings"
	}
	return 0, ""
}

// Handler is the listener's HTTP handler (exported for tests).
func (s *Service) Handler() http.Handler {
	lim := &limiter{}
	mux := http.NewServeMux()
	page := func(name, ctype string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, err := pageFS.ReadFile("page/" + name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", ctype)
			_, _ = w.Write(b)
		}
	}
	mux.HandleFunc("GET /{$}", page("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /confirm", page("confirm.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /assets/confirm.js", page("confirm.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /assets/confirm.css", page("confirm.css", "text/css; charset=utf-8"))
	mux.HandleFunc("POST /v1/request", s.api(func(id string, _ apiBody) (any, error) { return s.view(id) }))
	mux.HandleFunc("POST /v1/assert/begin", s.api(func(id string, _ apiBody) (any, error) { return s.beginAssert(id) }))
	mux.HandleFunc("POST /v1/assert/finish", s.api(func(id string, b apiBody) (any, error) {
		if err := s.finishAssert(id, b.Credential); err != nil {
			return nil, err
		}
		return map[string]string{"status": "verified"}, nil
	}))
	mux.HandleFunc("POST /v1/enroll/begin", s.api(func(id string, b apiBody) (any, error) { return s.beginEnroll(id, b.Code) }))
	mux.HandleFunc("POST /v1/enroll/finish", s.api(func(id string, b apiBody) (any, error) { return s.finishEnroll(id, b.Credential) }))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w.Header())
		// Read the (bounded) body before any check, so a refusal is always
		// delivered: answering and closing with unread bytes makes Windows
		// reset the connection, and the client loses the refusal.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Body != nil {
			b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err != nil || len(b) > maxBody {
				w.Header().Set("Connection", "close")
				refuse(w, http.StatusRequestEntityTooLarge, "request too large")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		if code, why := s.transportOK(r); code != 0 {
			refuse(w, code, why)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			// Pages are only ever top-level documents or this origin's own
			// subresources.
			if d := r.Header.Get("Sec-Fetch-Dest"); d != "" && d != "document" && d != "script" && d != "style" && d != "empty" {
				refuse(w, http.StatusForbidden, "this page can't be embedded")
				return
			}
		case http.MethodPost:
			if r.Header.Get("Origin") != s.origin {
				refuse(w, http.StatusForbidden, "cross-origin requests are refused")
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
				refuse(w, http.StatusForbidden, "cross-site requests are refused")
				return
			}
			if r.Header.Get("X-Gubern-Presence") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				refuse(w, http.StatusForbidden, "not from the confirmation page")
				return
			}
			if !lim.allow(time.Now()) {
				refuse(w, http.StatusTooManyRequests, "too many requests; wait a moment")
				return
			}
		default:
			refuse(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type apiBody struct {
	ID         string          `json:"id"`
	Code       string          `json:"code,omitempty"`
	Credential json.RawMessage `json:"credential,omitempty"`
}

func (s *Service) api(fn func(id string, b apiBody) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			refuse(w, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		var b apiBody
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&b); err != nil || b.ID == "" || len(b.ID) > 64 {
			refuse(w, http.StatusBadRequest, "bad request")
			return
		}
		out, err := fn(b.ID, b)
		if err != nil {
			code := http.StatusForbidden
			switch {
			case errors.Is(err, ErrUnknownRequest), errors.Is(err, ErrExpired):
				code = http.StatusNotFound
			case errors.Is(err, ErrNeedAssertion):
				code = http.StatusConflict
			case errors.Is(err, ErrAudit), errors.Is(err, ErrStore):
				code = http.StatusServiceUnavailable
			}
			refuse(w, code, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}
}
