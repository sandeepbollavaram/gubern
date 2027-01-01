package approvals

// Re-review 14 (independent, fresh context). Policy 5 at the approvals
// service: VisibleText against the Unicode properties that define
// invisible characters, idempotence, the hash binding, and the paths that
// write approvals without Create (replicated create entries, Restore).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"
)

// Property: every default-ignorable, variation-selector, format, space
// (other than the plain one) and non-character code point is escaped.
func TestRR14_VisibleTextCoversInvisibleProperties(t *testing.T) {
	var missed []string
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		if r == '\n' || r == '\t' || r == ' ' {
			continue
		}
		invisible := unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector,
			unicode.Noncharacter_Code_Point, unicode.White_Space, unicode.Cf, unicode.Zs, unicode.Zl, unicode.Zp, unicode.Cc)
		if invisible && !HiddenRune(r) {
			missed = append(missed, "U+"+strings.ToUpper(strings.TrimLeft(hex4(r), "0")))
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING: VisibleText passes %d invisible code points raw: %v", len(missed), missed[:min(len(missed), 40)])
	}
}

func hex4(r rune) string {
	const d = "0123456789ABCDEF"
	var b [6]byte
	for i := 5; i >= 0; i-- {
		b[i] = d[r&0xF]
		r >>= 4
	}
	return string(b[:])
}

// Property: VisibleText is idempotent on hostile mixes (marks stacked past
// the cap, marks after escapes, hidden runes between marks), so hashes
// rebuilt from stored, escaped fields still match.
func TestRR14_VisibleTextIdempotentOnMarks(t *testing.T) {
	inputs := []string{
		"x" + strings.Repeat("́", 9),
		"x" + strings.Repeat("́", 3) + "\u200d" + strings.Repeat("́", 7),
		"́́́́́́ at start",
		"a⃝⃝⃝⃝⃝⃝",
		"\\u{0301}" + strings.Repeat("́", 6),
		"x" + strings.Repeat("́\U0001D165", 30), // Mn alternating with a combining Mc (musical stem)
	}
	for _, s := range inputs {
		v := VisibleText(s)
		if VisibleText(v) != v {
			t.Errorf("FINDING: VisibleText not idempotent on %q: %q -> %q", s, v, VisibleText(v))
		}
		a := Action{Tool: "run_terminal", Params: map[string]any{"command": s}, Command: s}
		b := a
		b.Command = v
		if HashAction(a) != HashAction(b) {
			t.Errorf("FINDING: an action and its escaped card hash differently for %q", s)
		}
	}
	// Info: a combining Mc (U+1D165) resets the stacked-mark count, so marks
	// alternate past the cap; whether they stack visually depends on the font.
	alt := "x" + strings.Repeat("́\U0001D165", 30)
	if VisibleText(alt) == alt {
		t.Logf("NOTE (Info): 60 combining marks alternating Mn/Mc on one base pass unescaped (MaxStackedMarks counts Mn/Me only)")
	}
}

// A replicated create entry (or a snapshot restore) is applied as given:
// the card rule (escape, size limit) and the ask-always flag live in
// Create only. Nodes run the same code, so this needs a peer on an older
// version or a forged log entry; reported as defence in depth.
func TestRR14_ApplyCreateSkipsCardRule(t *testing.T) {
	s, _ := open(t, Options{})
	raw := Approval{ID: "00000000000000aa", SessionID: "s", Tool: "run_terminal",
		Description: "safe\u202e", Command: "echo\u200b", Preview: strings.Repeat("y", 3500), ActionHash: strings.Repeat("0", 64)}
	args, _ := json.Marshal(createArgs{TTLms: 60000, A: raw})
	// Fixed (doc 38 §13.21 R14-8): the oversized card is refused by Apply
	// too; an in-limit one is stored escaped.
	if _, err := s.Apply("create", args, time.Now(), ""); !errors.Is(err, ErrCardTooLarge) {
		t.Errorf("FINDING: Apply(\"create\") accepted a card over MaxCardBytes (err %v)", err)
	}
	raw.Preview = "y"
	args, _ = json.Marshal(createArgs{TTLms: 60000, A: raw})
	if _, err := s.Apply("create", args, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(raw.ID)
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	if strings.ContainsRune(got.Description, '‮') || strings.ContainsRune(got.Command, '​') {
		problems = append(problems, "hidden characters stored raw")
	}
	if len(got.Description)+len(got.Command)+len(got.Preview) > MaxCardBytes {
		problems = append(problems, "a card over MaxCardBytes stored pending")
	}
	if len(problems) > 0 {
		t.Errorf("FINDING (Low, defence in depth): Apply(\"create\") stores a pending card that Create would refuse: %s. "+
			"Channels then show it (Telegram cuts it with buttons: messaging TestRR14_ApprovalPromptStillCutsWithButtons)",
			strings.Join(problems, "; "))
	}
	// Restore takes rows as given too.
	var snap bytes.Buffer
	_ = json.NewEncoder(&snap).Encode(got)
	if err := s.Restore(&snap); err != nil {
		t.Fatal(err)
	}
}

// Property (R13-6 re-test): an ask-always approval stored without the
// human_required flag is still refused to the automatic decider, in
// Decide and in the consume gate.
func TestRR14_AskAlwaysWithoutFlagStillHuman(t *testing.T) {
	s, _ := open(t, Options{Authorizer: func(_ context.Context, _ Approval, d Decider) (Decider, error) { return d, nil }})
	for i, tool := range []string{"git_push", "delete_file", "devops_run", "config_change", "browser_click", "mcp_x"} {
		raw := Approval{ID: "00000000000000b" + string("0123456789abcdef"[i]), SessionID: "s", Tool: tool, ActionHash: strings.Repeat("1", 64)}
		args, _ := json.Marshal(createArgs{TTLms: 60000, A: raw})
		if _, err := s.Apply("create", args, time.Now(), ""); err != nil {
			t.Fatal(err)
		}
		_, err := s.Decide(context.Background(), raw.ID, Decision{Approve: true, Decider: Decider{Channel: AutomaticChannel}})
		if !errors.Is(err, ErrHumanRequired) {
			t.Errorf("FINDING: %s without the flag was decidable by auto-approve (err %v)", tool, err)
		}
	}
}
