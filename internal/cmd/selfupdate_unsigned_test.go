package cmd

import (
	"errors"
	"testing"
)

// Release integrity: without a pinned release-signing key an update is
// refused unless the person explicitly accepts integrity-only checking.
func TestUnsignedUpdateRefused(t *testing.T) {
	if err := unsignedRefusal(false, false); !errors.Is(err, errUnsignedUpdate) {
		t.Fatalf("no key, no flag: %v", err)
	}
	if unsignedRefusal(false, true) != nil || unsignedRefusal(true, false) != nil {
		t.Fatal("a pinned key, or an explicit --allow-unsigned, must proceed")
	}
}
