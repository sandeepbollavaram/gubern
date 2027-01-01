package api

import (
	"net"
	"testing"
)

// The pairing link must name the address a phone on the same Wi-Fi can reach,
// not a VPN tunnel, WSL switch or host-only adapter. The interfaces below are
// the ones found on the development laptop on 2026-11-14 (Wi-Fi with the
// default gateway, Cloudflare WARP tunnel, WSL switch, VirtualBox host-only,
// a cable that was unplugged).
func TestPickLANAddress_PrefersTheGatewayInterface(t *testing.T) {
	up := net.FlagUp | net.FlagBroadcast | net.FlagMulticast | net.FlagRunning
	ifaces := []net.Interface{
		{Name: "CloudflareWARP", Flags: net.FlagUp | net.FlagRunning},    // point-to-point tunnel
		{Name: "vEthernet (WSL (Hyper-V firewall))", Flags: up},          // virtual switch
		{Name: "Ethernet 4", Flags: up},                                  // host-only, no gateway
		{Name: "Ethernet", Flags: net.FlagBroadcast | net.FlagMulticast}, // cable unplugged (down)
		{Name: "Wi-Fi", Flags: up},                                       // real LAN, default gateway
		{Name: "Loopback Pseudo-Interface 1", Flags: net.FlagUp | net.FlagLoopback},
	}
	addrs := map[string][]string{
		"CloudflareWARP":                     {"172.16.0.2/32"},
		"vEthernet (WSL (Hyper-V firewall))": {"172.26.64.1/20"},
		"Ethernet 4":                         {"192.168.56.1/24"},
		"Ethernet":                           {"192.168.20.91/22", "169.254.14.170/16"},
		"Wi-Fi":                              {"10.26.17.29/20"},
		"Loopback Pseudo-Interface 1":        {"127.0.0.1/8"},
	}
	lookup := func(i net.Interface) ([]net.Addr, error) {
		var out []net.Addr
		for _, c := range addrs[i.Name] {
			ip, n, err := net.ParseCIDR(c)
			if err != nil {
				t.Fatal(err)
			}
			n.IP = ip
			out = append(out, n)
		}
		return out, nil
	}
	got := pickLANAddress(ifaces, map[string]bool{"Wi-Fi": true}, lookup)
	if got != "10.26.17.29" {
		t.Fatalf("picked %q, want the Wi-Fi address 10.26.17.29", got)
	}
	// Without gateway information (macOS, or a lookup failure) a private
	// address on a real interface still wins over the tunnel and WSL.
	if got := pickLANAddress(ifaces, nil, lookup); got != "192.168.56.1" && got != "10.26.17.29" {
		t.Fatalf("without gateways picked %q, want a private address on a real interface", got)
	}
}
