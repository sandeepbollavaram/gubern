//go:build !windows

package api

import (
	"bufio"
	"os"
	"strings"
)

// gatewayInterfaces names the network interfaces that have a default route.
// On Linux it reads /proc/net/route (destination 00000000); elsewhere it
// returns none and the address choice falls back to private ranges.
func gatewayInterfaces() map[string]bool {
	out := map[string]bool{}
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return out
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 2 && fields[1] == "00000000" && fields[2] != "00000000" {
			out[fields[0]] = true
		}
	}
	return out
}
