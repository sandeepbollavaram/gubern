package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The unread rest of a small body is consumed after the handler; a large one
// isn't.
func TestDrainSmallBody(t *testing.T) {
	var left int
	h := drainSmallBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden) // refuses without reading
	}))
	small := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"reason":"x"}`))
	h.ServeHTTP(httptest.NewRecorder(), small)
	b, _ := io.ReadAll(small.Body)
	left = len(b)
	if left != 0 {
		t.Fatalf("%d bytes left unread", left)
	}
	big := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(strings.Repeat("a", drainBodyLimit+1)))
	h.ServeHTTP(httptest.NewRecorder(), big)
	b, _ = io.ReadAll(big.Body)
	if len(b) != drainBodyLimit+1 {
		t.Fatalf("a large body was read: %d left", len(b))
	}
}
