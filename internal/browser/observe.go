package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// Observation (doc 37 §5): read-only CDP queries. Nothing here clicks,
// types, navigates, stores or submits; the accessibility tree, box models
// and node descriptions come from the browser, not from page JavaScript, and
// the one page evaluation (visible text) runs with throwOnSideEffect. Field
// values are never read: an element is described by its role, name, tag and
// type only.

// Limits.
const (
	maxElements      = 300
	maxSnapshotText  = 32 << 10
	maxElementName   = 200
	snapshotShotSize = 200 << 10
)

// Element is an interactive element on the page. Ref targets it in actions.
type Element struct {
	Ref    string `json:"ref"`
	Role   string `json:"role"`
	Name   string `json:"name"`
	Tag    string `json:"tag"`
	Type   string `json:"type,omitempty"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	W      int    `json:"w"`
	H      int    `json:"h"`
	InView bool   `json:"in_view"`
	Href   string `json:"href,omitempty"`
}

// Snapshot is a read-only view of the session's page.
type Snapshot struct {
	SessionID  string    `json:"browser_session"`
	URL        string    `json:"url"`
	Origin     string    `json:"origin"`
	Title      string    `json:"title"`
	Text       string    `json:"text"`
	Truncated  bool      `json:"truncated"`
	Elements   []Element `json:"elements"`
	Pointer    [2]int    `json:"pointer"`
	Screenshot []byte    `json:"-"` // with the agent's cursor drawn
}

var interactiveRoles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "combobox": true, "checkbox": true, "radio": true,
	"menuitem": true, "menuitemcheckbox": true, "menuitemradio": true, "tab": true, "switch": true, "option": true,
	"listbox": true, "slider": true, "spinbutton": true,
}

func axString(v *accessibility.Value) string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(v.Value), `"`)
}

func clip(s string, n int) string {
	// Page-controlled text: no invisible or bidirectional format characters
	// (they can make an approval read differently from what it is; BR-L1).
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}

func refOf(id cdp.BackendNodeID) string { return "e" + strconv.FormatInt(int64(id), 10) }

// ParseRef returns the backend node id in ref ("e123").
func ParseRef(ref string) (cdp.BackendNodeID, error) {
	if !strings.HasPrefix(ref, "e") {
		return 0, fmt.Errorf("%w: element ref %q", ErrBadAction, ref)
	}
	n, err := strconv.ParseInt(ref[1:], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%w: element ref %q", ErrBadAction, ref)
	}
	return cdp.BackendNodeID(n), nil
}

func attrs(n *cdp.Node) map[string]string {
	m := map[string]string{}
	if n == nil {
		return m
	}
	for i := 0; i+1 < len(n.Attributes); i += 2 {
		m[strings.ToLower(n.Attributes[i])] = n.Attributes[i+1]
	}
	return m
}

// box returns the element's content box centre and size, in viewport CSS
// pixels.
func box(ctx context.Context, id cdp.BackendNodeID) (x, y, w, h int, err error) {
	r, err := chromedp.Call(ctx, dom.GetBoxModel, dom.GetBoxModelParams{BackendNodeID: id})
	if err != nil || r.Model == nil || len(r.Model.Border) < 8 {
		return 0, 0, 0, 0, errors.New("browser: the element has no box (hidden or gone)")
	}
	q := r.Model.Border
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for i := 0; i+1 < len(q); i += 2 {
		minX, maxX = math.Min(minX, q[i]), math.Max(maxX, q[i])
		minY, maxY = math.Min(minY, q[i+1]), math.Max(maxY, q[i+1])
	}
	return int((minX + maxX) / 2), int((minY + maxY) / 2), int(maxX - minX), int(maxY - minY), nil
}

// describe returns the DOM node (tag and attributes; never its value).
func describe(ctx context.Context, id cdp.BackendNodeID) (*cdp.Node, error) {
	r, err := chromedp.Call(ctx, dom.DescribeNode, dom.DescribeNodeParams{BackendNodeID: id})
	if err != nil || r.Node == nil {
		return nil, errors.New("browser: the element is gone")
	}
	return r.Node, nil
}

// axOf returns the element's accessible role and name (computed by the
// browser: labels, aria-label, alt, content).
func axOf(ctx context.Context, id cdp.BackendNodeID) (role, name string) {
	f := false
	r, err := chromedp.Call(ctx, accessibility.GetPartialAXTree, accessibility.GetPartialAXTreeParams{BackendNodeID: id, FetchRelatives: &f})
	if err != nil {
		return "", ""
	}
	for _, n := range r.Nodes {
		if n.BackendDOMNodeID == id {
			return axString(n.Role), axString(n.Name)
		}
	}
	if len(r.Nodes) > 0 {
		return axString(r.Nodes[0].Role), axString(r.Nodes[0].Name)
	}
	return "", ""
}

func (s *Session) opCtx(ctx context.Context) (context.Context, context.CancelFunc, error) {
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	switch st {
	case StateCrashed:
		return nil, nil, ErrSessionCrashed
	case StateClosed:
		return nil, nil, ErrSessionClosed
	}
	if s.mgr.Halted != nil && s.mgr.Halted() {
		return nil, nil, ErrStopped
	}
	c, cancel := context.WithTimeout(s.ctx, ActionTimeout)
	if ctx != nil {
		stop := context.AfterFunc(ctx, cancel) // the run's cancellation reaches the browser call
		return c, func() { stop(); cancel() }, nil
	}
	return c, cancel, nil
}

// screenshot returns a JPEG of the viewport within the size limit.
func screenshot(ctx context.Context) []byte {
	for _, q := range []int64{55, 35, 20} {
		r, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: &q})
		if err == nil && len(r.Data) <= snapshotShotSize {
			return r.Data
		}
	}
	return nil
}

// Snapshot observes the page: URL, title, visible text, interactive elements
// (accessibility tree) and a screenshot with the agent's cursor.
func (s *Session) Snapshot(ctx context.Context) (Snapshot, error) {
	c, cancel, err := s.opCtx(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	defer cancel()
	sn := Snapshot{SessionID: s.ID}
	sn.URL, _ = chromedp.Run(c, chromedp.Location())
	sn.Title, _ = chromedp.Run(c, chromedp.Title())
	sn.Origin = OriginOf(sn.URL)
	t := true
	if r, err := chromedp.Call(c, runtime.Evaluate, runtime.EvaluateParams{Expression: `document.body ? document.body.innerText : ""`,
		ReturnByValue: &t, ThrowOnSideEffect: &t}); err == nil && r.Result != nil && r.ExceptionDetails == nil {
		var txt string
		_ = json.Unmarshal(r.Result.Value, &txt)
		txt = strings.ToValidUTF8(txt, "")
		if len(txt) > maxSnapshotText {
			txt, sn.Truncated = txt[:maxSnapshotText]+"…", true
		}
		sn.Text = txt
	}
	tree, err := chromedp.Call(c, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{})
	if err == nil {
		for _, n := range tree.Nodes {
			if len(sn.Elements) >= maxElements {
				sn.Truncated = true
				break
			}
			role := axString(n.Role)
			if n.Ignored || !interactiveRoles[role] || n.BackendDOMNodeID == 0 {
				continue
			}
			x, y, w, h, berr := box(c, n.BackendDOMNodeID)
			if berr != nil || w <= 0 || h <= 0 {
				continue // hidden: not offered as a target
			}
			el := Element{Ref: refOf(n.BackendDOMNodeID), Role: role, Name: clip(axString(n.Name), maxElementName), X: x, Y: y, W: w, H: h,
				InView: x >= 0 && y >= 0 && x < ViewportW && y < ViewportH}
			if dn, derr := describe(c, n.BackendDOMNodeID); derr == nil {
				a := attrs(dn)
				el.Tag, el.Type = strings.ToLower(dn.LocalName), strings.ToLower(a["type"])
				if href := a["href"]; href != "" && el.Tag == "a" {
					el.Href = clip(href, 300)
				}
			}
			sn.Elements = append(sn.Elements, el)
		}
	}
	sort.SliceStable(sn.Elements, func(i, j int) bool {
		if sn.Elements[i].Y != sn.Elements[j].Y {
			return sn.Elements[i].Y < sn.Elements[j].Y
		}
		return sn.Elements[i].X < sn.Elements[j].X
	})
	s.mu.Lock()
	s.url, s.title = sn.URL, sn.Title
	sn.Pointer = s.pointer
	s.mu.Unlock()
	if shot := screenshot(c); shot != nil {
		if drawn, derr := DrawCursor(shot, sn.Pointer[0], sn.Pointer[1], MarkPointer); derr == nil {
			sn.Screenshot = drawn
		}
	}
	s.mgr.record(s, HistoryEntry{Kind: "snapshot", Status: "observed", Origin: sn.Origin, Detail: fmt.Sprintf("%d elements", len(sn.Elements))})
	return sn, nil
}

// Inspect describes one element (read-only): role, name, tag, type, box,
// and the safe attributes (never value, never data the page stores).
func (s *Session) Inspect(ctx context.Context, ref string) (Element, map[string]string, error) {
	id, err := ParseRef(ref)
	if err != nil {
		return Element{}, nil, err
	}
	c, cancel, err := s.opCtx(ctx)
	if err != nil {
		return Element{}, nil, err
	}
	defer cancel()
	dn, err := describe(c, id)
	if err != nil {
		return Element{}, nil, err
	}
	el := Element{Ref: ref, Tag: strings.ToLower(dn.LocalName)}
	el.Role, el.Name = axOf(c, id)
	el.Name = clip(el.Name, maxElementName)
	el.X, el.Y, el.W, el.H, _ = box(c, id)
	el.InView = el.X >= 0 && el.Y >= 0 && el.X < ViewportW && el.Y < ViewportH
	a := attrs(dn)
	el.Type = strings.ToLower(a["type"])
	safe := map[string]string{}
	for _, k := range []string{"type", "name", "id", "autocomplete", "aria-label", "placeholder", "href", "action", "method", "role", "disabled", "readonly", "inputmode"} {
		if v, ok := a[k]; ok {
			safe[k] = clip(v, 300)
		}
	}
	s.mgr.record(s, HistoryEntry{Kind: "inspect", Status: "observed", Detail: ref})
	return el, safe, nil
}

// View is what the dashboard shows of a session: the page and the agent's
// cursor, read-only. It is the person looking, not the agent: it doesn't
// feed any run and doesn't change the page.
func (s *Session) View(ctx context.Context) (url, title string, jpg []byte, err error) {
	c, cancel, err := s.opCtx(ctx)
	if err != nil {
		return "", "", nil, err
	}
	defer cancel()
	url, _ = chromedp.Run(c, chromedp.Location())
	title, _ = chromedp.Run(c, chromedp.Title())
	s.mu.Lock()
	ptr := s.pointer
	s.mu.Unlock()
	if shot := screenshot(c); shot != nil {
		if img, derr := DrawCursor(shot, ptr[0], ptr[1], MarkPointer); derr == nil {
			jpg = img
		}
	}
	return url, title, jpg, nil
}
