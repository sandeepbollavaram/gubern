package agentevents

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// Owner decision 2026-11-17 (doc 38 §13.14): the run event log keeps what
// happened, not what the agent saw. Live viewers (the dashboard and the
// phone, while a run is on screen) receive every event whole; the stored
// copy, which replays later and outlives the run, keeps the action, its
// origin, time and outcome, the approval and who decided it, and for each
// piece of observed content only its size and (when long enough) a hash:
//
//   - tool output and check output (command output, file and page text,
//     snapshots, extracted text and DOM content);
//   - screenshots;
//   - browser page titles and blocked-request notes;
//   - the live terminal (a tool_output chunk is stored as its size only, so
//     sequence numbers stay contiguous for clients that resume a stream);
//   - approval cards that show typed values or page content (the browser):
//     the record keeps the card's record description, never its text.
//
// The agent's own words (its reply, its plan) and the actions it proposed
// (tool, parameters with typed values already withheld, commands and diffs
// it asked approval for) are kept: they are what it did, not what it saw.

// ForStorage returns the form of ev that may be stored, and false when ev
// isn't stored at all (no event type is dropped today: the SSE contract
// numbers every event, and a resumed stream must see no gaps).
func ForStorage(ev Event) (Event, bool) {
	out := ev
	out.Withheld = append([]Withheld(nil), ev.Withheld...)
	withhold := func(field string, v *string, hash bool) {
		if *v == "" {
			return
		}
		w := Withheld{Field: field, Bytes: len(*v)}
		if hash && len(*v) >= MinHashed {
			sum := sha256.Sum256([]byte(*v))
			w.SHA256 = hex.EncodeToString(sum[:])
		}
		out.Withheld = append(out.Withheld, w)
		*v = ""
	}
	// No hash for browser and connector output: it is a predictable template
	// around page-controlled text, so a short typed value echoed in it could
	// be recovered from the hash (doc 38 §13.15 N5).
	withhold("output", &out.Output, !ObservingTool(ev.Tool))
	withhold("image", &out.Image, true)
	switch ev.Type {
	case BrowserStep:
		withhold("text", &out.Text, false) // a title can echo a short typed value
	case ToolOutput:
		withhold("text", &out.Text, false) // a chunk's hash proves nothing useful
	}
	if ev.Approval != nil {
		a := *ev.Approval
		if a.RecordDescription != "" || ObservingTool(a.Tool) {
			desc := a.RecordDescription
			if desc == "" {
				desc = a.Tool + " (details withheld from the record)"
			}
			// No hash: the card can hold a short typed value.
			d := a.Description
			withhold("approval.description", &d, false)
			withhold("approval.command", &a.Command, false)
			withhold("approval.preview", &a.Preview, false)
			a.Description = desc
		}
		out.Approval = &a
	}
	if len(out.Withheld) == 0 {
		out.Withheld = nil
	}
	return out, true
}

// BrowserTool reports a browser tool: its cards and steps show page content
// and typed values.
func BrowserTool(name string) bool {
	return name == "browse" || strings.HasPrefix(name, "browser_")
}

// ObservingTool reports a tool whose cards can show typed values or content
// the agent observed: the browser's, and connector (MCP) tools, which may
// drive a browser or return third-party content (doc 38 §13.15, N7).
func ObservingTool(name string) bool {
	return BrowserTool(name) || strings.HasPrefix(name, "mcp_")
}

// legacyLabel is a control's label quoted in a step reason by versions
// before doc 38 §13.14.
var legacyLabel = regexp.MustCompile(`labelled ".*`)

// ScrubLegacyStep rewrites a browser_step stored by a version before
// §13.13/§13.14 (doc 38 §13.15 N6): its URL keeps the origin and a hash of
// the path, its reason no quoted label, and an origin it names other than
// the page's only a hash. Steps written by this version already have that
// form and come back unchanged.
func ScrubLegacyStep(ev Event) Event {
	if ev.Type != BrowserStep {
		return ev
	}
	legacy := false
	fixURL := func(u string) string {
		if u == "" || strings.Contains(u, "/…#") {
			return u
		}
		i := strings.Index(u, "://")
		if i < 0 {
			return u
		}
		j := strings.IndexByte(u[i+3:], '/')
		if j < 0 {
			return u
		}
		origin, rest := u[:i+3+j], u[i+3+j:]
		if rest == "/" {
			return u
		}
		legacy = true
		sum := sha256.Sum256([]byte(rest))
		return origin + "/…#" + hex.EncodeToString(sum[:4])
	}
	ev.Label = fixURL(ev.Label)
	if ev.Browser != nil {
		b := *ev.Browser
		b.URL = fixURL(b.URL)
		if legacyLabel.MatchString(b.Detail) {
			legacy = true
			b.Detail = legacyLabel.ReplaceAllString(b.Detail, "labelled by the page (label withheld)")
		}
		if legacy && b.NewOrigin != "" && b.NewOrigin != b.Origin && !strings.HasPrefix(b.NewOrigin, "an unapproved origin #") {
			sum := sha256.Sum256([]byte(b.NewOrigin))
			b.NewOrigin = "an unapproved origin #" + hex.EncodeToString(sum[:4])
		}
		ev.Browser = &b
	}
	return ev
}

// RecordURL is a URL as records keep it: the origin and a short hash of the
// path and query (a page or a model can put typed values there). Same form
// as the browser's step records.
func RecordURL(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		u = u[:i]
	}
	i := strings.Index(u, "://")
	if i < 0 {
		return "[url withheld]"
	}
	j := strings.IndexByte(u[i+3:], '/')
	if j < 0 {
		return u + "/"
	}
	origin, rest := u[:i+3+j], u[i+3+j:]
	if rest == "/" {
		return origin + "/"
	}
	sum := sha256.Sum256([]byte(rest))
	return origin + "/…#" + hex.EncodeToString(sum[:4])
}
