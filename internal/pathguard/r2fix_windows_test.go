//go:build windows

package pathguard

import (
	"errors"
	"testing"
)

// R2-1: IPv6 literals with a zone index, and admin-share final paths.
func TestIsThisComputer_ZonedIPv6Literals(t *testing.T) {
	for _, h := range []string{"0--1.ipv6-literal.net", "0--1s3.ipv6-literal.net", "zz--zz.ipv6-literal.net", "localhost.", "."} {
		if !isThisComputer(h) {
			t.Errorf("isThisComputer(%q) = false", h)
		}
	}
	// A link-local address that is not this machine's is a foreign host.
	if isThisComputer("fe80--dead-beef-dead-beefs99.ipv6-literal.net") {
		t.Error("a foreign link-local literal counted as this computer")
	}
}

func TestLocalFromUNC(t *testing.T) {
	got, err := localFromUNC(`\\localhost\D$\x\y`)
	if err != nil || got != `D:\x\y` {
		t.Errorf("admin share = %q, %v", got, err)
	}
	if _, err := localFromUNC(`\\localhost\share\x`); !errors.Is(err, ErrSpelling) {
		t.Errorf("other local share: %v, want ErrSpelling", err)
	}
	if got, _ := localFromUNC(`\\fileserver.example\share\x`); got != `\\fileserver.example\share\x` {
		t.Errorf("a foreign share changed: %q", got)
	}
}
