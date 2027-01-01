//go:build integration

package integration

// gRPC through the edge, on the real binary: a grpc route with TLS and HTTP/2
// on the edge and cleartext HTTP/2 to real grpc-go backends.

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/sandeepbollavaram/vortex/internal/testutil"
)

type echoBackend struct {
	name     string
	canceled atomic.Int64
}

// echoService is hand-declared so the test needs no generated code.
var echoService = grpc.ServiceDesc{
	ServiceName: "test.Echo",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "Unary", Handler: unaryMethod},
		{MethodName: "Secret", Handler: unaryMethod},
	},
	Streams: []grpc.StreamDesc{
		{StreamName: "Count", Handler: countStream, ServerStreams: true},
		{StreamName: "Chat", Handler: chatStream, ServerStreams: true, ClientStreams: true},
	},
}

//nolint:revive // gRPC fixes this signature
func unaryMethod(srv any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
	b := srv.(*echoBackend)
	in := new(wrapperspb.StringValue)
	if err := dec(in); err != nil {
		return nil, err
	}
	switch in.Value {
	case "fail":
		_ = grpc.SetTrailer(ctx, metadata.Pairs("x-detail", "kept"))
		return nil, status.Error(codes.FailedPrecondition, "asked to fail")
	case "slow":
		select {
		case <-ctx.Done():
			b.canceled.Add(1)
			return nil, ctx.Err()
		case <-time.After(20 * time.Second):
		}
	case "who":
		return wrapperspb.String(b.name), nil
	}
	_ = grpc.SetTrailer(ctx, metadata.Pairs("x-detail", "done"))
	return wrapperspb.String("echo:" + in.Value), nil
}

func countStream(_ any, s grpc.ServerStream) error {
	in := new(wrapperspb.StringValue)
	if err := s.RecvMsg(in); err != nil {
		return err
	}
	n, _ := strconv.Atoi(in.Value)
	for i := 0; i < n; i++ {
		if err := s.SendMsg(wrapperspb.String(strconv.Itoa(i))); err != nil {
			return err
		}
	}
	return nil
}

func chatStream(srv any, s grpc.ServerStream) error {
	b := srv.(*echoBackend)
	for {
		in := new(wrapperspb.StringValue)
		if err := s.RecvMsg(in); err != nil {
			if err == io.EOF {
				return nil
			}
			b.canceled.Add(1)
			return err
		}
		if err := s.SendMsg(wrapperspb.String("re:" + in.Value)); err != nil {
			return err
		}
	}
}

// startEcho runs a cleartext grpc-go server and returns its port.
func startEcho(t *testing.T, name string, serving bool) (int, *grpc.Server, *echoBackend) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &echoBackend{name: name}
	s := grpc.NewServer()
	s.RegisterService(&echoService, b)
	hs := health.NewServer()
	if !serving {
		hs.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	}
	healthpb.RegisterHealthServer(s, hs)
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(s.Stop)
	return ln.Addr().(*net.TCPAddr).Port, s, b
}

func grpcRoute(name string, listen int, extra string, ports ...int) string {
	var bes []string
	for _, p := range ports {
		bes = append(bes, `{host: "127.0.0.1", port: `+strconv.Itoa(p)+`}`)
	}
	return `{name: "` + name + `", protocol: "grpc", listen: ` + strconv.Itoa(listen) +
		`, backends: [` + strings.Join(bes, ", ") + `]` + extra + `}`
}

func dialEdge(t *testing.T, port int, cfg *tls.Config) *grpc.ClientConn {
	t.Helper()
	if cfg == nil {
		// The edge uses its own local CA; the test is about gRPC, not trust.
		cfg = &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"} //nolint:gosec // test client
	}
	conn, err := grpc.NewClient("127.0.0.1:"+strconv.Itoa(port), grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func unary(ctx context.Context, conn *grpc.ClientConn, method, value string, opts ...grpc.CallOption) (string, error) {
	out := new(wrapperspb.StringValue)
	err := conn.Invoke(ctx, "/test.Echo/"+method, wrapperspb.String(value), out, opts...)
	return out.Value, err
}

func testCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func openChat(ctx context.Context, t *testing.T, conn *grpc.ClientConn) grpc.ClientStream {
	t.Helper()
	s, err := conn.NewStream(ctx, &echoService.Streams[1], "/test.Echo/Chat")
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	return s
}

func exchange(t *testing.T, s grpc.ClientStream, v string) {
	t.Helper()
	if err := s.SendMsg(wrapperspb.String(v)); err != nil {
		t.Fatalf("send %q: %v", v, err)
	}
	out := new(wrapperspb.StringValue)
	if err := s.RecvMsg(out); err != nil {
		t.Fatalf("receive after %q: %v", v, err)
	}
	if out.Value != "re:"+v {
		t.Fatalf("received %q, want %q", out.Value, "re:"+v)
	}
}

func TestGRPC_CallsStreamsAndTrailers(t *testing.T) {
	bin := getNetBinary(t)
	bePort, backend, echo := startEcho(t, "one", true)
	listen := testutil.FreePort(t)
	p := testutil.StartVortex(t, bin, testutil.WriteTestConfig(t, netConfig(grpcRoute("g", listen, "", bePort))))
	defer p.Stop(t)
	waitListening(t, "127.0.0.1:"+strconv.Itoa(listen))
	conn := dialEdge(t, listen, nil)
	ctx := testCtx(t, 90*time.Second)

	var trailer metadata.MD
	got, err := unary(ctx, conn, "Unary", "hi", grpc.Trailer(&trailer))
	if err != nil || got != "echo:hi" {
		t.Fatalf("unary = %q, %v", got, err)
	}
	if v := trailer.Get("x-detail"); len(v) != 1 || v[0] != "done" {
		t.Errorf("trailer x-detail = %v", v)
	}

	// A failed call keeps its status, message and trailer.
	trailer = nil
	_, err = unary(ctx, conn, "Unary", "fail", grpc.Trailer(&trailer))
	if s := status.Convert(err); s.Code() != codes.FailedPrecondition || s.Message() != "asked to fail" {
		t.Errorf("failed call = %v", err)
	}
	if v := trailer.Get("x-detail"); len(v) != 1 || v[0] != "kept" {
		t.Errorf("trailer of failed call = %v", v)
	}

	// Unknown method: the backend's own answer comes through.
	if _, err := unary(ctx, conn, "Nope", "x"); status.Code(err) != codes.Unimplemented {
		t.Errorf("unknown method = %v", err)
	}

	// Server streaming.
	cs, err := conn.NewStream(ctx, &echoService.Streams[0], "/test.Echo/Count")
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SendMsg(wrapperspb.String("500")); err != nil {
		t.Fatal(err)
	}
	if err := cs.CloseSend(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for {
		out := new(wrapperspb.StringValue)
		err := cs.RecvMsg(out)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("server stream after %d: %v", n, err)
		}
		if out.Value != strconv.Itoa(n) {
			t.Fatalf("message %d = %q", n, out.Value)
		}
		n++
	}
	if n != 500 {
		t.Fatalf("server stream delivered %d messages", n)
	}

	// Bidirectional: each answer arrives before the next message is sent, and
	// the stream survives a pause longer than the server's 30 s timeouts.
	bidi := openChat(ctx, t, conn)
	exchange(t, bidi, "a")
	exchange(t, bidi, "b")
	if testing.Short() {
		t.Log("short mode: not waiting out the server timeouts")
	} else {
		time.Sleep(33 * time.Second)
		exchange(t, bidi, "after the pause")
	}
	if err := bidi.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if err := bidi.RecvMsg(new(wrapperspb.StringValue)); err != io.EOF {
		t.Fatalf("end of bidi stream = %v", err)
	}

	// The caller's deadline ends the call, and the backend is told.
	short, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := unary(short, conn, "Unary", "slow"); status.Code(err) != codes.DeadlineExceeded {
		t.Errorf("slow call = %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for echo.canceled.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if echo.canceled.Load() == 0 {
		t.Error("backend call was not canceled after the deadline")
	}

	// A backend that dies mid-stream, and one that is gone: UNAVAILABLE.
	cut := openChat(ctx, t, conn)
	exchange(t, cut, "x")
	backend.Stop()
	if err := cut.RecvMsg(new(wrapperspb.StringValue)); status.Code(err) != codes.Unavailable {
		t.Errorf("stream with a dead backend = %v", err)
	}
	_, err = unary(ctx, conn, "Unary", "hi")
	if status.Code(err) != codes.Unavailable {
		t.Errorf("call with no backend = %v", err)
	}
	if s := status.Convert(err).Message(); strings.Contains(s, strconv.Itoa(bePort)) {
		t.Errorf("status message leaks the backend address: %q", s)
	}
}

func TestGRPC_RouteTimeoutHealthAndRateLimit(t *testing.T) {
	bin := getNetBinary(t)
	good, _, _ := startEcho(t, "good", true)
	bad, _, _ := startEcho(t, "bad", false)
	checked, limited, timed := testutil.FreePort(t), testutil.FreePort(t), testutil.FreePort(t)
	routes := strings.Join([]string{
		grpcRoute("checked", checked, `, health_check: {interval: "200ms"}`, good, bad),
		grpcRoute("limited", limited, `, rate_limit: {rpm: 1, burst: 2}`, good),
		grpcRoute("timed", timed, `, timeout: "1s"`, good),
	}, ",\n")
	p := testutil.StartVortex(t, bin, testutil.WriteTestConfig(t, netConfig(routes)))
	defer p.Stop(t)
	for _, port := range []int{checked, limited, timed} {
		waitListening(t, "127.0.0.1:"+strconv.Itoa(port))
	}
	ctx := testCtx(t, 30*time.Second)

	time.Sleep(time.Second) // a few health probes
	conn := dialEdge(t, checked, nil)
	for i := 0; i < 8; i++ {
		who, err := unary(ctx, conn, "Unary", "who")
		if err != nil || who != "good" {
			t.Fatalf("call %d reached %q (%v); a NOT_SERVING backend must get no calls", i, who, err)
		}
	}

	conn = dialEdge(t, limited, nil)
	var refused error
	for i := 0; i < 5 && refused == nil; i++ {
		_, refused = unary(ctx, conn, "Unary", "hi")
	}
	if status.Code(refused) != codes.ResourceExhausted {
		t.Errorf("over the rate limit = %v, want ResourceExhausted", refused)
	}

	conn = dialEdge(t, timed, nil)
	start := time.Now()
	if _, err := unary(ctx, conn, "Unary", "slow"); status.Code(err) != codes.DeadlineExceeded {
		t.Errorf("call past the route timeout = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("route timeout took %s", d)
	}
}

func TestGRPC_PolicyAndMTLS(t *testing.T) {
	bin := getNetBinary(t)
	port, _, _ := startEcho(t, "one", true)
	storeDir := t.TempDir()
	t.Setenv("GUBERN_MTLS_STORE", storeDir)
	t.Setenv("GUBERN_MASTER_KEY", testMasterKey)
	t.Setenv("GUBERN_POLICY_DIR", writePolicyDir(t, "package vortex\n\ndefault allow = true\n\nallow = false if { input.path == \"/test.Echo/Secret\" }\n"))

	open, mutual := testutil.FreePort(t), testutil.FreePort(t)
	routes := grpcRoute("open", open, "", port) + ",\n" + grpcRoute("mutual", mutual, ", mtls: true", port)
	p := testutil.StartVortex(t, bin, testutil.WriteTestConfig(t, netConfig(routes)))
	defer p.Stop(t)
	waitListening(t, "127.0.0.1:"+strconv.Itoa(open))
	waitListening(t, "127.0.0.1:"+strconv.Itoa(mutual))
	ctx := testCtx(t, 30*time.Second)

	conn := dialEdge(t, open, nil)
	if _, err := unary(ctx, conn, "Unary", "hi"); err != nil {
		t.Fatalf("allowed method: %v", err)
	}
	if _, err := unary(ctx, conn, "Secret", "hi"); status.Code(err) != codes.PermissionDenied {
		t.Errorf("method the policy denies = %v, want PermissionDenied", err)
	}

	if _, err := unary(ctx, dialEdge(t, mutual, nil), "Unary", "hi"); err == nil {
		t.Error("mtls route accepted a caller with no certificate")
	}
	// The route shows its own certificate and checks only the caller's.
	cfg := &tls.Config{
		InsecureSkipVerify: true, ServerName: "localhost", //nolint:gosec // test client
		GetClientCertificate: clientTLS(t, storeDir, "net-test").GetClientCertificate,
	}
	if _, err := unary(ctx, dialEdge(t, mutual, cfg), "Unary", "hi"); err != nil {
		t.Errorf("mtls route with a cluster certificate: %v", err)
	}
}
