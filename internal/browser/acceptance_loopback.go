//go:build browseracceptance

package browser

// Acceptance builds only (go build -tags browseracceptance): the browser may
// reach loopback test sites, so the real binary can be exercised against
// local pages. Release and normal builds never contain this file; there the
// proxy refuses loopback like every private or internal address.
func init() { acceptanceLoopback = true }
