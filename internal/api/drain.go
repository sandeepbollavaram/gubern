package api

import (
	"io"
	"net/http"
)

// drainBodyLimit bounds how much of an unread request body is consumed after
// a handler returns.
const drainBodyLimit = 64 << 10

// drainSmallBody reads what's left of a small request body after the handler
// returns. A refusal (401, 403, 404, 429) is often written without reading
// the body; when the client asked for Connection: close, Go then closes the
// socket with unread bytes, Windows answers with a reset, and the client
// loses the refusal it was sent (seen in the presence browser run against
// the 404 of an unwired route). Bodies larger than the limit are left alone
// so a refused large upload isn't read in full.
func drainSmallBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if r.Body != nil && r.ContentLength > 0 && r.ContentLength <= drainBodyLimit {
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, drainBodyLimit))
		}
	})
}
