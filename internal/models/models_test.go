package models

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestValidateRoles(t *testing.T) {
	ok := map[string][]string{RoleDefault: {"ollama/qwen2.5-coder", "claude/claude-sonnet-5-5"}, RoleCode: {"ollama/x"}}
	if err := ValidateRoles(ok); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]map[string][]string{
		"unknown role":   {"admin": {"a/b"}},
		"no provider":    {RoleDefault: {"qwen"}},
		"empty model":    {RoleDefault: {"ollama/"}},
		"space":          {RoleDefault: {"ollama/a b"}},
		"duplicate":      {RoleDefault: {"a/b", "a/b"}},
		"more than 8":    {RoleDefault: {"a/1", "a/2", "a/3", "a/4", "a/5", "a/6", "a/7", "a/8", "a/9"}},
		"newline in id":  {RoleDefault: {"a/b\nc"}},
		"provider empty": {RoleDefault: {"/b"}},
	} {
		if ValidateRoles(bad) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := Settings{Roles: map[string][]string{RoleDefault: {"a/d"}, RoleCode: {"a/c"}}}
	if got := s.Candidates(RoleCode); len(got) != 1 || got[0] != "a/c" {
		t.Fatal(got)
	}
	if got := s.Candidates(RoleResearch); len(got) != 1 || got[0] != "a/d" {
		t.Fatalf("a role without a list uses the default role's: %v", got)
	}
	if (Settings{}).Candidates(RoleCode) != nil {
		t.Fatal("no roles: the providers' order")
	}
}

func TestStore_PersistsAndRefusesADamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	st, err := Open(path)
	if err != nil || st.Get().Offline || st.Get().Roles != nil {
		t.Fatalf("defaults: %+v %v", st.Get(), err)
	}
	if _, err := st.Update("owner", func(s *Settings) { s.Offline = true; s.Roles = map[string][]string{RoleCode: {"ollama/x"}} }); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update("owner", func(s *Settings) { s.Roles = map[string][]string{"admin": {"a/b"}} }); err == nil {
		t.Fatal("an invalid update was accepted")
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := again.Get()
	if !got.Offline || got.Roles[RoleCode][0] != "ollama/x" || got.By != "owner" || got.Since.IsZero() {
		t.Fatalf("reloaded %+v", got)
	}
	// A damaged file never silently means "online with no roles".
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	if _, err := Open(path); err == nil {
		t.Fatal("a damaged settings file was accepted")
	}
}

func TestLocalAddr(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.2", "192.168.1.9", "fd00::1", "::ffff:192.168.1.1"} {
		if !LocalAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s should be local", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "169.254.169.254", "100.64.0.1", "0.0.0.0", "2001:4860::8888", "fe80::1", "172.32.0.1"} {
		if LocalAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s must not be local", a)
		}
	}
	if !LocalEndpoint("localhost:11434") || !LocalEndpoint("127.0.0.1:1") || LocalEndpoint("api.example.com") || LocalEndpoint("8.8.8.8:443") {
		t.Fatal("LocalEndpoint")
	}
}

// The network half of strict offline: only local addresses, after
// resolving; no proxy; off, nothing changes.
func TestOfflineGuard(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("local")) }))
	defer local.Close()
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { proxied.Add(1); _, _ = w.Write([]byte("via proxy")) }))
	defer proxy.Close()
	pu, _ := url.Parse(proxy.URL)
	inner := &http.Transport{Proxy: http.ProxyURL(pu)}
	var on atomic.Bool
	g := NewOfflineGuard(inner, on.Load)
	var looked []string
	g.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		looked = append(looked, host)
		switch host {
		case "model.lan":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		case "rebind.example":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("93.184.216.34")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	c := &http.Client{Transport: g}

	// Off: the inner transport, proxy and all.
	if _, err := c.Get(local.URL); err != nil || proxied.Load() != 1 { //nolint:bodyclose // the test's connection or server is closed instead
		t.Fatalf("off: %v (proxied %d)", err, proxied.Load())
	}
	on.Store(true)
	resp, err := c.Get(local.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if proxied.Load() != 1 {
		t.Fatal("strict offline went through a proxy")
	}
	_, port, _ := strings.Cut(strings.TrimPrefix(local.URL, "http://"), ":")
	if resp, err := c.Get("http://model.lan:" + port + "/"); err != nil {
		t.Fatalf("a name resolving to a local address: %v", err)
	} else {
		_ = resp.Body.Close()
	}
	for _, u := range []string{"http://93.184.216.34:9/", "https://api.anthropic.com/v1/messages", "http://rebind.example:" + port + "/", "http://169.254.169.254/latest/meta-data/"} {
		_, err := c.Get(u) //nolint:bodyclose // the test's connection or server is closed instead
		if !errors.Is(err, ErrOffline) {
			t.Errorf("%s: %v (want ErrOffline)", u, err)
		}
	}
}
