package browser

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func blankJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func near(a, b color.Color, tol int) bool {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	d := func(x, y uint32) int {
		v := int(x>>8) - int(y>>8)
		if v < 0 {
			return -v
		}
		return v
	}
	return d(ar, br) <= tol && d(ag, bg) <= tol && d(ab, bb) <= tol
}

// The cursor is drawn where the agent points, visible on light and dark
// pages, with a ring for a click; off-screen points are clamped.
func TestDrawCursor(t *testing.T) {
	for _, bg := range []color.RGBA{{255, 255, 255, 255}, {0, 0, 0, 255}} {
		snap := blankJPEG(t, 320, 200, bg)
		out, err := DrawCursor(snap, 100, 50, MarkClick)
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}
		if !near(img.At(103, 60), cursorFill, 40) {
			t.Errorf("bg %v: no cursor body at the point: %v", bg, img.At(103, 60))
		}
		if !near(img.At(100+15, 50), ringColor, 60) {
			t.Errorf("bg %v: no click ring: %v", bg, img.At(115, 50))
		}
		if !near(img.At(250, 150), bg, 20) {
			t.Errorf("bg %v: drew away from the cursor", bg)
		}
	}
	// Clamped: a point beyond the edge still shows the cursor at the edge.
	out, err := DrawCursor(blankJPEG(t, 100, 100, color.RGBA{255, 255, 255, 255}), 500, -20, MarkPointer)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := jpeg.Decode(bytes.NewReader(out))
	if near(img.At(99, 4), color.RGBA{255, 255, 255, 255}, 20) {
		t.Errorf("clamped cursor not drawn at the edge: %v", img.At(99, 4))
	}
	if _, err := DrawCursor([]byte("not a jpeg"), 1, 1, MarkPointer); !errors.Is(err, ErrNotJPEG) {
		t.Fatalf("bad input: %v", err)
	}
}

func TestParseAction(t *testing.T) {
	good := []struct {
		k Kind
		p map[string]any
	}{
		{KindMove, map[string]any{"x": 10.0, "y": 20.0}},
		{KindClick, map[string]any{"x": 640.0, "y": 400.0}},
		{KindClick, map[string]any{"x": 1.0, "y": 1.0, "button": "right", "count": 2.0}},
		{KindType, map[string]any{"text": "hello world"}},
		{KindKey, map[string]any{"key": "Enter"}},
		{KindKey, map[string]any{"key": "Ctrl+A"}},
		{KindScroll, map[string]any{"dy": 600.0}},
		{KindSelect, map[string]any{"x": 5.0, "y": 5.0, "value": "IN"}},
	}
	for _, g := range good {
		a, err := ParseAction(g.k, g.p)
		if err != nil || a.Describe() == "" {
			t.Errorf("%s %v: %v", g.k, g.p, err)
		}
	}
	bad := []struct {
		k Kind
		p map[string]any
	}{
		{KindMove, map[string]any{"x": -1.0, "y": 0.0}},
		{KindMove, map[string]any{"x": 1280.0, "y": 0.0}},
		{KindMove, map[string]any{"x": 1.5, "y": 2.0}},
		{KindMove, map[string]any{"x": "10", "y": 2.0}},
		{KindClick, map[string]any{"x": 1.0, "y": 1.0, "button": "back"}},
		{KindClick, map[string]any{"x": 1.0, "y": 1.0, "count": 3.0}},
		{KindType, map[string]any{"text": ""}},
		{KindType, map[string]any{"text": string(make([]byte, MaxTypeLen+1))}},
		{KindKey, map[string]any{"key": "F12"}},
		{KindKey, map[string]any{"key": "Ctrl+Shift+I"}},
		{KindKey, map[string]any{"key": "Ctrl+W"}},
		{KindScroll, map[string]any{}},
		{KindScroll, map[string]any{"dy": 99999.0}},
		{KindSelect, map[string]any{"x": 1.0, "y": 1.0}},
		{Kind("drag"), map[string]any{}},
	}
	for _, b := range bad {
		if _, err := ParseAction(b.k, b.p); !errors.Is(err, ErrBadAction) {
			t.Errorf("%s %v accepted", b.k, b.p)
		}
	}
	a, _ := ParseAction(KindClick, map[string]any{"x": 3.0, "y": 4.0, "button": "right", "count": 2.0})
	if a.Describe() != "right double-click at (3, 4)" {
		t.Errorf("describe = %q", a.Describe())
	}
}

// Agents never type into password, one-time-code, card or account fields;
// ordinary fields (including ones that merely contain "pin" in a word) are
// fine.
func TestCheckTypingTarget(t *testing.T) {
	refused := []FieldInfo{
		{Tag: "input", Type: "password"},
		{Tag: "input", Type: "text", Autocomplete: "current-password"},
		{Tag: "input", Type: "text", Autocomplete: "one-time-code"},
		{Tag: "input", Type: "text", Autocomplete: "cc-number"},
		{Tag: "input", Type: "tel", Name: "cardNumber"},
		{Tag: "input", Type: "text", ID: "cvv"},
		{Tag: "input", Type: "text", Label: "Enter your PIN"},
		{Tag: "input", Type: "text", Name: "iban"},
		{Tag: "input", Type: "text", Name: "account_number"},
		{Tag: "input", Type: "text", Name: "otp"},
	}
	for _, f := range refused {
		if err := CheckTypingTarget(f); !errors.Is(err, ErrSensitiveField) {
			t.Errorf("%+v allowed", f)
		}
	}
	allowed := []FieldInfo{
		{Tag: "input", Type: "text", Name: "q", Label: "Search"},
		{Tag: "input", Type: "text", Name: "shipping_address", Label: "Shipping address"},
		{Tag: "textarea", Name: "comment", Label: "Your opinion"},
		{Tag: "input", Type: "email", Autocomplete: "email"},
		{Tag: "input", Type: "text", Name: "city", Autocomplete: "address-level2"},
	}
	for _, f := range allowed {
		if err := CheckTypingTarget(f); err != nil {
			t.Errorf("%+v refused: %v", f, err)
		}
	}
}
