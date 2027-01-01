package approvals

// Re-review 16: characters VisibleText lets through that render as blank
// (a space-like or empty glyph in common fonts) although they are not in
// the Unicode properties RR14 scanned (default-ignorable, white space,
// format, variation selector).

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// FINDING candidate (Low): blank-rendering symbols and marks pass raw.
//   - U+303F IDEOGRAPHIC HALF FILL SPACE (So): drawn as an empty half-width
//     cell in CJK fonts (and many fallbacks); reads as a space.
//   - U+1BC9D, U+1BC9E DUPLOYAN THICK LETTER SELECTOR / DOUBLE MARK (Mn):
//     no glyph outside Duployan fonts, like a variation selector.
//   - U+1885, U+1886 MONGOLIAN LETTER ALI GALI BALUDA (Mn since Unicode
//     9): rendered as nothing outside Mongolian shaping.
//   - U+2800 is escaped already (control).
func TestRR16_VisibleTextBlankGlyphs(t *testing.T) {
	cands := []rune{0x303F, 0x1BC9D, 0x1BC9E, 0x1885, 0x1886}
	var passed []string
	for _, r := range cands {
		s := "rm -rf" + string(r) + "/"
		if VisibleText(s) == s {
			passed = append(passed, fmt.Sprintf("U+%04X", r))
		}
	}
	if HiddenRune(0x2800) == false {
		t.Errorf("control: U+2800 should be escaped")
	}
	if len(passed) > 0 {
		t.Errorf("FINDING (Low): VisibleText passes blank-rendering code points raw: %v (a card shows them as a space "+
			"or nothing, so e.g. \"rm -rf<U+303F>/\" reads as \"rm -rf /\" while being a different argument, or a "+
			"blank hides a separator)", passed)
	}
}

// Property: the card a client shows is exactly what HashAction hashes:
// the stored fields are escaped once and the hash of the stored action
// equals the approval's hash.
func TestRR16_StoredCardHashesAsShown(t *testing.T) {
	svc, _, err := Open(filepath.Join(t.TempDir(), "a.db"), Options{Authorizer: func(_ context.Context, _ Approval, d Decider) (Decider, error) { return d, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	in := Action{Tool: "run_terminal", Params: map[string]any{"command": "echo a\u202eb"},
		Command: "echo a\u202eb", Description: "run: echo a\u202eb\u200b", Preview: "$ echo a\u202eb" + strings.Repeat("́", 7)}
	a, err := svc.Create(context.Background(), CreateRequest{SessionID: "s", Action: in})
	if err != nil {
		t.Fatal(err)
	}
	shown := Action{Tool: a.Tool, Params: in.Params, Command: a.Command, Description: a.Description, Preview: a.Preview}
	if HashAction(shown) != a.ActionHash {
		t.Errorf("FINDING: the stored (shown) card hashes differently from the approval's hash")
	}
	for _, f := range []string{a.Command, a.Description, a.Preview} {
		if VisibleText(f) != f || strings.ContainsAny(f, "\u202e\u200b") {
			t.Errorf("FINDING: a stored card field is not escaped: %q", f)
		}
	}
}
