package agents

import "testing"

// Small local models quote booleans and numbers; exact spellings are read as
// meant, anything else is still refused.
func TestCoerceArgs(t *testing.T) {
	spec := builtinSpecs["write_file"]
	in := map[string]any{"path": "a.txt", "content": "x", "create_dirs": "true"}
	out := CoerceArgs(spec, in)
	if out["create_dirs"] != true || in["create_dirs"] != "true" {
		t.Fatalf("out %v, in %v", out["create_dirs"], in["create_dirs"])
	}
	if err := ValidateArgs(spec, out); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"yes", "1", "truee", ""} {
		if err := ValidateArgs(spec, CoerceArgs(spec, map[string]any{"path": "a", "content": "x", "create_dirs": bad})); err == nil {
			t.Errorf("%q accepted as a boolean", bad)
		}
	}
	// A string field is never converted.
	if got := CoerceArgs(spec, map[string]any{"path": "true", "content": "5"}); got["path"] != "true" || got["content"] != "5" {
		t.Errorf("string fields changed: %v", got)
	}
}

// Only the plain spellings convert (FG-13): no case or space variants for
// booleans, no exponents, hex, plus sign or bare fraction for numbers.
func TestCoerceArgs_OnlyPlainSpellings(t *testing.T) {
	spec := ToolSpec{Name: "t", Parameters: map[string]any{"properties": map[string]any{
		"b": map[string]any{"type": "boolean"}, "n": map[string]any{"type": "number"},
	}}}
	for _, s := range []string{" TRUE ", "True", "TRUE", "true "} {
		if v := CoerceArgs(spec, map[string]any{"b": s})["b"]; v != s {
			t.Errorf("boolean %q converted to %v", s, v)
		}
	}
	for _, s := range []string{"0x1p4", "+7", ".5", "1e3", " 7", "7 ", "1_000", "NaN", "Inf"} {
		if v := CoerceArgs(spec, map[string]any{"n": s})["n"]; v != s {
			t.Errorf("number %q converted to %v", s, v)
		}
	}
	for s, want := range map[string]float64{"7": 7, "-2": -2, "0.5": 0.5, "12.25": 12.25} {
		if v := CoerceArgs(spec, map[string]any{"n": s})["n"]; v != want {
			t.Errorf("number %q: got %v, want %v", s, v, want)
		}
	}
}
