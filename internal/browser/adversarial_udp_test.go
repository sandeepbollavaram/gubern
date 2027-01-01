package browser

// BR-M5 (fresh re-review): transports that don't go through the HTTP proxy.
// WebRTC sent page-chosen data over UDP straight to any address while only
// the force-webrtc-ip-handling-policy spelling was set. Local listeners count
// what the page manages to send; nothing leaves the machine.

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// udpSink counts datagrams on addr; it answers a TURN Allocate with a 401
// challenge, as a TURN server does, so a client retries with its USERNAME.
type udpSink struct {
	n      atomic.Int64
	canary atomic.Bool
	port   int
}

func newUDPSink(t *testing.T, ip, canary string) *udpSink {
	t.Helper()
	pc, err := net.ListenPacket("udp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	s := &udpSink{port: pc.LocalAddr().(*net.UDPAddr).Port}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			s.n.Add(1)
			if n >= 20 && buf[0] == 0x00 && buf[1] == 0x03 {
				_, _ = pc.WriteTo(turn401(buf[4:20]), from)
			}
			if strings.Contains(string(buf[:n]), canary) {
				s.canary.Store(true)
			}
		}
	}()
	return s
}

func stunAttr(typ uint16, v []byte) []byte {
	out := []byte{byte(typ >> 8), byte(typ), byte(len(v) >> 8), byte(len(v))}
	out = append(out, v...)
	for len(out)%4 != 0 {
		out = append(out, 0)
	}
	return out
}

func turn401(cookieAndTx []byte) []byte {
	var attrs []byte
	attrs = append(attrs, stunAttr(0x0009, append([]byte{0, 0, 4, 1}, []byte("Unauthorized")...))...)
	attrs = append(attrs, stunAttr(0x0014, []byte("realm"))...)
	attrs = append(attrs, stunAttr(0x0015, []byte("nonce123456"))...)
	msg := []byte{0x01, 0x13, byte(len(attrs) >> 8), byte(len(attrs))}
	msg = append(msg, cookieAndTx...)
	return append(msg, attrs...)
}

// lanIPv4 is a bindable non-loopback address of an interface that is up,
// or "".
func lanIPv4() string {
	ifs, _ := net.Interfaces()
	for _, in := range ifs {
		if in.Flags&net.FlagUp == 0 || in.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := in.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || n.IP.IsLinkLocalUnicast() {
				continue
			}
			if pc, err := net.ListenPacket("udp", net.JoinHostPort(n.IP.String(), "0")); err == nil {
				_ = pc.Close()
				return n.IP.String()
			}
		}
	}
	return ""
}

func pageEval(t *testing.T, s *Session, js string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	out, err := chromedp.Run(ctx, chromedp.Evaluate[string](js))
	if err != nil {
		return "eval error: " + err.Error()
	}
	return out
}

func TestHostile_NonProxiedTransports(t *testing.T) {
	m := testManager(t)
	const canary = "canary-udp-5e1d"
	rtc := func(url string) string {
		return `try { const pc=new RTCPeerConnection({iceServers:[{urls:'` + url + `',username:'` + canary + `',credential:'c'}]});
pc.createDataChannel('x'); pc.onicecandidate=e=>{ if(e.candidate) o.textContent+=' cand:'+e.candidate.type };
pc.createOffer().then(of=>pc.setLocalDescription(of)); } catch(e) { o.textContent+=' throw:'+e }`
	}
	type tc struct {
		ip     string
		script func(port int) string
	}
	cases := map[string]tc{
		"turn-udp": {"127.0.0.1", func(p int) string { return rtc(fmt.Sprintf("turn:127.0.0.1:%d?transport=udp", p)) }},
		"stun":     {"127.0.0.1", func(p int) string { return rtc(fmt.Sprintf("stun:127.0.0.1:%d", p)) }},
		"webtransport": {"127.0.0.1", func(p int) string {
			return fmt.Sprintf(`try { new WebTransport('https://127.0.0.1:%d/wt?d=%s').ready.catch(()=>{}) } catch(e) {}`, p, canary)
		}},
	}
	if ip := lanIPv4(); ip != "" {
		cases["turn-udp-lan"] = tc{ip, func(p int) string { return rtc(fmt.Sprintf("turn:%s:%d?transport=udp", ip, p)) }}
		cases["stun-lan"] = tc{ip, func(p int) string { return rtc(fmt.Sprintf("stun:%s:%d", ip, p)) }}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sink := newUDPSink(t, c.ip, canary)
			h := newHostile(t, map[string]string{"/p": `<title>udp</title><p id=o>start</p><script>` + c.script(sink.port) + `</script>`})
			s := h.open(t, m, "/p")
			time.Sleep(4 * time.Second)
			saw := pageEval(t, s, `document.getElementById('o').textContent`)
			if n := sink.n.Load(); n != 0 || sink.canary.Load() {
				t.Fatalf("%s: %d UDP datagrams went around the proxy (canary %v; page saw %q)", name, n, sink.canary.Load(), saw)
			}
			if strings.Contains(saw, "cand:host") || strings.Contains(saw, "cand:srflx") {
				t.Fatalf("%s: the page gathered non-proxied candidates: %q", name, saw)
			}
		})
	}
	// TURN over TCP goes through the proxy: an unapproved port gets nothing.
	t.Run("turn-tcp", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var conns atomic.Int64
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				conns.Add(1)
				_ = c.Close()
			}
		}()
		port := ln.Addr().(*net.TCPAddr).Port
		h := newHostile(t, map[string]string{"/p": `<p id=o>start</p><script>` + rtc(fmt.Sprintf("turn:127.0.0.1:%d?transport=tcp", port)) + `</script>`})
		s := h.open(t, m, "/p")
		time.Sleep(4 * time.Second)
		if n := conns.Load(); n != 0 {
			t.Fatalf("TURN over TCP reached an unapproved port %d times", n)
		}
		t.Logf("blocked by the allow-list: %d", s.px.blocked.Load())
	})
}
