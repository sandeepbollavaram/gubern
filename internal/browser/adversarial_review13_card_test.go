package browser

// Re-review 13 (independent, fresh context). Policy 5: a person approves
// only what they can see; nothing is ever silently cut. buildRequest still
// clips page-controlled text with clipShown (doc 38 §13.15 N3), which keeps
// the START of a string and says how many characters were left out. For an
// origin, the start is the least informative part: the registrable domain
// (who actually receives the navigation) is at the end. A link's host is
// page-controlled and may be up to 253 characters.
//
// No Chrome needed: buildRequest is the real card builder and Prepared is
// what PrepareAction would hand it for a link to that host.

import (
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// rr13LongHost is a valid DNS name (labels <= 63, total <= 253) that starts
// like the bank's and ends in the attacker's domain.
func rr13LongHost() string {
	return "login.bank.test." + strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 50) + ".evil.example"
}

func TestRR13_NewOriginClipHidesRegistrableDomain(t *testing.T) {
	host := rr13LongHost()
	if len(host) > 253 {
		t.Fatalf("control: host %d > 253", len(host))
	}
	origin := "https://" + host
	a, err := ParseAction(KindClick, map[string]any{"x": 200, "y": 150})
	if err != nil {
		t.Fatalf("control: %v", err)
	}
	p := Prepared{ActionID: "ba_1", Action: a, Class: ClassInteraction, Why: "opens a page on another origin (" + origin + ")", // Classify's reason for a link
		PageURL: "https://shop.test/help", PageOrigin: "https://shop.test", NewOrigin: origin, Transmits: true,
		Target: Target{Ref: "e3", Role: "link", Name: "Sign in to your bank", Tag: "a", Href: origin + "/"}}
	req := buildRequest("browser_click", map[string]any{"browser_session": "b1", "ref": "e3"}, p, BoundFrom(p), "b1", Binding{})
	if n := len(req.Description) + len(req.Command) + len(req.Preview); n > approvals.MaxCardBytes {
		t.Fatalf("control: the card (%d bytes) would be refused, which is the property", n)
	}
	var newOriginLine string
	for _, l := range strings.Split(req.Preview, "\n") {
		if strings.HasPrefix(l, "NEW ORIGIN: ") {
			newOriginLine = l
		}
	}
	if newOriginLine == "" {
		t.Fatalf("control: no NEW ORIGIN line in %q", req.Preview)
	}
	card := req.Description + "\n" + req.Preview
	if !strings.Contains(card, "evil.example") {
		t.Errorf("FINDING: the browser_click card grants navigation to %q (approving \"allows navigation there for this session\"), "+
			"but neither the one-line description nor the NEW ORIGIN line shows its registrable domain: clipShown keeps the first "+
			"200 (line) / 120 (description) characters. Shown: %q; description: %q", origin, newOriginLine, req.Description)
	}
}

// The Target line is clipped at 300 characters, and the warning that the
// target was chosen BY COORDINATES (and its ref) comes after the
// page-controlled name, which %q expands (a quote becomes \", a control
// character \x01). A 200-character name pushes the warning off the card.
func TestRR13_TargetClipDropsCoordinatesWarning(t *testing.T) {
	a, err := ParseAction(KindClick, map[string]any{"x": 400, "y": 300})
	if err != nil {
		t.Fatalf("control: %v", err)
	}
	p := Prepared{ActionID: "ba_2", Action: a, Class: ClassInteraction, Why: "clicks a point",
		PageURL: "https://shop.test/", PageOrigin: "https://shop.test",
		Target: Target{ByCoordinates: true, X: 400, Y: 300, Role: "button", Name: strings.Repeat(`"`, 200), Tag: "button"}}
	req := buildRequest("browser_click", map[string]any{"browser_session": "b1", "x": 400, "y": 300}, p, BoundFrom(p), "b1", Binding{})
	if !strings.Contains(req.Preview, "BY COORDINATES") {
		var target string
		for _, l := range strings.Split(req.Preview, "\n") {
			if strings.HasPrefix(l, "Target: ") {
				target = l
			}
		}
		t.Errorf("FINDING (Low): a page-controlled element name pushes \"chosen BY COORDINATES (400, 300)\" off the Target line "+
			"(clipShown 300 after %%q doubles the name): %q", target[max(0, len(target)-80):])
	}
}

// browser_open of an internationalised host: CheckURL and OriginOf keep
// the Unicode form, so the card shows a lookalike ("bаnk" with a Cyrillic
// а) where browsers show punycode (xn--…). Chrome navigates to the
// punycode host; the approved-origin set holds the Unicode string, so the
// navigation is expected to be refused (fail closed; not run here, it
// needs Chrome and DNS). Reported as Info: the card itself is misleading.
func TestRR13_OpenCardShowsHomographHost(t *testing.T) {
	raw := "https://b\u0430nk.test/login" // Cyrillic small a
	var s *Session
	p, err := s.PrepareOpen(t.Context(), raw)
	if err != nil {
		return // refused: property holds
	}
	req := buildRequest("browser_open", map[string]any{"url": raw}, p, BoundFrom(p), "new", Binding{})
	if strings.Contains(req.Description+req.Preview, "b\u0430nk.test") && !strings.Contains(req.Description+req.Preview, "xn--") {
		t.Logf("NOTE (Info): the browser_open card shows the host as %q (Cyrillic а), visually identical to bank.test; "+
			"no punycode or mixed-script warning. NEW ORIGIN recorded as %q", "b\u0430nk.test", p.NewOrigin)
	}
}
