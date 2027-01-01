package api

import (
	"net"
	"runtime"
	"strconv"
	"testing"
)

func port(t *testing.T, ln net.Listener) string {
	t.Helper()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

// A local program must not be able to answer on 127.0.0.1:<port> in front of
// a Gubern that listens on all interfaces (it would receive the CLI's key).
func TestListenExclusive_WildcardCannotBeShadowedOnLoopback(t *testing.T) {
	ln, err := listenExclusive(":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	shadow, err := net.Listen("tcp", "127.0.0.1:"+port(t, ln))
	if err == nil {
		_ = shadow.Close()
		t.Fatalf("a second process bound 127.0.0.1:%s while Gubern held :%s", port(t, ln), port(t, ln))
	}
}

// With the default loopback bind, a second process can't take 127.0.0.1:<port>.
// It may bind the wildcard :<port> (Windows allows that next to an exclusive
// specific bind), but loopback connections still reach the more specific
// listener, so the CLI keeps talking to Gubern.
func TestListenExclusive_LoopbackKeepsLoopbackClients(t *testing.T) {
	ln, err := listenExclusive("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	p := port(t, ln)
	if other, err := net.Listen("tcp", "127.0.0.1:"+p); err == nil {
		_ = other.Close()
		t.Fatalf("a second process bound 127.0.0.1:%s while Gubern held it", p)
	}
	squatter, err := net.Listen("tcp", ":"+p)
	if err != nil {
		return // refused outright: nothing else to check
	}
	defer func() { _ = squatter.Close() }()
	got := make(chan net.Listener, 2)
	for _, l := range []net.Listener{ln, squatter} {
		go func(l net.Listener) {
			c, err := l.Accept()
			if err == nil {
				_ = c.Close()
				got <- l
			}
		}(l)
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+p)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if winner := <-got; winner != ln {
		t.Fatal("a loopback client reached the wildcard squatter instead of Gubern")
	}
}

// Control: on Windows an ordinary bind can be shadowed, which is the reason
// for listenExclusive. If this ever stops failing, the test above proves
// nothing on this platform.
func TestListen_PlainWildcardIsShadowableOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the kernel refuses the shadowing bind here even without SO_EXCLUSIVEADDRUSE")
	}
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	shadow, err := net.Listen("tcp", "127.0.0.1:"+port(t, ln))
	if err != nil {
		t.Skipf("this Windows build refuses the shadowing bind on its own: %v", err)
	}
	_ = shadow.Close()
}

func TestDefaultAddrIsLoopbackOnly(t *testing.T) {
	host, _, err := net.SplitHostPort(DefaultAddr)
	if err != nil {
		t.Fatal(err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("DefaultAddr %q must bind loopback only; remote clients use the TLS listener", DefaultAddr)
	}
}
