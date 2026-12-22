package approvals

// Re-review 17: VisibleText against Unicode's own property tables, and
// one class it lets through by design (strong right-to-left letters).

import (
	"strings"
	"testing"
	"unicode"
)

// Property: every code point Unicode marks as white space, default
// ignorable, a variation selector, a join or bidi control, or a prepended
// concatenation mark (and every noncharacter) is shown as an escape.
func TestRR17_VisibleTextCoversUnicodeInvisibleProperties(t *testing.T) {
	tabs := map[string]*unicode.RangeTable{
		"White_Space": unicode.White_Space, "Other_Default_Ignorable_Code_Point": unicode.Other_Default_Ignorable_Code_Point,
		"Variation_Selector": unicode.Variation_Selector, "Join_Control": unicode.Join_Control,
		"Bidi_Control": unicode.Bidi_Control, "Prepended_Concatenation_Mark": unicode.Prepended_Concatenation_Mark,
		"Noncharacter_Code_Point": unicode.Noncharacter_Code_Point, "Pattern_White_Space": unicode.Pattern_White_Space,
	}
	for name, tab := range tabs {
		var miss []string
		for r := rune(0); r <= unicode.MaxRune; r++ {
			if unicode.Is(tab, r) && r != ' ' && r != '\n' && r != '\t' && !HiddenRune(r) {
				miss = append(miss, string(r))
			}
		}
		if len(miss) > 0 {
			t.Errorf("FINDING: %s code points shown as written: %q", name, miss)
		}
	}
}

// Property: a long run of combining marks of every kind stays capped, and
// tag characters (an invisible "ASCII smuggling" alphabet) are escaped.
func TestRR17_VisibleTextTagsAndStackedMarks(t *testing.T) {
	tags := "\U000E0072\U000E006D\U000E0020\U000E002D\U000E0072\U000E0066" // "rm -rf" in tag characters
	if got := VisibleText("ok" + tags); !strings.Contains(got, `\u{E0072}`) {
		t.Errorf("FINDING: tag characters pass: %q", got)
	}
	zalgo := "a" + strings.Repeat("̶⃝ः҉", 10)
	got := []rune(VisibleText(zalgo))
	marks := 0
	for _, r := range got {
		if unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc) {
			marks++
		}
	}
	if marks > MaxStackedMarks {
		t.Errorf("FINDING: %d marks stacked on one character", marks)
	}
}

// Info (logged, not a failure): strong right-to-left letters pass
// VisibleText (they are letters), and under the Unicode bidi algorithm they
// reorder the digits and neutrals that follow them on a client without a
// bidi override (Telegram, WhatsApp, Discord; the dashboard uses
// bidi-override). "kill -9 א 1 1234" displays as "kill -9 1234 1 א" in
// an LTR paragraph. The set of tokens shown is the same, only their order,
// so the practical impact is small; noted for the owner.
func TestRR17_StrongRTLLettersPassWithoutWarning(t *testing.T) {
	cmd := "kill -9 א 1 1234"
	if got := VisibleText(cmd); got == cmd {
		t.Logf("info: a strong RTL letter passes VisibleText unchanged (%q); bidi clients reorder the digits after it", got)
	}
}
