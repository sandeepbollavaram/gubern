package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// The action planner, preview and executor (doc 37 §5). Prepare resolves an
// action's target on the live page, describes it in an isolated world,
// classifies it, and draws the preview; nothing on the page changes. Execute
// runs a prepared action once, after approval, and only if the page and the
// element are still what was shown (atomic.go: element actions verify and
// act in one uninterruptible step). Otherwise it refuses as stale and a fresh
// preview (and approval) is needed.

// Errors.
var (
	ErrStale           = errors.New("browser: the page or the target changed since the preview; take a new snapshot and ask again")
	ErrAlreadyExecuted = errors.New("browser: this approved action already ran")
	ErrNoPreview       = errors.New("browser: no preview binding; an action runs only as it was previewed and approved")
	ErrBadURL          = errors.New("browser: only http(s) web addresses without credentials can be opened")
	ErrNoOption        = errors.New("browser: the list has no such option")
	// ErrAmbiguousOption: the value names one option and the text another.
	ErrAmbiguousOption = errors.New("browser: that value and text name different options in the list; ask for the option by its exact visible text")
	// ErrNavigationBlocked: the page (or a redirect) went to an origin no
	// approval covers.
	ErrNavigationBlocked = errors.New("browser: the navigation reached an origin that wasn't approved (a redirect or link to another site); it was blocked")
	// ErrButtonUnsupported: right and middle clicks can't be verified
	// atomically, so they aren't offered.
	ErrButtonUnsupported = errors.New("browser: only left clicks are supported (right and middle clicks can't be verified exactly)")
)

// Prepared is an action ready for approval: what will happen, where, and
// the binding that Execute checks.
type Prepared struct {
	ActionID    string `json:"action_id"`
	Action      Action `json:"action"`
	Target      Target `json:"target"`
	Class       Class  `json:"class"`
	Why         string `json:"why"`
	PageURL     string `json:"page_url"`
	PageOrigin  string `json:"page_origin"`
	PageTitle   string `json:"page_title"`
	NewOrigin   string `json:"new_origin,omitempty"` // an origin this action may reach that isn't approved yet
	Transmits   bool   `json:"may_transmit"`
	Fingerprint string `json:"fingerprint"`
	// DOMFP is the element's isolated-world descriptor at preview time; the
	// atomic action compares it at the instant of the effect.
	DOMFP string `json:"dom_fp,omitempty"`
	// Post is the one form submission ("POST <url>") a consequential action
	// may send: its method and resolved destination, shown in the approval.
	// Empty: no POST is allowed for this action.
	Post string `json:"post,omitempty"`
	// Option is the select option bound at preview (index, value, text).
	Option  string `json:"option,omitempty"`
	Preview []byte `json:"-"`
}

// stripFragment drops a URL's #fragment (requests never carry it).
func stripFragment(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i]
	}
	return u
}

func fingerprint(t Target, pageURL string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("v1|%s|%s|%s|%s|%s|%s|%d|%d|%s", t.Ref, t.Role, t.Name, t.Tag, t.Type, t.Href,
		t.X/6, t.Y/6, pageURL)))
	return hex.EncodeToString(sum[:16])
}

// elementAction reports whether a acts on an element (and so runs atomic).
func elementAction(k Kind) bool {
	return k == KindClick || k == KindType || k == KindSelect || k == KindMove || k == KindKey
}

// resolve finds what a would act on: the ref, the element at a's point, or
// the focused element (read in an isolated world).
func (s *Session) resolve(c context.Context, a Action, ref string) (Target, string, error) {
	var id cdp.BackendNodeID
	t := Target{Ref: ref}
	switch {
	case ref != "":
		var err error
		if id, err = ParseRef(ref); err != nil {
			return t, "", err
		}
	case a.Kind == KindClick || a.Kind == KindMove || a.Kind == KindSelect:
		r, err := chromedp.Call(c, dom.GetNodeForLocation, dom.GetNodeForLocationParams{X: int64(a.X), Y: int64(a.Y)})
		if err != nil || r.BackendNodeID == 0 {
			return t, "", fmt.Errorf("%w: nothing at (%d, %d)", ErrBadAction, a.X, a.Y)
		}
		// Chosen by position, but bound to that element from here on.
		id, t.ByCoordinates, t.X, t.Y = r.BackendNodeID, true, a.X, a.Y
		t.Ref = refOf(id)
	case a.Kind == KindType || a.Kind == KindKey:
		fid, err := focusedNode(c)
		if err != nil {
			if a.Kind == KindType {
				return t, "", ErrUnclassifiedField
			}
			return t, "", err
		}
		id = fid
		t.Ref = refOf(id)
	default:
		s.mu.Lock()
		t.X, t.Y = s.pointer[0], s.pointer[1]
		s.mu.Unlock()
		return t, "", nil
	}
	dn, err := describe(c, id)
	if err != nil {
		return t, "", ErrStale
	}
	a2 := attrs(dn)
	t.Tag = strings.ToLower(dn.LocalName)
	t.Type, t.Autocomplete, t.FieldName, t.FieldID = strings.ToLower(a2["type"]), a2["autocomplete"], a2["name"], a2["id"]
	t.Placeholder = clip(a2["placeholder"], 120)
	if t.Tag == "button" {
		t.ButtonType = strings.ToLower(a2["type"])
		if t.ButtonType == "" {
			t.ButtonType = "submit"
		}
	}
	if t.Tag == "a" {
		t.Href = clip(a2["href"], 500)
	}
	t.Role, t.Name = axOf(c, id)
	t.Name = clip(t.Name, maxElementName)
	raw, d, err := describeNode(c, id)
	if err != nil {
		return t, "", err
	}
	t.Submitter, t.InForm, t.Shadow, t.Frame, t.Hidden, t.ContentEdit = d.Submitter, d.InForm, d.Shadow, d.Frame, d.Hidden, d.Editable
	// A click is classified by what it activates (an ancestor button or
	// link, a label's control), with URLs resolved by the browser.
	if d.Href != "" {
		t.Href = clip(d.Href, 500)
	}
	if d.ActTag == "button" && t.Tag != "button" {
		t.Tag, t.ButtonType = "button", d.ActType
		if t.ButtonType == "" {
			t.ButtonType = "submit"
		}
	}
	t.Labels, t.Aria = clip(d.Labels, 200), clip(d.Aria, 200)
	t.FormMethod, t.FormAction = d.FormMethod, clip(d.FormAction, 300)
	if !t.ByCoordinates {
		x, y, w, h, berr := box(c, id)
		if berr == nil && w > 0 && h > 0 {
			t.X, t.Y = x, y
		} else if a.Kind != KindKey {
			return t, raw, fmt.Errorf("%w: the element isn't visible", ErrStale)
		}
	}
	return t, raw, nil
}

func hasAttr(n *cdp.Node, name string) bool {
	for i := 0; i < len(n.Attributes); i += 2 {
		if strings.EqualFold(n.Attributes[i], name) {
			return true
		}
	}
	return false
}

// pageHasPassword reports whether the page has a password field anywhere:
// the whole tree, shadow roots (closed ones too) and frames included (a
// sign-in or sign-up context; doc 38 BR-L2).
func pageHasPassword(c context.Context) bool {
	depth, pierce := int64(-1), true
	doc, err := chromedp.Call(c, dom.GetDocument, dom.GetDocumentParams{Depth: &depth, Pierce: &pierce})
	if err != nil || doc.Root == nil {
		return true // can't tell: treat as sensitive
	}
	var walk func(n *cdp.Node) bool
	walk = func(n *cdp.Node) bool {
		if n == nil {
			return false
		}
		if strings.EqualFold(n.LocalName, "input") && strings.EqualFold(attrs(n)["type"], "password") {
			return true
		}
		for _, ch := range n.Children {
			if walk(ch) {
				return true
			}
		}
		for _, sr := range n.ShadowRoots {
			if walk(sr) {
				return true
			}
		}
		return walk(n.ContentDocument)
	}
	return walk(doc.Root)
}

// Prepare resolves and classifies a (targeting ref, or a's coordinates, or
// the focused element), checks the policy, and draws the preview. The page
// isn't changed.
func (s *Session) Prepare(ctx context.Context, a Action, ref string) (Prepared, error) {
	if a.Kind == KindClick && a.Button != "" && a.Button != "left" {
		return Prepared{}, ErrButtonUnsupported
	}
	c, cancel, err := s.opCtx(ctx)
	if err != nil {
		return Prepared{}, err
	}
	defer cancel()
	p := Prepared{ActionID: "ba_" + randomID(12), Action: a}
	p.PageURL, _ = chromedp.Run(c, chromedp.Location())
	p.PageTitle, _ = chromedp.Run(c, chromedp.Title())
	p.PageOrigin = OriginOf(p.PageURL)
	t, raw, err := s.resolve(c, a, ref)
	if err != nil {
		return Prepared{}, err
	}
	p.Target, p.DOMFP = t, raw
	if a.Kind == KindClick || a.Kind == KindMove || a.Kind == KindSelect {
		p.Action.X, p.Action.Y = t.X, t.Y // the element's point, as shown
	}
	if elementAction(a.Kind) && (t.Frame || (a.Kind != KindKey && raw == "")) {
		return Prepared{}, ErrCrossFrame
	}
	if a.Kind == KindClick && t.Tag == "input" && t.Type == "file" {
		return Prepared{}, ErrUploadRefused
	}
	if a.Kind == KindType {
		if err := CheckField(t, pageHasPassword(c), t.Frame); err != nil {
			s.mgr.record(s, HistoryEntry{ActionID: p.ActionID, Kind: string(a.Kind), Status: "refused", Origin: p.PageOrigin, Detail: err.Error()})
			return Prepared{}, err
		}
	}
	if a.Kind == KindSelect {
		id, perr := ParseRef(t.Ref)
		if perr != nil {
			return Prepared{}, perr
		}
		if p.Option, err = selectOption(c, id, a.Text); err != nil {
			return Prepared{}, err
		}
	}
	var linkTo string
	p.Class, p.Why, linkTo = Classify(a, t, p.PageOrigin)
	// The one POST this action may send: a submission by this element (a
	// submitter clicked, or Enter/Space on it or in its form's field) to
	// the destination the browser resolves, shown in the approval.
	if p.Class == ClassConsequential && (t.Submitter || (a.Kind == KindKey && a.Key == "Enter" && t.InForm)) &&
		(t.FormMethod == "post") && t.FormAction != "" {
		p.Post = "POST " + stripFragment(t.FormAction)
	}
	s.mu.Lock()
	if linkTo != "" && !s.origins[linkTo] {
		p.NewOrigin = linkTo
	}
	s.mu.Unlock()
	p.Transmits = a.Kind == KindType || p.Class == ClassConsequential || p.NewOrigin != ""
	p.Fingerprint = fingerprint(t, p.PageURL)
	if shot := screenshot(c); shot != nil {
		mark := MarkPointer
		if a.Kind == KindClick {
			mark = MarkClick
		}
		if img, derr := DrawCursor(shot, t.X, t.Y, mark); derr == nil {
			p.Preview = img
		}
	}
	s.mgr.record(s, HistoryEntry{ActionID: p.ActionID, Kind: string(a.Kind), Status: "previewed", Origin: p.PageOrigin, Detail: a.SafeDescribe()})
	s.remember(p)
	return p, nil
}

// PrepareOpen prepares a navigation to raw.
func (s *Session) PrepareOpen(ctx context.Context, raw string) (Prepared, error) {
	o, err := CheckURL(raw)
	if err != nil {
		return Prepared{}, err
	}
	p := Prepared{ActionID: "ba_" + randomID(12), Action: Action{Kind: KindOpen, Text: raw}, Class: ClassInteraction, Why: "opens a web page"}
	if s != nil {
		c, cancel, err := s.opCtx(ctx)
		if err != nil {
			return Prepared{}, err
		}
		defer cancel()
		p.PageURL, _ = chromedp.Run(c, chromedp.Location())
		p.PageTitle, _ = chromedp.Run(c, chromedp.Title())
		p.PageOrigin = OriginOf(p.PageURL)
		s.mu.Lock()
		if !s.origins[o] {
			p.NewOrigin = o
		}
		ptr := s.pointer
		s.mu.Unlock()
		if shot := screenshot(c); shot != nil {
			if img, derr := DrawCursor(shot, ptr[0], ptr[1], MarkPointer); derr == nil {
				p.Preview = img
			}
		}
	} else {
		p.NewOrigin = o
	}
	if p.NewOrigin != "" {
		p.Why = "opens a page on a new origin (" + p.NewOrigin + ")"
	}
	if downloadLike(raw) {
		p.Why += "; it looks like a download (downloads are blocked)"
	}
	p.Transmits = true // a request leaves for that site
	p.Fingerprint = fingerprint(Target{Href: raw}, p.PageURL)
	s.remember(p)
	return p, nil
}

// KindOpen is navigation (the browser_open tool).
const KindOpen Kind = "open"

// CheckURL validates a navigation target and returns its origin. Only
// http(s), no credentials, no file:, data:, javascript: or custom schemes.
// Private and internal destinations are refused by the proxy for every
// connection (redirects and DNS answers included).
func CheckURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || len(raw) > 2048 {
		return "", ErrBadURL
	}
	return OriginOf(u.String()), nil
}

func downloadLike(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(path.Ext(u.Path)) {
	case ".exe", ".msi", ".zip", ".rar", ".7z", ".dmg", ".pkg", ".apk", ".bat", ".ps1", ".sh", ".iso", ".jar":
		return true
	}
	return false
}

// Bound is what an approval covers: the prepared action's identity, its
// class, and the page and element it was shown for.
type Bound struct {
	ActionID    string `json:"action_id"`
	Action      Action `json:"action"`
	Ref         string `json:"ref,omitempty"`
	PageURL     string `json:"page_url"`
	Fingerprint string `json:"fingerprint"`
	NewOrigin   string `json:"new_origin,omitempty"`
	DOMFP       string `json:"dom_fp,omitempty"`
	Class       Class  `json:"class,omitempty"`
	Post        string `json:"post,omitempty"`
	Option      string `json:"option,omitempty"`
}

// remember records p's binding for Execute.
func (s *Session) remember(p Prepared) {
	if s != nil {
		s.rememberBound(BoundFrom(p))
	}
}

// rememberBound records b as previewed on this session (bounded: an
// arbitrary old one goes when full).
func (s *Session) rememberBound(b Bound) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.prepared) >= maxHistory {
		for k := range s.prepared {
			delete(s.prepared, k)
			break
		}
	}
	s.prepared[b.ActionID] = b
}

// rememberOpen records the binding of an open that will start a new
// session (prepared before the session exists).
func (m *Manager) rememberOpen(b Bound) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.openPrepared == nil {
		m.openPrepared = map[string]Bound{}
	}
	if len(m.openPrepared) >= maxHistory {
		for k := range m.openPrepared {
			delete(m.openPrepared, k)
			break
		}
	}
	m.openPrepared[b.ActionID] = b
}

// takeOpen consumes a new-session open's binding: true only if b is
// exactly what was prepared.
func (m *Manager) takeOpen(b Bound) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	want, ok := m.openPrepared[b.ActionID]
	delete(m.openPrepared, b.ActionID)
	return ok && want == b
}

// BoundFrom is the binding of a prepared action.
func BoundFrom(p Prepared) Bound {
	return Bound{ActionID: p.ActionID, Action: p.Action, Ref: p.Target.Ref, PageURL: p.PageURL, Fingerprint: p.Fingerprint,
		NewOrigin: p.NewOrigin, DOMFP: p.DOMFP, Class: p.Class, Post: p.Post, Option: p.Option}
}

// Result is what an executed action returns.
type Result struct {
	ActionID   string `json:"action_id"`
	URL        string `json:"url"`
	Origin     string `json:"origin"`
	Title      string `json:"title"`
	Navigated  bool   `json:"navigated"`
	Screenshot []byte `json:"-"`
}

// Execute runs b once, if the page and element are still what was approved.
func (s *Session) Execute(ctx context.Context, b Bound) (Result, error) {
	if b.ActionID == "" || b.Fingerprint == "" {
		return Result{}, ErrNoPreview
	}
	if elementAction(b.Action.Kind) && (b.Ref == "" || b.DOMFP == "") {
		return Result{}, ErrNoPreview // element actions need the element's identity and descriptor
	}
	c, cancel, err := s.opCtx(ctx)
	if err != nil {
		return Result{}, err
	}
	defer cancel()
	s.mu.Lock()
	if s.executed[b.ActionID] {
		s.mu.Unlock()
		return Result{}, ErrAlreadyExecuted
	}
	want, ok := s.prepared[b.ActionID]
	s.mu.Unlock()
	if !ok || want != b {
		return Result{}, ErrNoPreview // not the binding this session previewed
	}
	cur, _ := chromedp.Run(c, chromedp.Location())
	stale := func(why string) (Result, error) {
		s.mgr.record(s, HistoryEntry{ActionID: b.ActionID, Kind: string(b.Action.Kind), Status: "stale", Origin: OriginOf(cur), Detail: why})
		return Result{}, ErrStale
	}
	if b.Action.Kind == KindOpen {
		if b.Fingerprint != fingerprint(Target{Href: b.Action.Text}, cur) {
			return stale("the page changed since the preview")
		}
	} else if cur != b.PageURL {
		return stale("the page is now " + s.recordFullURL(cur))
	}
	s.mu.Lock()
	if s.executed[b.ActionID] {
		s.mu.Unlock()
		return Result{}, ErrAlreadyExecuted
	}
	s.executed[b.ActionID] = true // once, even if it fails below
	s.mu.Unlock()
	addedOrigin := false
	if b.NewOrigin != "" {
		s.mu.Lock()
		addedOrigin = !s.origins[b.NewOrigin]
		s.mu.Unlock()
		s.addOrigin(b.NewOrigin)
	}
	// A form submission (non-GET document request) is allowed only as the
	// approved one: this action's method and destination, from the page's
	// main frame, once, and held until the action is verified and done
	// (decideNavigation).
	var g *postGrant
	if b.Class == ClassConsequential && b.Post != "" {
		m, u, _ := strings.Cut(b.Post, " ")
		g = &postGrant{method: m, url: u, done: make(chan struct{})}
	}
	s.setGrant(g)
	defer s.setGrant(nil)
	err = s.perform(c, b)
	if g != nil {
		s.mu.Lock()
		g.ok = err == nil
		s.mu.Unlock()
		close(g.done)
	}
	if err != nil {
		status := "failed"
		if errors.Is(err, ErrStale) || errors.Is(err, ErrFocusMoved) {
			status = "stale"
			if addedOrigin {
				s.removeOrigin(b.NewOrigin) // the approved action didn't happen
			}
		}
		s.mgr.record(s, HistoryEntry{ActionID: b.ActionID, Kind: string(b.Action.Kind), Status: status, Origin: OriginOf(cur), Detail: err.Error()})
		return Result{}, err
	}
	time.Sleep(navSettle)
	r := Result{ActionID: b.ActionID}
	r.URL, _ = chromedp.Run(c, chromedp.Location())
	r.Title, _ = chromedp.Run(c, chromedp.Title())
	r.Origin, r.Navigated = OriginOf(r.URL), r.URL != cur
	s.mu.Lock()
	s.url, s.title = r.URL, r.Title
	ptr := s.pointer
	s.mu.Unlock()
	if shot := screenshot(c); shot != nil {
		mark := MarkPointer
		if b.Action.Kind == KindClick {
			mark = MarkClick
		}
		if img, derr := DrawCursor(shot, ptr[0], ptr[1], mark); derr == nil {
			r.Screenshot = img
		}
	}
	s.mgr.record(s, HistoryEntry{ActionID: b.ActionID, Kind: string(b.Action.Kind), Status: "executed", Origin: r.Origin, Detail: b.Action.SafeDescribe()})
	return r, nil
}

var keyDefs = map[string]struct {
	key, code string
	vk        int64
	text      string
}{
	"Enter": {"Enter", "Enter", 13, "\r"}, "Tab": {"Tab", "Tab", 9, ""}, "Escape": {"Escape", "Escape", 27, ""},
	"Backspace": {"Backspace", "Backspace", 8, ""}, "Delete": {"Delete", "Delete", 46, ""}, "Space": {" ", "Space", 32, " "},
	"ArrowUp": {"ArrowUp", "ArrowUp", 38, ""}, "ArrowDown": {"ArrowDown", "ArrowDown", 40, ""}, "ArrowLeft": {"ArrowLeft", "ArrowLeft", 37, ""},
	"ArrowRight": {"ArrowRight", "ArrowRight", 39, ""}, "Home": {"Home", "Home", 36, ""}, "End": {"End", "End", 35, ""},
	"PageUp": {"PageUp", "PageUp", 33, ""}, "PageDown": {"PageDown", "PageDown", 34, ""},
}

func (s *Session) setPointer(x, y int) {
	s.mu.Lock()
	s.pointer = [2]int{x, y}
	s.mu.Unlock()
}

func (s *Session) move(c context.Context, x, y int) error {
	_, err := chromedp.Call(c, input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: float64(x), Y: float64(y)})
	if err == nil {
		s.setPointer(x, y)
	}
	return err
}

// verifyElement checks the element still has the approved descriptor
// (non-atomic: for hover and keys, whose effects stay within the approved
// interaction; activation and text entry use the atomic forms).
func verifyElement(c context.Context, id cdp.BackendNodeID, want string) error {
	raw, _, err := describeNode(c, id)
	if err != nil {
		return err
	}
	if raw != want {
		return ErrStale
	}
	return nil
}

func (s *Session) perform(c context.Context, b Bound) error {
	a := b.Action
	var id cdp.BackendNodeID
	if elementAction(a.Kind) {
		var err error
		if id, err = ParseRef(b.Ref); err != nil {
			return err
		}
		if x, y, w, h, berr := box(c, id); berr == nil && w > 0 && h > 0 {
			s.setPointer(x, y) // the cursor drawn in the result
		}
	}
	switch a.Kind {
	case KindOpen:
		err := chromedp.Do(c, chromedp.Navigate(a.Text))
		if err != nil && strings.Contains(err.Error(), "ERR_BLOCKED_BY_CLIENT") {
			return ErrNavigationBlocked
		}
		return err
	case KindClick:
		count := a.Count
		if count < 1 {
			count = 1
		}
		return activateAtomic(c, id, b.DOMFP, count)
	case KindType:
		return typeAtomic(c, id, b.DOMFP, a.Text)
	case KindSelect:
		if b.Option == "" {
			return ErrNoPreview
		}
		return selectAtomic(c, id, b.DOMFP, b.Option)
	case KindMove:
		if err := verifyElement(c, id, b.DOMFP); err != nil {
			return err
		}
		x, y, _, _, err := box(c, id)
		if err != nil {
			return ErrStale
		}
		return s.move(c, x, y)
	case KindKey:
		// The key goes to the focused element: it must still be the approved
		// one (read in an isolated world) with the approved descriptor.
		if a.Key == "Enter" || a.Key == "Space" {
			// Keys that activate or submit run atomically on the element.
			return keyAtomic(c, id, b.DOMFP, a.Key)
		}
		fid, err := focusedNode(c)
		if err != nil || fid != id {
			return ErrFocusMoved
		}
		if err := verifyElement(c, id, b.DOMFP); err != nil {
			return err
		}
		return dispatchKey(c, a.Key)
	case KindScroll:
		s.mu.Lock()
		x, y := s.pointer[0], s.pointer[1]
		s.mu.Unlock()
		_, err := chromedp.Call(c, input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel,
			X: float64(x), Y: float64(y), DeltaX: float64(a.DX), DeltaY: float64(a.DY)})
		return err
	}
	return fmt.Errorf("%w: %s", ErrBadAction, a.Kind)
}

func dispatchKey(c context.Context, key string) error {
	k, mods := key, int64(0)
	switch {
	case strings.HasPrefix(k, "Ctrl+"):
		mods, k = 2, strings.TrimPrefix(k, "Ctrl+")
	case strings.HasPrefix(k, "Shift+"):
		mods, k = 8, strings.TrimPrefix(k, "Shift+")
	}
	def, ok := keyDefs[k]
	if !ok && len(k) == 1 {
		def.key, def.code, def.vk = strings.ToLower(k), "Key"+k, int64(k[0])
	}
	down := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Modifiers: mods, Key: def.key, Code: def.code,
		WindowsVirtualKeyCode: def.vk, NativeVirtualKeyCode: def.vk}
	if mods == 0 {
		down.Text = def.text
	} else {
		down.Type = input.DispatchKeyEventTypeRawKeyDown
	}
	if _, err := chromedp.Call(c, input.DispatchKeyEvent, down); err != nil {
		return err
	}
	_, err := chromedp.Call(c, input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Modifiers: mods,
		Key: def.key, Code: def.code, WindowsVirtualKeyCode: def.vk, NativeVirtualKeyCode: def.vk})
	return err
}
