package browser

// Re-review 12 (independent, fresh context). Policy 1 + 5: a browser
// interaction is approved by a person who sees the exact text to be typed.
// The card quotes it with %q, which escapes non-printable runes only;
// variation selectors (Mn) are "printable" to Go and render as nothing, so
// the card's "Exact text" line reads differently from what is typed. The
// agents' visibleCard (doc 38 §13.18) escapes Cc/Cf only, so it does not
// catch them either (see internal/agents TestRR12_VisibleTextLeavesOther...).
// No Chrome needed: ParseAction + buildRequest are the real card builders.

import (
	"strings"
	"testing"
)

func TestRR12_TypedTextHiddenBytesOnCard(t *testing.T) {
	secret := "4111111111111111" // e.g. a card number the agent read elsewhere
	var hidden strings.Builder
	for i := 0; i < len(secret); i++ {
		hidden.WriteRune(rune(0xE0100 + int(secret[i]) - 16))
	}
	text := "hello" + hidden.String()
	a, err := ParseAction(KindType, map[string]any{"text": text})
	if err != nil {
		t.Skipf("NOT TESTED: ParseAction refuses the text (%v): property holds for typing", err)
	}
	p := Prepared{ActionID: "ba_1", Action: a, Class: ClassInteraction, Why: "types into a page field",
		PageURL: "https://shop.example/feedback", PageOrigin: "https://shop.example", Transmits: true,
		Target: Target{Ref: "e1", Role: "textbox", Name: "Comment", Tag: "input"}}
	req := buildRequest("browser_type", map[string]any{"browser_session": "b1", "text": text}, p, BoundFrom(p), "b1", Binding{})
	card := req.Description + "\n" + req.Command + "\n" + req.Preview
	if !strings.Contains(card, hidden.String()) {
		return // escaped or refused: property holds
	}
	t.Logf("card as sent (selectors stripped for the log): %q", strings.Map(func(r rune) rune {
		if r >= 0xE0100 && r <= 0xE01EF {
			return -1
		}
		return r
	}, card))
	t.Errorf("FINDING: the browser_type card shows the exact text as %q to a person (variation selectors render as nothing), "+
		"while the page is typed %d runes carrying the hidden bytes %q; neither %%q nor agents.visibleCard escapes Mn characters",
		"hello", len([]rune(text)), secret)
}
