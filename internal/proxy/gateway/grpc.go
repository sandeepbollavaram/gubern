package proxygateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	proxyhttp "github.com/sandeepbollavaram/vortex/internal/proxy/http"
	"github.com/sandeepbollavaram/vortex/internal/security"
)

// gRPC status codes the proxy itself reports.
const (
	grpcStatusOK               = "0"
	grpcStatusUnknown          = "2"
	grpcStatusDeadlineExceeded = "4"
	grpcStatusPermissionDenied = "7"
	grpcStatusExhausted        = "8"
	grpcStatusUnimplemented    = "12"
	grpcStatusInternal         = "13"
	// grpcStatusUnavailable is returned when no backend can serve a request.
	grpcStatusUnavailable     = "14"
	grpcStatusUnauthenticated = "16"
)

const (
	grpcDialTimeout = 10 * time.Second
	// grpcDeadlineGrace is how long after a call's deadline the edge still
	// tries to hand the client its status before giving up on the stream.
	grpcDeadlineGrace = 5 * time.Second
	// grpcLastWrite is how long a caller that was idle for too long gets to
	// take its status.
	grpcLastWrite = time.Second
)

// IsGRPC reports whether req is a gRPC call, identified by a Content-Type of
// application/grpc (covering grpc, grpc+proto, grpc+json, grpc-web).
func IsGRPC(req *http.Request) bool {
	return strings.HasPrefix(req.Header.Get("Content-Type"), "application/grpc")
}

// GRPCProxyConfig configures a GRPCProxy.
type GRPCProxyConfig struct {
	Backends []proxyhttp.BackendAddr
	// Balancer defaults to round-robin with passive ejection of failing
	// backends.
	Balancer proxyhttp.Balancer
	// Timeout caps a whole call, streams included. 0 (the default) leaves only
	// the caller's own grpc-timeout, so long streams are not cut.
	Timeout time.Duration
	// IdleTimeout ends a call in which nothing was sent either way for this
	// long (default 15 minutes), so a silent caller can't hold one for ever.
	IdleTimeout time.Duration
	Logger      *slog.Logger
}

// A call can stay open as long as it is used, so the number open at once is
// limited: for the whole route, and for one client address, so that one
// caller can't use up the route.
const (
	defaultGRPCIdle    = 15 * time.Minute
	maxCallsPerRoute   = 4096
	maxCallsPerAddress = 512
)

var errIdleCall = errors.New("proxygateway: nothing was sent for too long")

// openCalls counts the calls in progress.
type openCalls struct {
	mu   sync.Mutex
	all  int
	from map[string]int
}

func (o *openCalls) enter(client string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.all >= maxCallsPerRoute || o.from[client] >= maxCallsPerAddress {
		return false
	}
	if o.from == nil {
		o.from = map[string]int{}
	}
	o.all++
	o.from[client]++
	return true
}

func (o *openCalls) leave(client string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.all--
	if o.from[client]--; o.from[client] <= 0 {
		delete(o.from, client)
	}
}

// GRPCProxy transparently reverse-proxies gRPC over HTTP/2: unary and
// streaming calls in both directions, with the status trailers intact.
// Backends speak cleartext HTTP/2 (h2c).
type GRPCProxy struct {
	balancer  proxyhttp.Balancer
	health    *proxyhttp.HealthBalancer // nil when a Balancer was supplied
	backends  []proxyhttp.BackendAddr
	transport *http.Transport
	timeout   time.Duration
	idle      time.Duration
	open      openCalls
	log       *slog.Logger
}

// NewGRPCProxy validates cfg and builds a GRPCProxy.
func NewGRPCProxy(cfg GRPCProxyConfig) (*GRPCProxy, error) {
	if len(cfg.Backends) == 0 {
		return nil, errors.New("proxygateway: gRPC proxy requires at least one backend")
	}
	p := &GRPCProxy{
		balancer: cfg.Balancer,
		backends: append([]proxyhttp.BackendAddr(nil), cfg.Backends...),
		timeout:  cfg.Timeout,
		idle:     cfg.IdleTimeout,
		log:      cfg.Logger,
	}
	if p.idle <= 0 {
		p.idle = defaultGRPCIdle
	}
	if p.log == nil {
		p.log = slog.Default()
	}
	if p.balancer == nil {
		rr, err := proxyhttp.NewRoundRobinBalancer(cfg.Backends)
		if err != nil {
			return nil, err
		}
		p.health = proxyhttp.NewHealthBalancer(rr, cfg.Backends)
		p.balancer = p.health
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	p.transport = &http.Transport{
		Protocols:          protocols,
		DialContext:        (&net.Dialer{Timeout: grpcDialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		DisableCompression: true,
		IdleConnTimeout:    90 * time.Second,
		// A connection that goes quiet is pinged, so a vanished backend is
		// noticed even while a long stream is waiting for its next message.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second},
	}
	return p, nil
}

// BackendHealth reports each backend's state (nil with a custom balancer).
func (p *GRPCProxy) BackendHealth() []proxyhttp.BackendHealth {
	if p.health == nil {
		return nil
	}
	return p.health.Health()
}

// Traffic summarises the route's recent calls.
func (p *GRPCProxy) Traffic() proxyhttp.Traffic {
	if p.health == nil {
		return proxyhttp.Traffic{}
	}
	return p.health.Traffic()
}

// Close drops idle backend connections.
func (p *GRPCProxy) Close() { p.transport.CloseIdleConnections() }

// callerSide is the caller's half of a call. The transport waits for a read of
// the caller's body to return before it ends a call, whatever ended it: the
// backend's status, a lost connection, a deadline. A caller that is quiet (one
// waiting for an answer on an open stream, say) would therefore keep the call
// and never get its status, so whoever ends the call has to end that read.
type callerSide struct {
	body  io.Reader
	ctl   *http.ResponseController
	quiet *time.Timer // runs out when nothing was sent for the idle limit
	idle  time.Duration
	used  atomic.Bool // something was read from body

	mu   sync.Mutex
	over bool // the handler is returning: its writer can't be used any more
}

// active notes that something was sent, either way.
func (c *callerSide) active() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.over {
		c.quiet.Reset(c.idle)
	}
}

// endRead makes a read of the caller's body return now.
func (c *callerSide) endRead() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.over {
		_ = c.ctl.SetReadDeadline(time.Now())
	}
}

// endWrite gives a write to the caller only a moment more.
func (c *callerSide) endWrite() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.over {
		_ = c.ctl.SetWriteDeadline(time.Now().Add(grpcLastWrite))
	}
}

func (c *callerSide) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.over = true
	c.quiet.Stop()
}

// attemptBody is the caller's body as one attempt at a backend sees it. An
// attempt that never read it leaves it whole for the next one.
type attemptBody struct {
	caller *callerSide

	mu      sync.Mutex
	reading bool
	closed  bool
}

func (b *attemptBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, http.ErrBodyReadAfterClose
	}
	b.reading = true
	b.mu.Unlock()
	b.caller.used.Store(true)
	n, err := b.caller.body.Read(p)
	b.mu.Lock()
	b.reading = false
	b.mu.Unlock()
	if n > 0 {
		b.caller.active()
	}
	return n, err
}

// Close ends a read that is waiting. Closing the real body is the server's job.
func (b *attemptBody) Close() error {
	b.mu.Lock()
	b.closed = true
	waiting := b.reading
	b.mu.Unlock()
	if waiting {
		b.caller.endRead()
	}
	return nil
}

// ServeHTTP forwards one call to a backend and streams the answer back.
func (p *GRPCProxy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	client := clientOf(req)
	if !p.open.enter(client) {
		writeGRPCStatus(w, grpcStatusExhausted, "too many open calls")
		return
	}
	defer p.open.leave(client)
	ctx, stop := context.WithCancelCause(req.Context())
	defer stop(nil)
	deadline, hasDeadline := time.Duration(0), false
	if d, ok := grpcTimeout(req.Header.Get("Grpc-Timeout")); ok {
		deadline, hasDeadline = d, true
	}
	// Whose limit ends the call decides who is at fault when it runs out: a
	// caller can ask for a nanosecond, and that must not count against the
	// backend, or a few such calls would take every backend out of service.
	routeLimit := p.timeout > 0 && (!hasDeadline || p.timeout < deadline)
	if routeLimit {
		deadline, hasDeadline = p.timeout, true
	}

	// The server's read and write timeouts are meant for ordinary requests;
	// they would cut a stream in the middle. A call with a deadline keeps a
	// bound a little past it instead. Writers that can't change deadlines
	// (test recorders) just keep theirs.
	ctl := http.NewResponseController(w)
	until := time.Time{}
	if hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deadline)
		defer cancel()
		until = time.Now().Add(deadline + grpcDeadlineGrace)
	}
	_ = ctl.SetReadDeadline(until)
	_ = ctl.SetWriteDeadline(until)

	caller := &callerSide{body: req.Body, ctl: ctl, idle: p.idle, quiet: time.AfterFunc(p.idle, func() { stop(errIdleCall) })}
	defer caller.release()
	if req.Body == nil {
		caller.body = bytes.NewReader(nil)
	}
	// The transport looks at the context only between two reads of the body.
	defer context.AfterFunc(ctx, func() {
		caller.endRead()
		if errors.Is(context.Cause(ctx), errIdleCall) {
			caller.endWrite()
		}
	})()

	var (
		resp    *http.Response
		backend proxyhttp.BackendAddr
		start   time.Time
		err     error
	)
	for attempt := 0; attempt < len(p.backends); attempt++ {
		backend, err = p.balancer.Next(req)
		if err != nil {
			writeGRPCStatus(w, grpcStatusUnavailable, "no backend available")
			return
		}
		outreq := req.Clone(ctx)
		outreq.URL.Scheme = "http"
		outreq.URL.Host = backend.Addr
		outreq.Host = req.Host
		outreq.RequestURI = ""
		outreq.Body = &attemptBody{caller: caller}
		setForwardingHeaders(outreq.Header, req)

		start = time.Now()
		resp, err = p.transport.RoundTrip(outreq)
		if err == nil {
			break
		}
		if req.Context().Err() != nil {
			// The caller went away: not the backend's fault.
			p.abandon(backend.Addr)
			return
		}
		if errors.Is(context.Cause(ctx), errIdleCall) {
			p.abandon(backend.Addr)
			writeGRPCStatus(w, grpcStatusUnavailable, "the call was idle for too long")
			return
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			if routeLimit {
				p.balancer.RecordResult(backend.Addr, false, time.Since(start))
			} else {
				p.abandon(backend.Addr)
			}
			writeGRPCStatus(w, grpcStatusDeadlineExceeded, "deadline exceeded")
			return
		}
		p.fail(backend.Addr, time.Since(start), err)
		var op *net.OpError
		if !errors.As(err, &op) || op.Op != "dial" || caller.used.Load() {
			break
		}
	}
	if err != nil {
		writeGRPCStatus(w, grpcStatusUnavailable, "backend unavailable")
		return
	}
	defer func() {
		stop(nil) // or Close waits for the caller's next message
		_ = resp.Body.Close()
	}()
	latency := time.Since(start)

	copyHeader(w.Header(), resp.Header)
	// The call ends with trailers, which a fixed length would rule out.
	w.Header().Del("Content-Length")
	w.WriteHeader(resp.StatusCode)

	// A status in the headers means a trailers-only answer: returning without
	// a flush keeps it one HTTP/2 headers frame, as clients expect.
	if status := resp.Header.Get("Grpc-Status"); status != "" {
		p.balancer.RecordResult(backend.Addr, status != grpcStatusUnavailable, latency)
		return
	}

	// Send the headers now (a server stream may stay quiet for a long time),
	// then each chunk as it arrives.
	_ = ctl.Flush()
	buf := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			caller.active()
			if _, werr := w.Write(buf[:n]); werr != nil {
				p.abandon(backend.Addr)
				return
			}
			_ = ctl.Flush()
		}
		if rerr == nil {
			continue
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		switch {
		case req.Context().Err() != nil:
			p.abandon(backend.Addr)
		case errors.Is(context.Cause(ctx), errIdleCall):
			p.abandon(backend.Addr)
			setTrailerStatus(w, grpcStatusUnavailable, "the call was idle for too long")
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			p.abandon(backend.Addr)
			setTrailerStatus(w, grpcStatusDeadlineExceeded, "deadline exceeded")
		default:
			p.fail(backend.Addr, latency, rerr)
			setTrailerStatus(w, grpcStatusUnavailable, "backend connection lost")
		}
		return
	}

	for k, vs := range resp.Trailer {
		for _, v := range vs {
			w.Header().Add(http.TrailerPrefix+k, v)
		}
	}
	status := resp.Trailer.Get("Grpc-Status")
	p.balancer.RecordResult(backend.Addr, status != grpcStatusUnavailable && resp.StatusCode < 502, latency)
	// grpc-web carries its status inside the body, so only native gRPC needs one.
	if status == "" && resp.StatusCode == http.StatusOK && !strings.HasPrefix(req.Header.Get("Content-Type"), "application/grpc-web") {
		setTrailerStatus(w, grpcStatusInternal, "backend ended the call without a status")
	}
}

// abandon ends a call that says nothing about the backend.
func (p *GRPCProxy) abandon(addr string) {
	if b, ok := p.balancer.(interface{ Abandon(addr string) }); ok {
		b.Abandon(addr)
		return
	}
	p.balancer.RecordResult(addr, true, 0)
}

// clientOf is the address a call is counted under: the edge's verdict when
// it has one, else the connection's.
func clientOf(req *http.Request) string {
	if ip, ok := security.ClientIPFromContext(req.Context()); ok {
		return ip
	}
	if host, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
		return host
	}
	return req.RemoteAddr
}

// setForwardingHeaders drops connection-level headers, which HTTP/2 forbids
// ("te: trailers" stays), and says who is calling. What the caller wrote in
// those headers is replaced, never passed on: a backend that trusts them
// could be told any address.
func setForwardingHeaders(h http.Header, req *http.Request) {
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" && !strings.EqualFold(name, "te") {
				h.Del(name)
			}
		}
	}
	for _, name := range []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade"} {
		h.Del(name)
	}
	for name := range h {
		if security.IsCallerIdentityHeader(name) {
			delete(h, name)
		}
	}
	if host, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
		h.Set("X-Forwarded-For", host)
		h.Set("X-Real-Ip", host)
	}
	if ip, ok := security.ClientIPFromContext(req.Context()); ok {
		h.Set(security.ClientIPHeader, ip)
		h.Set("X-Real-Ip", ip)
	}
	h.Set("X-Forwarded-Host", req.Host)
	if req.TLS != nil {
		h.Set("X-Forwarded-Proto", "https")
	} else {
		h.Set("X-Forwarded-Proto", "http")
	}
}

// fail records a backend failure. The detail goes to the log only: callers
// must not learn backend addresses.
func (p *GRPCProxy) fail(addr string, latency time.Duration, err error) {
	if p.health != nil {
		p.health.RecordError(addr, err.Error())
	}
	p.balancer.RecordResult(addr, false, latency)
	p.log.Warn("grpc backend call failed", "backend", addr, "err", err)
}

// healthRequest is a grpc.health.v1.HealthCheckRequest for the whole server:
// an empty message in one gRPC frame.
var healthRequest = []byte{0, 0, 0, 0, 0}

// RunHealthChecks probes every backend with the standard gRPC health service
// until ctx ends. A backend that does not answer SERVING gets no calls.
func (p *GRPCProxy) RunHealthChecks(ctx context.Context, interval time.Duration) {
	if p.health == nil {
		return
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	client := &http.Client{Transport: p.transport, Timeout: 3 * time.Second}
	probe := func() {
		done := make(chan struct{}, len(p.backends))
		for _, b := range p.backends {
			go func(addr string) {
				defer func() { done <- struct{}{} }()
				ok, reason := probeGRPC(ctx, client, addr)
				if ctx.Err() == nil {
					p.health.SetCheckResult(addr, ok, reason)
				}
			}(b.Addr)
		}
		for range p.backends {
			<-done
		}
	}
	probe()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			probe()
		}
	}
}

func probeGRPC(ctx context.Context, client *http.Client, addr string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/grpc.health.v1.Health/Check", bytes.NewReader(healthRequest))
	if err != nil {
		return false, "health check: " + err.Error()
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	resp, err := client.Do(req)
	if err != nil {
		return false, "health check: " + err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return false, "health check: " + err.Error()
	}
	status := resp.Header.Get("Grpc-Status")
	if status == "" {
		status = resp.Trailer.Get("Grpc-Status")
	}
	// HealthCheckResponse{status: SERVING} is field 1, varint 1.
	if resp.StatusCode != http.StatusOK || status != grpcStatusOK || len(body) != 7 || body[5] != 0x08 || body[6] != 0x01 {
		return false, "health check: not serving (grpc-status " + status + ")"
	}
	return true, ""
}

// grpcTimeout parses the grpc-timeout header: up to eight digits and a unit.
func grpcTimeout(v string) (time.Duration, bool) {
	if len(v) < 2 || len(v) > 9 {
		return 0, false
	}
	units := map[byte]time.Duration{'H': time.Hour, 'M': time.Minute, 'S': time.Second, 'm': time.Millisecond, 'u': time.Microsecond, 'n': time.Nanosecond}
	unit, ok := units[v[len(v)-1]]
	n, err := strconv.ParseUint(v[:len(v)-1], 10, 32)
	if !ok || err != nil {
		return 0, false
	}
	// Longer than a year is "no deadline", and keeps the product from
	// overflowing.
	const year = 365 * 24 * time.Hour
	if time.Duration(n) > year/unit {
		return 0, false
	}
	return time.Duration(n) * unit, true
}

// copyHeader copies all header values from src into dst.
func copyHeader(dst, src http.Header) {
	for k, vs := range src {
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// writeGRPCStatus writes a trailers-only answer: gRPC reports its own status
// in grpc-status, on an HTTP 200.
func writeGRPCStatus(w http.ResponseWriter, status, msg string) {
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "application/grpc")
	h.Set("Grpc-Status", status)
	h.Set("Grpc-Message", msg)
	w.WriteHeader(http.StatusOK)
}

// setTrailerStatus ends a call whose headers are already sent.
func setTrailerStatus(w http.ResponseWriter, status, msg string) {
	w.Header().Set(http.TrailerPrefix+"Grpc-Status", status)
	w.Header().Set(http.TrailerPrefix+"Grpc-Message", msg)
}

// GRPCStatusMiddleware turns a plain HTTP refusal (rate limit, IP block,
// policy, quota, unknown host) into the gRPC status a client understands. It
// wraps the whole chain of a grpc route.
func GRPCStatusMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !IsGRPC(r) {
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(&grpcRefusalWriter{ResponseWriter: w}, r)
		})
	}
}

type grpcRefusalWriter struct {
	http.ResponseWriter
	wrote   bool
	discard bool // the refusal's HTTP body is replaced by the gRPC status
}

// Unwrap lets http.ResponseController reach the connection.
func (w *grpcRefusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *grpcRefusalWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if code == http.StatusOK || w.Header().Get("Grpc-Status") != "" {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.discard = true
	status, msg := grpcStatusForHTTP(code)
	writeGRPCStatus(w.ResponseWriter, status, msg)
}

func (w *grpcRefusalWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.discard {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w *grpcRefusalWriter) Flush() {
	if !w.discard {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

func grpcStatusForHTTP(code int) (status, msg string) {
	switch code {
	case http.StatusUnauthorized:
		return grpcStatusUnauthenticated, "not authenticated"
	case http.StatusForbidden:
		return grpcStatusPermissionDenied, "refused by the edge"
	case http.StatusNotFound:
		return grpcStatusUnimplemented, "no such route"
	case http.StatusTooManyRequests:
		return grpcStatusExhausted, "rate limit exceeded"
	case http.StatusBadRequest, http.StatusInternalServerError:
		return grpcStatusInternal, "the edge could not handle the call"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return grpcStatusUnavailable, "backend unavailable"
	}
	return grpcStatusUnknown, "refused by the edge (HTTP " + strconv.Itoa(code) + ")"
}
