package browser

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// Browser actions (doc 37): the things a person does in a browser, as typed,
// validated values. Validation is deterministic and happens before any
// approval is asked, so a person is never asked to approve something that
// would be refused anyway.

// Viewport is the session's fixed window size (Visit uses the same).
const (
	ViewportW = 1280
	ViewportH = 800
	// MaxTypeLen bounds one typing action.
	MaxTypeLen = 2000
	// MaxTypeShown bounds the quoted form shown on the approval card, so
	// the whole text and the lines after it fit within the shown card
	// (agentevents.MaxOutput; Telegram shows less, but the text comes
	// second on the card).
	MaxTypeShown = 1500 // fits the smallest card limit with the other lines (doc 38 §13.18 R11-4)
	// MaxScroll bounds one scroll, in pixels.
	MaxScroll = 4000
)

// Kind is an action kind; each is its own tool (browser_<kind>).
type Kind string

// Action kinds.
const (
	KindMove   Kind = "move"
	KindClick  Kind = "click"
	KindType   Kind = "type"
	KindKey    Kind = "key"
	KindScroll Kind = "scroll"
	KindSelect Kind = "select"
)

// Action is one validated browser action.
type Action struct {
	Kind   Kind   `json:"kind"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	Button string `json:"button,omitempty"` // left, right, middle
	Count  int    `json:"count,omitempty"`  // 1 or 2 (double click)
	Text   string `json:"text,omitempty"`   // type: the text; select: the option value
	Key    string `json:"key,omitempty"`
	DX     int    `json:"dx,omitempty"`
	DY     int    `json:"dy,omitempty"`
}

// ErrBadAction is returned for an action that can't be performed safely.
var ErrBadAction = errors.New("browser: invalid action")

// allowedKeys are the keys an agent may press: navigation and editing keys,
// and a few chords. Nothing that opens browser UI (F12, Ctrl+Shift+I, Ctrl+P,
// Ctrl+S, Ctrl+O, Ctrl+T/N) or closes the window.
var allowedKeys = map[string]bool{
	"Enter": true, "Tab": true, "Shift+Tab": true, "Escape": true, "Backspace": true, "Delete": true, "Space": true,
	"ArrowUp": true, "ArrowDown": true, "ArrowLeft": true, "ArrowRight": true,
	"Home": true, "End": true, "PageUp": true, "PageDown": true,
	// No clipboard chords (Ctrl+C/X/V): the clipboard may be shared with the
	// person's desktop (doc 38 BR-L8).
	"Ctrl+A": true, "Ctrl+Z": true, "Ctrl+Y": true,
}

func intParam(p map[string]any, name string) (int, bool) {
	switch v := p[name].(type) {
	case float64:
		if v != float64(int(v)) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	}
	return 0, false
}

func point(p map[string]any) (int, int, error) {
	x, okx := intParam(p, "x")
	y, oky := intParam(p, "y")
	if !okx || !oky || x < 0 || y < 0 || x >= ViewportW || y >= ViewportH {
		return 0, 0, fmt.Errorf("%w: x and y must be whole pixels inside the %d×%d window", ErrBadAction, ViewportW, ViewportH)
	}
	return x, y, nil
}

// ParseAction validates the parameters of a browser_<kind> tool call.
func ParseAction(kind Kind, p map[string]any) (Action, error) {
	a := Action{Kind: kind}
	var err error
	switch kind {
	case KindMove:
		a.X, a.Y, err = point(p)
	case KindClick:
		a.X, a.Y, err = point(p)
		a.Button, _ = p["button"].(string)
		if a.Button == "" {
			a.Button = "left"
		}
		if a.Button != "left" && a.Button != "right" && a.Button != "middle" {
			return Action{}, fmt.Errorf("%w: button must be left, right or middle", ErrBadAction)
		}
		a.Count = 1
		if c, ok := intParam(p, "count"); ok {
			a.Count = c
		}
		if a.Count != 1 && a.Count != 2 {
			return Action{}, fmt.Errorf("%w: count must be 1 or 2", ErrBadAction)
		}
	case KindType:
		a.Text, _ = p["text"].(string)
		if a.Text == "" || !utf8.ValidString(a.Text) || utf8.RuneCountInString(a.Text) > MaxTypeLen {
			return Action{}, fmt.Errorf("%w: text must be 1–%d characters", ErrBadAction, MaxTypeLen)
		}
		// The card shows the text quoted (invisible characters escaped):
		// what is typed must fit on the card a person sees (doc 38 §13.16
		// R9-4).
		if len(approvals.VisibleText(fmt.Sprintf("%q", a.Text))) > MaxTypeShown {
			return Action{}, fmt.Errorf("%w: the text is too long to show in full on the approval card (it has many special or invisible characters); type it in shorter parts", ErrBadAction)
		}
	case KindKey:
		a.Key, _ = p["key"].(string)
		if !allowedKeys[a.Key] {
			// The refused value isn't echoed: errors reach step records
			// (doc 38 §13.16 R9-8).
			return Action{}, fmt.Errorf("%w: that key isn't allowed (allowed: navigation, editing, Ctrl+A/Z/Y)", ErrBadAction)
		}
	case KindScroll:
		dx, _ := intParam(p, "dx")
		dy, _ := intParam(p, "dy")
		if (dx == 0 && dy == 0) || abs(dx) > MaxScroll || abs(dy) > MaxScroll {
			return Action{}, fmt.Errorf("%w: scroll by up to %d pixels in x or y", ErrBadAction, MaxScroll)
		}
		a.DX, a.DY = dx, dy
	case KindSelect:
		a.X, a.Y, err = point(p)
		a.Text, _ = p["value"].(string)
		if err == nil && (a.Text == "" || len(a.Text) > 256) {
			err = fmt.Errorf("%w: value must be 1–256 characters", ErrBadAction)
		}
	default:
		return Action{}, fmt.Errorf("%w: unknown kind %q", ErrBadAction, kind)
	}
	if err != nil {
		return Action{}, err
	}
	return a, nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// SafeDescribe is Describe without typed text or chosen values: what
// records (history, events, audit, results) say (doc 38 BR-M2).
func (a Action) SafeDescribe() string {
	switch a.Kind {
	case KindType:
		return fmt.Sprintf("type %d characters into the field", utf8.RuneCountInString(a.Text))
	case KindSelect:
		return fmt.Sprintf("choose an option in the list at (%d, %d)", a.X, a.Y)
	}
	return a.Describe()
}

// Describe is the one line a person reads when approving the action.
func (a Action) Describe() string {
	switch a.Kind {
	case KindMove:
		return fmt.Sprintf("move the pointer to (%d, %d)", a.X, a.Y)
	case KindClick:
		what := "click"
		if a.Count == 2 {
			what = "double-click"
		}
		if a.Button != "left" {
			what = a.Button + " " + what
		}
		return fmt.Sprintf("%s at (%d, %d)", what, a.X, a.Y)
	case KindType:
		shown := a.Text
		if utf8.RuneCountInString(shown) > 80 {
			shown = string([]rune(shown)[:80]) + "…"
		}
		return fmt.Sprintf("type %q into the focused field", shown)
	case KindKey:
		return "press " + a.Key
	case KindScroll:
		return fmt.Sprintf("scroll by (%d, %d)", a.DX, a.DY)
	case KindSelect:
		return fmt.Sprintf("choose %q in the list at (%d, %d)", a.Text, a.X, a.Y)
	}
	return string(a.Kind)
}

// FieldInfo describes the focused (or targeted) form field, as read from the
// page by the session before typing.
type FieldInfo struct {
	Tag, Type, Name, ID, Autocomplete, Label string
}

// Hints that a field holds a credential or payment data: whole words in
// the field's type, name, id, autocomplete or label, longer telling
// substrings, and the standard autocomplete values. Whole words, so
// "shipping" doesn't match "pin".
var (
	sensitiveWords = map[string]bool{"password": true, "passwd": true, "pwd": true, "passcode": true, "pin": true, "otp": true,
		"totp": true, "2fa": true, "mfa": true, "cvv": true, "cvc": true, "csc": true, "iban": true, "ssn": true, "secret": true,
		"token": true, "apikey": true, "card": true}
	sensitiveSubstrings = []string{"password", "passcode", "cardnumber", "card_number", "card-number", "creditcard", "credit_card",
		"securitycode", "security_code", "accountnumber", "account_number", "routingnumber", "routing_number", "onetimecode", "one-time"}
	sensitiveAutocomplete = map[string]bool{"current-password": true, "new-password": true, "one-time-code": true}
)

// ErrSensitiveField is returned when an agent would type into a field that
// looks like a password, one-time code, card or account number: refused
// whatever is approved (doc 37 §3).
var ErrSensitiveField = errors.New("browser: typing into password, one-time-code, card or account fields isn't allowed for agents")

// CheckTypingTarget refuses typing into a sensitive field.
func CheckTypingTarget(f FieldInfo) error {
	if strings.EqualFold(f.Type, "password") {
		return ErrSensitiveField
	}
	ac := strings.ToLower(strings.TrimSpace(f.Autocomplete))
	for _, tok := range strings.Fields(ac) {
		if sensitiveAutocomplete[tok] || strings.HasPrefix(tok, "cc-") {
			return ErrSensitiveField
		}
	}
	hay := strings.ToLower(strings.Join([]string{f.Type, f.Name, f.ID, f.Autocomplete, f.Label}, " "))
	for _, sub := range sensitiveSubstrings {
		if strings.Contains(hay, sub) {
			return ErrSensitiveField
		}
	}
	words := strings.FieldsFunc(hay, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
	for _, w := range words {
		if sensitiveWords[w] {
			return ErrSensitiveField
		}
	}
	return nil
}
