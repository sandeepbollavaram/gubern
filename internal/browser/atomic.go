package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// Atomic element actions (doc 38 BR-H1, BR-H2, BR-M1).
//
// The earlier executor checked the approved element, then drove the mouse
// or keyboard. Between the check and the effect the page's own handlers run
// (mouseover, focus, timers), and a hostile page used that window to swap
// the target (an approved harmless click submitted a form) or to move focus
// (approved text went into a card field).
//
// Element actions now run as ONE function in an isolated JavaScript world:
// it recomputes the element's descriptor, compares it with the one shown in
// the approval, and only then activates the element or sets its value. No
// page script can run between the comparison and the effect, because
// JavaScript is single-threaded and the isolated world's prototypes and
// globals (document.activeElement, Node.contains, the value setter) can't
// be patched by the page. Focus is verified after focusing and before any
// text goes in; a redirected focus aborts. Nothing falls back to coordinates
// or to page-level keyboard typing.
//
// What can still happen is what the approved element itself does when
// activated (its own click handler). Two server-side backstops limit that:
// a form submission (a non-GET document request) is blocked unless the
// action was approved as consequential, and every request goes only to
// approved origins (the proxy's allow-list, BR-M5).

// describeJS returns the element's descriptor as JSON, or "" if the element
// is gone. Field values are never read.
const describeJS = `function activatable(n) {
  const ln = n.localName, ty = (n.getAttribute("type") || "").toLowerCase();
  return ln === "label" || ln === "button" || ln === "summary" || ln === "select" || ln === "textarea" ||
    ((ln === "a" || ln === "area") && n.hasAttribute("href")) || (ln === "input" && ty !== "hidden");
}
function isSub(n) {
  const ln = n.localName, ty = (n.getAttribute("type") || "").toLowerCase();
  return (ln === "button" && (ty === "" || ty === "submit")) || (ln === "input" && (ty === "submit" || ty === "image"));
}
function plainButton(n) {
  const ty = (n.getAttribute("type") || "").toLowerCase();
  return (n.localName === "button" || n.localName === "input") && ty === "button";
}
function cancelledClick(n, detail) {
  // Handlers run; no native activation anywhere on the event's path.
  const ev = new MouseEvent("click", {bubbles: true, cancelable: true, composed: true, view: window, detail: detail});
  ev.preventDefault();
  n.dispatchEvent(ev);
}
function nativeEffect(n) {
  // The one native effect of the element the approval describes, applied
  // explicitly (the click itself was cancelled before dispatch, so nothing
  // else on its path can act): follow its own resolved link, submit with
  // it as the submitter, reset, toggle, open, or focus.
  const ln = n.localName, ty = (n.getAttribute("type") || "").toLowerCase();
  const pget = (proto, p) => Object.getOwnPropertyDescriptor(proto, p).get.call(n);
  if ((ln === "a" || ln === "area") && n.hasAttribute("href")) {
    const href = pget(ln === "a" ? HTMLAnchorElement.prototype : HTMLAreaElement.prototype, "href");
    if (/^https?:/i.test(href)) window.location.assign(href); // never a javascript: URL
    return;
  }
  if (n.disabled) return;
  if (isSub(n)) {
    const f = n.form;
    if (f) HTMLFormElement.prototype.requestSubmit.call(f, n);
    return;
  }
  if ((ln === "button" || ln === "input") && ty === "reset") {
    if (n.form) HTMLFormElement.prototype.reset.call(n.form);
    return;
  }
  if (ln === "input" && (ty === "checkbox" || ty === "radio")) {
    const d = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "checked");
    const before = d.get.call(n);
    if (ty === "radio" && before) return;
    d.set.call(n, !before);
    n.dispatchEvent(new Event("input", {bubbles: true, composed: true}));
    n.dispatchEvent(new Event("change", {bubbles: true}));
    return;
  }
  if (ln === "summary") {
    const d = n.parentElement;
    if (d && d.localName === "details" && d.querySelector("summary") === n) d.open = !d.open;
    return;
  }
  if (typeof n.focus === "function") n.focus(); // fields, selects, a label's text control
}
function formElements(f) {
  return Array.from(Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, "elements").get.call(f));
}
function activatorOf(el) {
  for (let n = el; n; n = n.parentElement || (n.getRootNode() instanceof ShadowRoot ? n.getRootNode().host : null)) {
    if (activatable(n)) return n.localName === "label" ? (n.control || n) : n;
  }
  return el;
}
function describe(el) {
  if (!el || !el.isConnected || el.nodeType !== 1) return "";
  const r = el.getBoundingClientRect();
  const root = el.getRootNode();
  const tag = el.localName;
  const type = (el.getAttribute("type") || "").toLowerCase();
  // What a click on el activates (doc 38 re-review): the element itself,
  // its nearest activatable ancestor (a click inside a button presses the
  // button, inside a link follows it), or a label's control. Reparenting
  // the element or retargeting the label changes this, so it is stale.
  const act = activatorOf(el);
  const atag = act.localName;
  const atype = (act.getAttribute("type") || "").toLowerCase();
  const form = act.form || act.closest("form") || el.form || el.closest("form");
  let submitter = false;
  if (act.form) {
    if (atag === "button") submitter = (atype === "" || atype === "submit");
    if (atag === "input") submitter = (atype === "submit" || atype === "image");
  }
  // Resolved URLs (a <base> change shows), read through this world's own
  // prototype getters (the page can't clobber form.action or form.method
  // with a field named "action" here).
  const get = (proto, p, o) => { try { return Object.getOwnPropertyDescriptor(proto, p).get.call(o) || ""; } catch (e) { return ""; } };
  const ahref = (atag === "a" || atag === "area") ? get(atag === "a" ? HTMLAnchorElement.prototype : HTMLAreaElement.prototype, "href", act) : "";
  let fmethod = form ? get(HTMLFormElement.prototype, "method", form) : "";
  let faction = form ? get(HTMLFormElement.prototype, "action", form) : "";
  // Enter in a field submits through the form's default button (implicit
  // submission): its formmethod/formaction decide where it goes.
  let via = submitter ? act : null;
  if (!submitter && form && atag === "input") {
    try { via = formElements(form).find(isSub) || null; } catch (e) {}
  }
  if (via) {
    const proto = via.localName === "button" ? HTMLButtonElement.prototype : HTMLInputElement.prototype;
    if (via.hasAttribute("formmethod")) fmethod = get(proto, "formMethod", via);
    if (via.hasAttribute("formaction")) faction = get(proto, "formAction", via);
  }
  let labels = "";
  try { if (el.labels) labels = Array.from(el.labels).map(l => (l.innerText || "").trim()).join(" "); } catch (e) {}
  const text = (tag === "input" || tag === "textarea" || tag === "select") ? "" : (el.innerText || "").trim().replace(/\s+/g, " ").slice(0, 200);
  return JSON.stringify({
    tag: tag, type: type,
    name: el.getAttribute("name") || "", id: el.id || "",
    autocomplete: (el.getAttribute("autocomplete") || "").toLowerCase(),
    aria: el.getAttribute("aria-label") || "", placeholder: el.getAttribute("placeholder") || "",
    role: el.getAttribute("role") || "", labels: labels.slice(0, 200), text: text,
    href: ahref, actTag: atag, actType: atype, actId: act === el ? "" : (act.id || "") + "|" + (act.getAttribute("name") || ""),
    editable: !!el.isContentEditable,
    shadow: root !== el.ownerDocument, frame: el.ownerDocument !== document,
    hidden: r.width <= 0 || r.height <= 0 || (tag === "input" && type === "hidden"),
    disabled: !!el.disabled,
    submitter: submitter,
    formMethod: (fmethod || "").toLowerCase(),
    formAction: faction,
    inForm: !!form,
    formFields: form ? (() => { try {
      return (form.id || "") + "|" + formElements(form).map(f => f.localName + ":" + (f.getAttribute("type") || "") + ":" + (f.getAttribute("name") || "")).join(",").slice(0, 400);
    } catch (e) { return "?"; } })() : ""
  });
}`

// Descriptor is the decoded descriptor.
type Descriptor struct {
	Tag          string `json:"tag"`
	Type         string `json:"type"`
	Name         string `json:"name"`
	ID           string `json:"id"`
	Autocomplete string `json:"autocomplete"`
	Aria         string `json:"aria"`
	Placeholder  string `json:"placeholder"`
	Role         string `json:"role"`
	Labels       string `json:"labels"`
	Text         string `json:"text"`
	Href         string `json:"href"` // resolved href of what a click activates
	ActTag       string `json:"actTag"`
	ActType      string `json:"actType"`
	ActID        string `json:"actId"`
	Editable     bool   `json:"editable"`
	Shadow       bool   `json:"shadow"`
	Frame        bool   `json:"frame"`
	Hidden       bool   `json:"hidden"`
	Disabled     bool   `json:"disabled"`
	Submitter    bool   `json:"submitter"`
	FormMethod   string `json:"formMethod"`
	FormAction   string `json:"formAction"`
	InForm       bool   `json:"inForm"`
	FormFields   string `json:"formFields"` // form id and its fields' tags, types and names (never values)
}

// ErrFocusMoved is returned when focusing the approved field moved focus
// somewhere else (a page handler): nothing was typed.
var ErrFocusMoved = errors.New("browser: the page moved focus away from the approved field; nothing was typed")

// ErrUnverifiable is returned when an element action can't be verified
// atomically (refused rather than run unverified).
var ErrUnverifiable = errors.New("browser: this action can't be verified exactly, so it isn't run")

// isolatedWorld creates a fresh isolated world in the main frame.
func isolatedWorld(c context.Context) (runtime.ExecutionContextID, error) {
	ft, err := chromedp.Call(c, page.GetFrameTree, cdp.Empty{})
	if err != nil || ft.FrameTree == nil || ft.FrameTree.Frame == nil {
		return 0, ErrUnverifiable
	}
	w, err := chromedp.Call(c, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{FrameID: ft.FrameTree.Frame.ID, WorldName: "gubern-verify"})
	if err != nil || w.ExecutionContextID == 0 {
		return 0, ErrUnverifiable
	}
	return w.ExecutionContextID, nil
}

// isolatedNode resolves a backend node into a fresh isolated world.
func isolatedNode(c context.Context, id cdp.BackendNodeID) (runtime.RemoteObjectID, error) {
	ctxID, err := isolatedWorld(c)
	if err != nil {
		return "", err
	}
	r, err := chromedp.Call(c, dom.ResolveNode, dom.ResolveNodeParams{BackendNodeID: id, ExecutionContextID: ctxID})
	if err != nil || r.Object == nil || r.Object.ObjectID == "" {
		return "", ErrStale // gone, or not in the main frame's document
	}
	return r.Object.ObjectID, nil
}

// callIsolated calls fn (a function body using describe) on the element.
func callIsolated(c context.Context, id cdp.BackendNodeID, fn string, args ...any) (string, error) {
	obj, err := isolatedNode(c, id)
	if err != nil {
		return "", err
	}
	var cargs []*runtime.CallArgument
	for _, a := range args {
		b, _ := json.Marshal(a)
		cargs = append(cargs, &runtime.CallArgument{Value: b})
	}
	t := true
	r, err := chromedp.Call(c, runtime.CallFunctionOn, runtime.CallFunctionOnParams{ObjectID: obj, ReturnByValue: &t, Arguments: cargs,
		FunctionDeclaration: "function(a, b) { " + describeJS + "\n" + fn + " }"})
	if err != nil || r.Result == nil {
		return "", ErrUnverifiable
	}
	if r.ExceptionDetails != nil {
		return "", fmt.Errorf("%w: %s", ErrUnverifiable, r.ExceptionDetails.Text)
	}
	var s string
	if json.Unmarshal(r.Result.Value, &s) != nil {
		return "", ErrUnverifiable
	}
	return s, nil
}

// describeNode returns the element's descriptor (raw JSON and decoded).
func describeNode(c context.Context, id cdp.BackendNodeID) (string, Descriptor, error) {
	raw, err := callIsolated(c, id, `return describe(this);`)
	if err != nil {
		return "", Descriptor{}, err
	}
	if raw == "" {
		return "", Descriptor{}, ErrStale
	}
	var d Descriptor
	if json.Unmarshal([]byte(raw), &d) != nil {
		return "", Descriptor{}, ErrUnverifiable
	}
	return raw, d, nil
}

// focusedNode returns the focused element's backend node, read in an
// isolated world (the page can't fake document.activeElement there).
func focusedNode(c context.Context) (cdp.BackendNodeID, error) {
	ctxID, err := isolatedWorld(c)
	if err != nil {
		return 0, err
	}
	f := false
	r, err := chromedp.Call(c, runtime.Evaluate, runtime.EvaluateParams{Expression: "document.activeElement", ContextID: ctxID, ReturnByValue: &f})
	if err != nil || r.Result == nil || r.Result.ObjectID == "" {
		return 0, ErrUnverifiable
	}
	d, err := chromedp.Call(c, dom.DescribeNode, dom.DescribeNodeParams{ObjectID: r.Result.ObjectID})
	if err != nil || d.Node == nil {
		return 0, ErrUnverifiable
	}
	return d.Node.BackendNodeID, nil
}

// atomicResult maps the in-page verdict to an error.
func atomicResult(s string, err error) error {
	switch {
	case err != nil:
		return err
	case s == "ok":
		return nil
	case s == "stale":
		return ErrStale
	case s == "focus":
		return ErrFocusMoved
	case s == "nooption":
		return ErrNoOption
	}
	return fmt.Errorf("%w: %s", ErrUnverifiable, s)
}

// activateAtomic verifies the descriptor and activates the element (a
// click, or two for a double click) in one uninterruptible step.
//
// Native activation goes to the first element in the event's composed path
// that has activation behaviour, and that path can run through a closed
// shadow tree (light-DOM content slotted into a shadow button or link) that
// no script outside it can see (doc 38 §13.3). So a click never relies on
// the path: an element that is itself activatable is clicked (it is its own
// activation target); content inside a light-DOM control activates that
// control directly (the control is first in its own path); anything else
// gets a click event that is cancelled before dispatch, so its handlers run
// but no native activation (form submission, link, label) can happen
// anywhere. Each click of a double click is verified again.
func activateAtomic(c context.Context, id cdp.BackendNodeID, want string, count int) error {
	return atomicResult(callIsolated(c, id, `
  for (let i = 0; i < b; i++) {
    if (describe(this) !== a) return "stale";
    // A real click focuses first. Focus handlers run synchronously inside
    // focus(), so the element is verified again after it.
    if (typeof this.focus === "function") this.focus();
    if (!this.isConnected || describe(this) !== a) return "stale";
    // The click event is cancelled before dispatch: page handlers on its
    // path run, but no native activation can happen anywhere on the path
    // (an outer form or link, a closed shadow tree, a label's retargeted
    // control). Then, if the element is still the approved one, exactly
    // its described effect is applied (doc 38 §13.6).
    cancelledClick(this, i + 1);
    if (!this.isConnected || describe(this) !== a) return "stale";
    nativeEffect(activatorOf(this));
  }
  if (b === 2 && this.isConnected && describe(this) === a) this.dispatchEvent(new MouseEvent("dblclick", {bubbles: true, cancelable: true}));
  return "ok";`, want, count))
}

// typeAtomic verifies the descriptor, focuses the field, verifies focus
// stayed there, and inserts text at the caret; all in one step.
func typeAtomic(c context.Context, id cdp.BackendNodeID, want, text string) error {
	return atomicResult(callIsolated(c, id, `
  if (describe(this) !== a) return "stale";
  this.focus();
  if (document.activeElement !== this) return "focus";
  // A focus handler may have changed the field itself (made it a password
  // or card field, renamed it): verify again before any text goes in.
  if (!this.isConnected || describe(this) !== a) return "stale";
  if (this.isContentEditable) {
    if (!document.execCommand("insertText", false, b)) return "unverifiable";
  } else {
    let done = false;
    try {
      if (typeof this.selectionStart === "number") {
        this.setRangeText(b, this.selectionStart, this.selectionEnd, "end");
        done = true;
      }
    } catch (e) {}
    if (!done) {
      const proto = this.localName === "textarea" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value").set.call(this, b);
    }
    this.dispatchEvent(new InputEvent("input", {bubbles: true, inputType: "insertText", data: b}));
    this.dispatchEvent(new Event("change", {bubbles: true}));
  }
  // The text went into the verified field. Where the page moves focus
  // afterwards doesn't change that (reporting "nothing was typed" here
  // would be false, and invite a duplicate).
  return "ok";`, want, text))
}

// selectOption resolves, at preview, the one option a select action will
// choose: by value or visible text, refused when they name different
// options (the approval shows the option's text; doc 38 §13.4).
func selectOption(c context.Context, id cdp.BackendNodeID, value string) (string, error) {
	r, err := callIsolated(c, id, `
  if (this.localName !== "select") return "unverifiable";
  const m = [];
  Array.from(this.options).forEach((o, i) => { if (o.value === b || o.text.trim() === b.trim()) m.push([i, o.value, o.text.trim()]); });
  if (m.length === 0) return "nooption";
  if (m.length > 1) return "ambiguous";
  return "opt:" + JSON.stringify(m[0]);`, "", value)
	if err == nil && strings.HasPrefix(r, "opt:") {
		return strings.TrimPrefix(r, "opt:"), nil
	}
	if r == "ambiguous" {
		return "", ErrAmbiguousOption
	}
	return "", atomicResult(r, err)
}

// selectAtomic verifies the descriptor and chooses exactly the option
// bound at preview (index, value and text all unchanged).
func selectAtomic(c context.Context, id cdp.BackendNodeID, want, option string) error {
	return atomicResult(callIsolated(c, id, `
  if (describe(this) !== a) return "stale";
  if (this.localName !== "select") return "unverifiable";
  const [i, v, t] = JSON.parse(b);
  const o = this.options[i];
  if (!o || o.value !== v || o.text.trim() !== t) return "stale";
  if (o.disabled) return "nooption";
  this.selectedIndex = i;
  this.dispatchEvent(new Event("input", {bubbles: true}));
  this.dispatchEvent(new Event("change", {bubbles: true}));
  return "ok";`, want, option))
}

// keyAtomic presses Enter or Space on the approved, focused element in one
// uninterruptible step (doc 38 §13.4: a key dispatched by a separate call
// could land wherever a page timer moved focus). The key events go to the
// element (its handlers run); if none cancels them and the element is
// still the approved one, the key's own effect is applied to it and only
// to it: Enter in a field submits through the form's default button,
// Enter or Space activates a control, a text field or contenteditable gets
// the character.
func keyAtomic(c context.Context, id cdp.BackendNodeID, want, key string) error {
	return atomicResult(callIsolated(c, id, `
  if (describe(this) !== a) return "stale";
  if (document.activeElement !== this) return "focus";
  const sp = b === "Space";
  const init = {key: sp ? " " : "Enter", code: sp ? "Space" : "Enter", keyCode: sp ? 32 : 13, which: sp ? 32 : 13,
    bubbles: true, cancelable: true, composed: true, view: window};
  const up = () => this.dispatchEvent(new KeyboardEvent("keyup", init));
  let go = this.dispatchEvent(new KeyboardEvent("keydown", init));
  if (go) go = this.dispatchEvent(new KeyboardEvent("keypress", Object.assign({charCode: sp ? 32 : 13}, init)));
  if (!go) { up(); return "ok"; } // the page handled the key itself
  if (!this.isConnected || describe(this) !== a) { up(); return "stale"; }
  const ln = this.localName, ty = (this.getAttribute("type") || "").toLowerCase();
  const field = ln === "input" && ["", "text", "search", "email", "url", "tel", "number", "password"].includes(ty);
  if (this.isContentEditable) {
    document.execCommand(sp ? "insertText" : "insertParagraph", false, sp ? " " : null);
  } else if (ln === "textarea" || (field && sp)) {
    try { this.setRangeText(sp ? " " : "\n", this.selectionStart, this.selectionEnd, "end"); } catch (e) {}
    this.dispatchEvent(new InputEvent("input", {bubbles: true, inputType: sp ? "insertText" : "insertLineBreak", data: sp ? " " : null}));
  } else if (field) {
    const f = this.form;
    if (f) {
      const db = formElements(f).find(isSub);
      if (db) { if (!db.disabled) HTMLFormElement.prototype.requestSubmit.call(f, db); }
      else HTMLFormElement.prototype.requestSubmit.call(f);
    }
  } else if (activatable(this) && !(sp && (ln === "a" || ln === "area")) && ln !== "select") {
    cancelledClick(this, 1);
    if (!this.isConnected || describe(this) !== a) { up(); return "stale"; }
    nativeEffect(this);
  } else if (sp && !activatable(this)) {
    window.scrollBy(0, Math.round(window.innerHeight * 0.8));
  }
  up();
  return "ok";`, want, key))
}
