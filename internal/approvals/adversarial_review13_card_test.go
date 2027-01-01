package approvals

// Re-review 13 (independent, fresh context). Policy 5 (a person approves
// only what they can see; the action hash binds what was shown) and policy
// 1 (ask-always tools are human-required), at the approvals service where
// §13.19 moved the card rule.

import (
	"context"
	"errors"

	"strings"
	"testing"
	"unicode/utf8"
)

// Property: the rule is applied in Create for every opener: hidden
// characters escaped in every card field, an oversized card refused (the
// escaped size counts), and the stored hash is HashAction of what is shown.
func TestRR13_CreateEscapesAndBindsShownCard(t *testing.T) {
	s, _ := open(t, Options{})
	ctx := context.Background()
	a, err := s.Create(ctx, CreateRequest{SessionID: "s", Action: Action{Tool: "git_push", Params: map[string]any{"b": "main"},
		Description: "Push main to origin\u202egnp.exe", Command: "git push origin\u200b", Preview: "Latest: fix\U000E0041"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{a.Description, a.Command, a.Preview} {
		for _, r := range f {
			if HiddenRune(r) {
				t.Errorf("FINDING: a stored card field keeps hidden U+%04X: %q", r, f)
			}
		}
	}
	shown := Action{Tool: "git_push", Params: map[string]any{"b": "main"}, Description: a.Description, Command: a.Command, Preview: a.Preview}
	if HashAction(shown) != a.ActionHash {
		t.Errorf("FINDING: the stored action hash is not the hash of the card as stored/shown")
	}
	// 400 zero-width spaces are 1.2 KB raw but 3.2 KB escaped: refused.
	_, err = s.Create(ctx, CreateRequest{SessionID: "s", Action: Action{Tool: "run_terminal", Command: "echo " + strings.Repeat("\u200b", 400)}})
	if !errors.Is(err, ErrCardTooLarge) {
		t.Errorf("FINDING: a card over MaxCardBytes once escaped was accepted (err %v)", err)
	}
	if !a.HumanRequired {
		t.Errorf("FINDING: git_push was created without human_required")
	}
}

// VisibleText is not injective: a literal "\u{202E}" (eight visible
// characters the agent wrote) and a real U+202E escape to the same text,
// so the card can't tell the person which one the action carries, and two
// such cards hash alike. Any card field that is itself executed or written
// (a command, a file's content in a preview) is ambiguous on every client.
func TestRR13_VisibleTextNotInjective(t *testing.T) {
	literal := `echo safe \u{202E}` // as typed: backslash, u, {, 2, 0, 2, E, }
	raw := "echo safe \u202e"
	// Accepted (doc 38 §13.20 R13-4): VisibleText must stay idempotent
	// (cards are escaped at several layers and hashes are rebuilt from
	// stored, escaped fields), and an idempotent escape can't also be
	// injective. What must hold instead: escaping twice changes nothing,
	// and actions that differ in what runs (their parameters, hashed as
	// given) never share an approval.
	if v := VisibleText(raw); VisibleText(v) != v {
		t.Errorf("FINDING: VisibleText is not idempotent: %q -> %q", v, VisibleText(v))
	}
	a := Action{Tool: "run_terminal", Params: map[string]any{"command": literal}, Command: literal}
	b := Action{Tool: "run_terminal", Params: map[string]any{"command": raw}, Command: raw}
	if HashAction(a) == HashAction(b) {
		t.Errorf("FINDING: actions that run different commands hash alike")
	}
	if VisibleText(literal) == VisibleText(raw) {
		t.Logf("NOTE (accepted Low): %q and %q show alike; both show a warning sign", literal, raw)
	}
}

// Characters VisibleText still passes that render as nothing or blank in
// common fonts, or that let a short card cover others (stacked marks).
func TestRR13_VisibleTextBlankRunesStillRaw(t *testing.T) {
	cases := []struct {
		name string
		r    rune
	}{
		{"MUSICAL SYMBOL NULL NOTEHEAD (U+1D159, So, a blank glyph)", 0x1D159},
		{"KHITAN SMALL SCRIPT FILLER (U+16FE4, Mn, no glyph)", 0x16FE4},
		{"KHMER SIGN COENG (U+17D2, Mn, invisible alone)", 0x17D2},
		{"OGHAM SPACE MARK (U+1680, Zs)", 0x1680},
		{"IDEOGRAPHIC SPACE (U+3000, Zs)", 0x3000},
		{"HANGUL JUNGSEONG FILLER (U+1160, Lo)", 0x1160},
		{"MONGOLIAN VOWEL SEPARATOR (U+180E)", 0x180E},
		{"INVISIBLE TIMES (U+2062, Cf)", 0x2062},
		{"SHORTHAND FORMAT LETTER OVERLAP (U+1BCA0, Cf)", 0x1BCA0},
		{"EGYPTIAN HIEROGLYPH VERTICAL JOINER (U+13430, Cf)", 0x13430},
	}
	var raw []string
	for _, c := range cases {
		if s := "a" + string(c.r) + "b"; VisibleText(s) == s {
			raw = append(raw, c.name)
		}
	}
	if len(raw) > 0 {
		t.Errorf("FINDING (Low): VisibleText leaves %d blank-rendering characters raw: %v", len(raw), raw)
	}
	// Combining marks are unbounded: a few hundred stacked marks on one
	// letter draw over the lines above and below on most renderers
	// ("zalgo"), so a short card can visually cover other card lines.
	stack := "x" + strings.Repeat("̶҉", 300)
	if VisibleText(stack) == stack && len(stack) < MaxCardBytes {
		t.Logf("NOTE (Info): %d combining marks on one base letter pass VisibleText unchanged (%d bytes, under MaxCardBytes)",
			utf8.RuneCountInString(stack)-1, len(stack))
	}
}

// Bidi without control characters: right-to-left letters reorder the
// neutrals and numbers next to them. VisibleText passes letters (scripts
// read as written), so a card's logical and visual order can differ.
func TestRR13_RTLLettersReorderWithoutControls(t *testing.T) {
	s := "pay א 100 ב 9999" // Hebrew alef 100 bet 9999
	if VisibleText(s) == s {
		t.Logf("NOTE (Info): %q is shown raw; in an LTR line it renders as \"pay 9999 ב 100 א\" (the amounts swap visually). "+
			"No control characters are involved, so VisibleText can't see it; cards with mixed-direction text need bidi isolation "+
			"(dir=auto / <bdi> on the dashboard) or a warning.", s)
	}
}

// Policy 1: ask-always tools are human-required. Create sets the flag, but
// Decide's gate checks the stored flag and HumanOnlyTool only, not
// AskAlwaysTool. A row without the flag (written by a version before
// §13.19 R12-6; kept pending at Open in a cluster, where cancelStale
// doesn't run, and re-armed by git push Recover) is decided by
// auto-approve.
func TestRR13_DecideIgnoresAskAlwaysWithoutFlag(t *testing.T) {
	s, _ := open(t, Options{Clustered: false})
	ctx := context.Background()
	for _, tool := range []string{"git_push", "delete_file", "devops_run_command", "skill_install", "restore_checkpoint"} {
		a, err := s.Create(ctx, CreateRequest{SessionID: "s", Action: Action{Tool: tool, Description: "do " + tool}})
		if err != nil {
			t.Fatal(err)
		}
		// The row as an earlier version stored it.
		if _, err := s.db.Exec(`UPDATE approvals SET human_required = 0 WHERE id = ?`, a.ID); err != nil {
			t.Fatal(err)
		}
		got, err := s.Decide(ctx, a.ID, Decision{Approve: true, Decider: Decider{PrincipalID: "owner", Channel: AutomaticChannel}})
		if err == nil && got.Status == Approved {
			t.Errorf("FINDING (Low): auto-approve decided an ask-always %s approval whose row lacks human_required: "+
				"Decide checks a.HumanRequired || HumanOnlyTool(a.Tool), not AskAlwaysTool(a.Tool) (replicate.go's finish gate is the same)", tool)
		} else if !errors.Is(err, ErrHumanRequired) {
			t.Errorf("control: unexpected error %v", err)
		}
	}

}
