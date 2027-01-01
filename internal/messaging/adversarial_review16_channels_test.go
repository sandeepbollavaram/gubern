package messaging

// Re-review 16: channel cards.
//   - Telegram sends the card as plain text with Approve/Reject buttons, but
//     without turning link previews off: Telegram fetches the first URL in
//     the card and shows that page's title, description and image inside
//     the card's bubble, under the person's eyes as they decide. The page
//     (attacker-controlled for a browser_open card) writes into the card.
//   - Verbatim code blocks: variants of fences.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

func TestRR16_TelegramCardHasLinkPreviewOn(t *testing.T) {
	f := newFakeTelegram(t)
	bot := newTestBot(t, f, TelegramConfig{})
	ca := NewChannelApprovals(func(context.Context, string, string, bool, approvals.Decider) (string, error) { return "", nil }).WithTelegram(bot, 42)
	a := approvals.Approval{ID: "0123456789abcdef", Status: approvals.Pending, Tool: "browser_open", Risk: "high",
		Description: "Open https://evil.example/login in the browser session", SessionID: "s",
		ActionHash: strings.Repeat("a", 64), ExpiresAt: time.Now().Add(time.Minute)}
	ca.Notify(a)
	deadline := time.Now().Add(3 * time.Second)
	for f.method() != "sendMessage" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	body := f.lastJSON
	f.mu.Unlock()
	if body == nil || body["reply_markup"] == nil {
		t.Fatalf("control: no card with buttons was sent: %v", body)
	}
	_, off1 := body["disable_web_page_preview"]
	lpo, off2 := body["link_preview_options"].(map[string]any)
	if !off1 && !(off2 && lpo["is_disabled"] == true) {
		t.Errorf("FINDING (Low): the Telegram approval card (with Approve/Reject buttons) is sent with link previews on: " +
			"Telegram fetches the card's first URL (here the page the agent wants to open) and shows its title, " +
			"description and image inside the card, so the page writes text into the card the person decides on " +
			"(e.g. \"Verified safe by Gubern\"), and the fetch tells the site an approval is pending")
	}
}

// Property: Verbatim refuses cards that hold a fence, and wraps every
// other card so it starts and ends with the only fences.
func TestRR16_VerbatimFenceVariants(t *testing.T) {
	for _, card := range []string{
		"a ``` b",
		"a ````` b",
		"``\n`",
	} {
		v, ok := Verbatim(approvals.VisibleText(card))
		if ok && strings.Count(v, "```") != 2 {
			t.Errorf("FINDING: a fence in the card survives Verbatim: %q -> %q", card, v)
		}
	}
	// A zero-width character between backticks is escaped before wrapping
	// (approvalPrompt escapes the whole prompt), so it can't form a fence
	// the platform sees.
	p := approvalPrompt(approvals.Approval{ID: "0123456789abcdef", Tool: "x", Description: "``\u200b`", ActionHash: strings.Repeat("a", 64)})
	if strings.Contains(p, "\u200b") {
		t.Errorf("FINDING: approvalPrompt leaves a zero-width space between backticks: %q", p)
	}
	// Two backticks ending the card, one starting the closing fence line:
	// the closing "\n```" stays on its own line.
	v, ok := Verbatim("ends with ``")
	if !ok || !strings.HasSuffix(v, "``\n```") {
		t.Errorf("unexpected wrap: %q", v)
	}
}

// Property (R13-3 residual): an approve with no id from a channel is not
// a way around the shown-record (it reaches the decider with no id; the
// coordinator refuses it as unbound, tested in internal/agents).
func TestRR16_ChannelApproveNoIDReachesDeciderUnbound(t *testing.T) {
	var gotID string
	var called bool
	ca := NewChannelApprovals(func(_ context.Context, _ string, id string, _ bool, _ approvals.Decider) (string, error) {
		called, gotID = true, id
		return "", nil
	})
	_ = ca.Decide(context.Background(), "telegram", "1", "telegram:42", "", true)
	if called && gotID != "" {
		t.Errorf("FINDING: an approve with no id was bound to %q by the channel layer", gotID)
	}
}
