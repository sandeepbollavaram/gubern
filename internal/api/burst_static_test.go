package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/security"
)

// Loading the dashboard's static files never trips the burst ban; API calls
// still do.
func TestBurst_StaticDashboardFilesDontCount(t *testing.T) {
	bp := security.NewBurstProtection(security.BurstProtectionConfig{Threshold: 10, Window: time.Second, BanFor: time.Minute})
	h := burstExceptStaticDashboard(bp.Middleware(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	get := func(path string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "192.0.2.10:5000" // another device: loopback is never burst-banned (PT-1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 60; i++ {
		if c := get("/dashboard/assets/chunk.js"); c != http.StatusOK {
			t.Fatalf("static file %d refused: %d", i, c)
		}
	}
	if c := get("/api/status"); c != http.StatusOK {
		t.Fatalf("the first API call after the page load was refused: %d", c)
	}
	refused := false
	for i := 0; i < 30; i++ {
		if get("/api/status") == http.StatusTooManyRequests {
			refused = true
			break
		}
	}
	if !refused {
		t.Fatal("an API burst no longer trips the ban")
	}
	// A POST to a dashboard path is not a static read: it counts.
	r := httptest.NewRequest(http.MethodPost, "/dashboard/x", nil)
	r.RemoteAddr = "192.0.2.10:5000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("POST under /dashboard/ bypassed the ban: %d", w.Code)
	}
}

// Pentest PT-1: a flood from loopback never bans this machine, and the
// emergency stop's routes pass every limiter even for a banned address.
func TestBurst_LoopbackFloodNeverLocksOutTheStop(t *testing.T) {
	bp := security.NewBurstProtection(security.BurstProtectionConfig{Threshold: 10, Window: time.Second, BanFor: time.Minute})
	limited := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := burstExceptStaticDashboard(bp.Middleware(), limited, limited)
	do := func(method, path, remote string) int {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 200; i++ {
		if c := do(http.MethodGet, "/api/status", "127.0.0.1:5000"); c != http.StatusOK {
			t.Fatalf("loopback request %d refused (%d): a local flood locked this machine out", i, c)
		}
	}
	// Another device floods until banned; the stop still reaches the handler.
	for i := 0; i < 50; i++ {
		do(http.MethodGet, "/api/status", "192.0.2.10:5000")
	}
	if c := do(http.MethodGet, "/api/status", "192.0.2.10:5000"); c != http.StatusTooManyRequests {
		t.Fatalf("control: the flooding device wasn't banned (%d)", c)
	}
	for _, p := range [][2]string{{http.MethodPost, "/api/emergency-stop"}, {http.MethodGet, "/api/emergency-stop"}, {http.MethodPost, "/api/emergency-stop/release"}} {
		if c := do(p[0], p[1], "192.0.2.10:5000"); c != http.StatusOK {
			t.Errorf("%s %s from a banned address = %d; the stop's routes must pass every limiter", p[0], p[1], c)
		}
	}
}
