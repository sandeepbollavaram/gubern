package browser

// Re-review 11 (independent, fresh context). Policy 5: the card a person
// decides on shows the whole action. The loop accepts a browser card up to
// agentevents.MaxOutput-256 bytes (description + preview; cardTooLarge),
// but channel cards (internal/messaging approvalPrompt: Telegram, Discord,
// WhatsApp) cut the preview at 3000 bytes. A maximal browser_type card
// (MaxTypeShown) passes the loop's limit and loses lines past byte 3000 on
// a channel. No Chrome needed: buildRequest is the real card builder.

import (
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

const rr11ChannelPreviewMax = 3000 // internal/messaging maxApprovalPreview

func TestRR11_MaxTypeCardLinesBeyondChannelCut(t *testing.T) {
	// The longest text allowed: quoted, exactly MaxTypeShown bytes.
	text := strings.Repeat("a", MaxTypeShown-2-200) + strings.Repeat("\t", 100)
	a, err := ParseAction(KindType, map[string]any{"text": text})
	if err != nil {
		t.Fatalf("control: a text at MaxTypeShown should parse: %v", err)
	}
	p := Prepared{ActionID: "ba_1", Action: a, Class: ClassInteraction, Why: "types into a page field",
		PageURL: "https://shop.example/checkout?step=" + strings.Repeat("s", 300), PageOrigin: "https://shop.example",
		PageTitle: strings.Repeat("T", 120), Transmits: true,
		Target: Target{Ref: "e12", Role: "textbox", Name: strings.Repeat("N", 400), Tag: "textarea"}}
	req := buildRequest("browser_type", map[string]any{"browser_session": "b1", "text": text}, p, BoundFrom(p), "b1", Binding{})
	total := len(req.Description) + len(req.Command) + len(req.Preview)
	if total > agentevents.MaxOutput-256 {
		t.Skipf("NOT TESTED: this card would be refused by cardTooLarge (%d bytes)", total)
	}
	if len(req.Preview) <= rr11ChannelPreviewMax {
		return // fits a channel card whole: property holds for this shape
	}
	cut := req.Preview[:rr11ChannelPreviewMax]
	var lost []string
	for _, line := range strings.Split(req.Preview, "\n") {
		if !strings.Contains(cut, line) {
			if i := strings.IndexByte(line, ':'); i > 0 {
				line = line[:i]
			}
			lost = append(lost, line)
		}
	}
	t.Errorf("FINDING: a browser_type card the loop accepts (%d bytes, limit %d) has a %d-byte preview; a channel card "+
		"(Telegram/Discord/WhatsApp) cuts it at %d, so a person deciding there doesn't see: %v",
		total, agentevents.MaxOutput-256, len(req.Preview), rr11ChannelPreviewMax, lost)
}
