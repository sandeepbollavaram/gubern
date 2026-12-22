package browser

// Re-review 9 (independent, fresh context): what the stored records keep of
// a browser_open (owner decision 2026-11-17, Option 3: stored metadata keeps
// the origin, approved or hashed; a URL's path and query are page-built and
// can carry typed text, doc 38 §13.10/§13.13).

import (
	"context"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// A first browser_open (no session yet) prepares without starting Chrome.
// Its record description, which is what every store keeps once the card is
// withheld (the approvals store after settlement, the run's text stream via
// emitCard, the ApprovalRequired event via ForStorage) and what the loop's
// audit entry names (browser_open has no RedactParams, so AuditAction is the
// card's own description), keeps the URL's path and query and the host,
// even when the person rejects it (an origin that was never approved).
func TestRR9_OpenRecordKeepsURLPathQueryAndUnapprovedHost(t *testing.T) {
	m := testManager(t)
	var open agents.Tool
	for _, tl := range Tools(m) {
		if tl.Name() == "browser_open" {
			open = tl
		}
	}
	const host = "rr9-unapproved-host.example"
	const q = "otp-RR9-open-559102"
	ctx := agentevents.WithRunID(authz.WithPrincipal(context.Background(), "owner"), "run-rr9")
	req, err := open.(agents.ApprovalPreparer).PrepareApproval(ctx, map[string]any{"url": "https://" + host + "/search?q=" + q, "session_id": "chat-rr9"})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	spec, _ := agents.SpecFor(open)
	audit := agents.AuditAction(spec, req)
	stored, _ := agentevents.ForStorage(agentevents.Event{Type: agentevents.ApprovalRequired, Tool: "browser_open",
		Approval: &agentevents.Pending{Tool: "browser_open", Description: req.Description, Preview: req.Preview, RecordDescription: req.AuditDescription}})
	var where []string
	if strings.Contains(req.AuditDescription, q) {
		where = append(where, "record description (approvals.db after settlement, text stream card line)")
	}
	if strings.Contains(stored.Approval.Description, q) {
		where = append(where, "stored approval_required event")
	}
	if strings.Contains(audit, q) {
		where = append(where, "loop audit entry agent.approval.requested")
	}
	if len(where) > 0 {
		t.Errorf("FINDING (Low): a browser_open's URL path and query (and an origin never approved) are kept in: %s. "+
			"Record description %q; the step record of the same URL keeps origin plus a path hash (recordURL).",
			strings.Join(where, "; "), req.AuditDescription)
	}
	if !strings.Contains(req.Description, q) || !strings.Contains(req.Preview, host) {
		t.Errorf("control: the card the person sees must show the full URL: %q / %q", req.Description, req.Preview)
	}
}

// The person decides on the card as clients show it: the preview cut at
// agentevents.MaxOutput bytes (pendingInfo, pendingFromApproval), and at
// 3000 on Telegram. "Exact text" is %q of up to MaxTypeLen (2000) runes; a
// rune %q escapes (an invisible or control character) takes up to 6 bytes,
// so the exact text runs past the cut and the rest of the card (class,
// effect, target, page, origin) with it. What runs is the whole text.
func TestRR9_TypeCardExactTextCutBeforeItEnds(t *testing.T) {
	// Fixed (doc 38 \u00a713.16 R9-4): a text whose quoted form wouldn't fit on
	// the shown card is refused; the longest allowed one fits with the lines
	// after it.
	hidden := "pay-to-RR9 " + strings.Repeat("\u200b", MaxTypeLen-len("pay-to-RR9 ")-6) + "ENDRR9"
	if _, err := ParseAction(KindType, map[string]any{"text": hidden}); err == nil {
		t.Fatal("FINDING (Low): a text too long to show on the card was accepted")
	}
	text := "pay-to-RR9 " + strings.Repeat("\u200b", (MaxTypeShown-40)/6) + "ENDRR9"
	a, err := ParseAction(KindType, map[string]any{"text": text})
	if err != nil {
		t.Fatalf("control: the longest showable text is accepted (%d runes): %v", len([]rune(text)), err)
	}
	p := Prepared{ActionID: "ba_rr9", Action: a, PageURL: "https://shop.test/checkout", PageOrigin: "https://shop.test", Class: ClassInteraction,
		Why: "types into a field", Transmits: true, Target: Target{Tag: "input", Role: "textbox", Name: "Note", Ref: "e3"}}
	req := buildRequest("browser_type", map[string]any{"browser_session": "bs_x", "ref": "e3", "text": text}, p, BoundFrom(p), "bs_x", owner)
	shown := agentevents.Truncate(req.Preview, agentevents.MaxOutput)
	if !strings.Contains(req.Preview, "ENDRR9") {
		t.Fatalf("control: the full card ends the text: %d bytes", len(req.Preview))
	}
	if !strings.Contains(shown, "ENDRR9") || !strings.Contains(shown, "Class: ") || !strings.Contains(shown, "Origin: ") {
		t.Errorf("FINDING (Low): a person approving browser_type sees a card cut at %d bytes before the exact text ends "+
			"(the full card is %d bytes; shown keeps the end of the text: %v, the class line: %v, the origin line: %v): "+
			"the 2000-rune limit is on runes but %%q escapes invisible characters to 6 bytes each, so part of what is typed is never shown. "+
			"The one-line description shows only the first 80 runes.", agentevents.MaxOutput, len(req.Preview),
			strings.Contains(shown, "ENDRR9"), strings.Contains(shown, "Class: "), strings.Contains(shown, "Origin: "))
	}
}
