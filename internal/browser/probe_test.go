package browser

import (
	"context"
	"testing"
)

// The browser's own background traffic (update checks, sign-in, time sync)
// is refused: a visit to about:blank contacts no host at all.
func TestVisit_BrowserDoesNotPhoneHome(t *testing.T) {
	b := &Browser{Exec: Find()}
	if b.Exec == "" {
		t.Skip("no Chrome or Edge installed")
	}
	pg, err := b.Visit(context.Background(), "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Hosts) != 0 {
		t.Errorf("the browser contacted %v on its own", pg.Hosts)
	}
	t.Logf("background requests refused: %d", pg.Background)
}
