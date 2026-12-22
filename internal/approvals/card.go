package approvals

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// The approval card rule (owner policy: a person approves only what they
// can see; doc 38 §13.18–13.19). It is enforced here, where every approval
// is created, whichever path opens it: every card field is shown with its
// hidden characters escaped, and a card too large for the smallest client
// to show whole is refused, never cut.

// MaxCardBytes is the most a card's description, command and preview may
// hold together.
const MaxCardBytes = 2900

// ErrCardTooLarge: a card too large to show whole.
var ErrCardTooLarge = errors.New("this action is too large to show in full for a person's approval; do it in smaller steps")

// VisibleText shows characters that hide text or change how it reads as
// \u{XXXX} escapes: controls and format characters (Cc, Cf), private-use,
// surrogates and unassigned code points, line and paragraph separators,
// spaces other than the plain space, variation selectors, the combining
// grapheme joiner, fillers and blank glyphs, and combining marks stacked
// past MaxStackedMarks on one character (they draw over other card lines).
// Letters, numbers, punctuation, symbols and ordinary combining marks
// (accents, Indic vowel signs) pass, so scripts read as written.
//
// It is idempotent: cards are escaped at several layers and their hashes
// rebuilt from stored (escaped) fields, so escaping twice must change
// nothing. The price (doc 38 §13.20 R13-4, accepted): the characters
// \u{202E} typed literally read like an escaped U+202E. Either way the
// card shows a warning sign, and the action's parameters are hashed as
// given, so the two never share an approval.
func VisibleText(s string) string {
	return annotateHosts(escapeHidden(s))
}

// escapeHidden is VisibleText's escaping pass.
func escapeHidden(s string) string {
	runes := []rune(s)
	esc := make([]bool, len(runes))
	changed := false
	marks := 0
	for i, r := range runes {
		if unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc) { // any mark: alternating kinds still stack (doc 38 §13.21 I1)
			marks++
		} else {
			marks = 0
		}
		if HiddenRune(r) || marks > MaxStackedMarks {
			esc[i], changed = true, true
		}
	}
	if !changed {
		return s
	}
	var b strings.Builder
	for i, r := range runes {
		if esc[i] {
			fmt.Fprintf(&b, "\\u{%04X}", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// MaxStackedMarks is how many combining marks one character may carry on a
// card before the rest are shown as escapes.
const MaxStackedMarks = 4

// urlHost finds a URL's host on a card (scheme://[user@]host).
var urlHost = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.\-]*://(?:[^\s/@]*@)?([^\s/:?#\[\]@"'<>]+)`)

// annotateHosts follows every URL whose host isn't plain ASCII with the
// ASCII form the network uses, so a lookalike ("gіthub.com" with a
// Cyrillic і) is visible on any card, a command's included (doc 38
// §13.25 R18-6). Idempotent: a host already followed by its note is left.
func annotateHosts(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii || !strings.Contains(s, "://") {
		return s
	}
	ms := urlHost.FindAllStringSubmatchIndex(s, -1)
	for k := len(ms) - 1; k >= 0; k-- {
		h0, h1 := ms[k][2], ms[k][3]
		host := s[h0:h1]
		if strings.IndexFunc(host, func(r rune) bool { return r > 0x7E }) < 0 {
			continue
		}
		a, err := idna.Lookup.ToASCII(host)
		note := " (host in ASCII: " + a + ")"
		if err != nil || a == host {
			note = " (an internationalised host)"
		}
		end := ms[k][1]
		// The rest of the URL first: the note goes after the whole URL.
		for end < len(s) && !strings.ContainsRune(" \t\n\"'<>", rune(s[end])) {
			end++
		}
		if strings.HasPrefix(s[end:], note) {
			continue
		}
		s = s[:end] + note + s[end:]
	}
	return s
}

// HiddenRune reports a character a card shows as an escape.
func HiddenRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t' || r == ' ':
		return false
	case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), unicode.Is(unicode.Cs, r):
		return true
	case unicode.Is(unicode.Zs, r), unicode.Is(unicode.Zl, r), unicode.Is(unicode.Zp, r):
		return true // a space other than the plain one
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF, r >= 0x180B && r <= 0x180F:
		return true // variation selectors
	case r == 0x034F, r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0, r == 0x2800, r == 0x17B4, r == 0x17B5,
		r == 0x1D159, r == 0x16FE4, r == 0x17D2, r == 0x303F, r == 0x1BC9D, r == 0x1BC9E, r == 0x1885, r == 0x1886:
		return true // combining grapheme joiner, fillers, blank patterns
	case !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S):
		return true // unassigned or otherwise invisible
	}
	return false
}

// visibleAction applies the rule to an action's card fields (not its
// parameters, which run as given) and checks its size.
func visibleAction(a Action) (Action, error) {
	a.Description, a.Command, a.Preview = VisibleText(a.Description), VisibleText(a.Command), VisibleText(a.Preview)
	if len(a.Description)+len(a.Command)+len(a.Preview) > MaxCardBytes {
		return a, ErrCardTooLarge
	}
	return a, nil
}
