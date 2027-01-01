package browser

import (
	"errors"
	"regexp"
	"strings"
)

// The browser security policy (doc 37 §3, §6): deterministic rules that
// classify what an action would do. The model proposes; this code decides
// whether an action is an interaction (approval) or consequential (explicit
// human approval, never auto-approved, never skipped by an autonomy level),
// and refuses what agents may never do.

// Class is an action's governance class.
type Class string

// Classes.
const (
	ClassObservation   Class = "observation"   // no approval
	ClassInteraction   Class = "interaction"   // approval
	ClassConsequential Class = "consequential" // explicit human approval
)

// Refusals.
var (
	ErrUploadRefused     = errors.New("browser: file uploads aren't allowed for agents")
	ErrUnclassifiedField = errors.New("browser: this field can't be classified as safe for an agent to type into; please type it yourself")
	ErrAuthContext       = errors.New("browser: this page asks for a password; agents don't type into sign-in or sign-up forms, please do it yourself")
	ErrCrossFrame        = errors.New("browser: the field is inside an embedded frame; agents don't type there")
)

// consequentialWords mark a control whose activation sends, buys, publishes,
// deletes, signs in or changes an account.
var consequentialRE = regexp.MustCompile(`(?i)\b(submit|send|post|publish|buy|purchase|order|pay|payment|checkout|check out|place order|donate|subscribe|unsubscribe|confirm|delete|remove|destroy|erase|cancel (my )?(account|subscription|order)|transfer|withdraw|deposit|sign ?in|log ?in|sign ?up|register|create account|sign ?out|log ?out|upload|download|install|authorize|allow|grant|accept|agree|save changes|update (password|email|account)|change (password|email)|reset password|enable|disable|share|invite|book|reserve|apply)\b`)

// Target is what an action points at, as resolved from the page.
type Target struct {
	Ref           string `json:"ref,omitempty"`
	ByCoordinates bool   `json:"by_coordinates"`
	X             int    `json:"x"`
	Y             int    `json:"y"`
	Role          string `json:"role,omitempty"`
	Name          string `json:"name,omitempty"`
	Tag           string `json:"tag,omitempty"`
	Type          string `json:"type,omitempty"`
	Href          string `json:"href,omitempty"`
	Autocomplete  string `json:"autocomplete,omitempty"`
	FieldName     string `json:"field_name,omitempty"`
	FieldID       string `json:"field_id,omitempty"`
	Placeholder   string `json:"placeholder,omitempty"`
	ContentEdit   bool   `json:"contenteditable,omitempty"`
	ButtonType    string `json:"button_type,omitempty"`
	// From the isolated-world descriptor (atomic.go): facts the page's own
	// scripts can't fake.
	Submitter  bool   `json:"submitter,omitempty"` // activating it submits a form
	InForm     bool   `json:"in_form,omitempty"`
	Shadow     bool   `json:"in_shadow_dom,omitempty"`
	Frame      bool   `json:"in_frame,omitempty"`
	Hidden     bool   `json:"hidden,omitempty"`
	Labels     string `json:"labels,omitempty"`
	Aria       string `json:"aria_label,omitempty"`
	FormMethod string `json:"form_method,omitempty"`
	FormAction string `json:"form_action,omitempty"`
}

// Classify returns the governance class of a on target t, why, and the
// origin a link would navigate to ("" if none).
func Classify(a Action, t Target, pageOrigin string) (Class, string, string) {
	switch a.Kind {
	case KindClick:
		if t.Submitter || (t.Tag == "input" && (t.Type == "submit" || t.Type == "image")) {
			return ClassConsequential, "submits a form", ""
		}
		if t.Tag == "button" && t.ButtonType != "button" && t.ButtonType != "reset" {
			// A <button> submits its form unless it says type="button".
			return ClassConsequential, "may submit a form (a button without type=\"button\")", ""
		}
		if consequentialRE.MatchString(t.Name) {
			return ClassConsequential, "the control is labelled \"" + clip(t.Name, 60) + "\"", linkOrigin(t, pageOrigin)
		}
		if o := linkOrigin(t, pageOrigin); o != "" && o != pageOrigin {
			return ClassInteraction, "opens a page on another origin (" + o + ")", o
		}
		return ClassInteraction, "clicks a page control", linkOrigin(t, pageOrigin)
	case KindKey:
		// Classified by the key's effect on the focused element (read in an
		// isolated world; BR-M1). Enter and Space activate controls and
		// submit forms; anything that might do so is consequential.
		activator := t.Submitter || t.Tag == "button" || t.Tag == "a" || t.Tag == "summary" || t.Tag == "select" ||
			(t.Tag == "input" && (t.Type == "submit" || t.Type == "image" || t.Type == "button" || t.Type == "reset")) ||
			t.Role == "button" || t.Role == "link" || t.Role == "menuitem" || t.Role == "option" || t.Role == "tab"
		switch a.Key {
		case "Enter":
			if activator || t.InForm || (t.Tag == "input" && t.Type != "") || t.ContentEdit {
				return ClassConsequential, "Enter here can submit a form, activate a control or send a message", ""
			}
		case "Space":
			if activator {
				return ClassConsequential, "Space activates this control", ""
			}
		}
		return ClassInteraction, "presses a key on the page", ""
	case KindSelect:
		if consequentialRE.MatchString(t.Name) {
			return ClassConsequential, "the list is labelled \"" + clip(t.Name, 60) + "\"", ""
		}
		return ClassInteraction, "changes a choice on the page", ""
	case KindType:
		return ClassInteraction, "the page's scripts can send what is typed", ""
	}
	return ClassInteraction, "changes what the page shows", ""
}

func linkOrigin(t Target, pageOrigin string) string {
	if t.Href == "" || pageOrigin == "" {
		return ""
	}
	h := strings.TrimSpace(t.Href)
	if strings.HasPrefix(h, "#") || strings.HasPrefix(strings.ToLower(h), "javascript:") {
		return ""
	}
	if o := OriginOf(h); o != "" {
		return o
	}
	return pageOrigin // relative link
}

// safeTextTypes are the input types an agent may type into.
var safeTextTypes = map[string]bool{"": true, "text": true, "search": true, "email": true, "url": true, "tel": true, "number": true}

var labelSensitiveRE = regexp.MustCompile(`(?i)(password|passcode|pass phrase|passphrase|\bpin\b|one[- ]time|verification code|security code|\botp\b|\b2fa\b|authenticator|\bcvv\b|\bcvc\b|card number|credit card|debit card|expiry|expiration|\biban\b|account number|routing number|sort code|\bssn\b|social security|national id|passport number|tax id|secret|api key|token)`)

// CheckField decides whether an agent may type into target t on a page
// that hasPassword (any password field: a sign-in or sign-up context). It
// refuses sensitive fields by type, autocomplete, label, name, id and
// placeholder (CheckTypingTarget), any field in a password page, fields in
// embedded frames, and anything it can't classify as an ordinary text
// field.
func CheckField(t Target, hasPassword, inFrame bool) error {
	if inFrame || t.Frame {
		return ErrCrossFrame
	}
	// Shadow DOM, hidden and custom controls: identity and purpose can't be
	// established; the person types there (BR-H2).
	if t.Shadow || t.Hidden {
		return ErrUnclassifiedField
	}
	if t.Tag == "input" && t.Type == "file" {
		return ErrUploadRefused
	}
	if err := CheckTypingTarget(FieldInfo{Tag: t.Tag, Type: t.Type, Name: t.FieldName, ID: t.FieldID, Autocomplete: t.Autocomplete,
		Label: t.Name + " " + t.Placeholder + " " + t.Labels + " " + t.Aria}); err != nil {
		return err
	}
	if labelSensitiveRE.MatchString(t.Name + " " + t.Placeholder + " " + t.FieldName + " " + t.FieldID + " " + t.Labels + " " + t.Aria) {
		return ErrSensitiveField
	}
	if hasPassword {
		return ErrAuthContext
	}
	switch {
	case t.Tag == "input" && safeTextTypes[t.Type]:
	case t.Tag == "textarea":
	case t.ContentEdit:
	default:
		return ErrUnclassifiedField
	}
	switch t.Role {
	case "textbox", "searchbox", "combobox", "spinbutton":
	default:
		return ErrUnclassifiedField
	}
	return nil
}
