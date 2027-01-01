package agents

// Final security gate (2026-12-14): adversarial tests for F8 grants,
// CoerceArgs and the read-only notice. A test that shows a real problem
// fails with a message starting "FINDING:"; a TestFG_ test that passes
// confirms a property.

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// FG-F8-1: an L3/L4 grant's exact command is compared after
// strings.TrimSpace, which removes Unicode spaces (NBSP, NEL, U+2028...), but
// run_terminal runs the untrimmed string. To sh and cmd.exe those characters
// are not separators, so the program or its last argument differs from the
// one the person pre-authorized, and it runs without asking.
func TestFG_F8_GrantExactCommandIsByteExact(t *testing.T) {
	spec := builtinSpecs["run_terminal"]
	g := &agentevents.Grant{ID: "g1", Level: agentevents.LevelL3, Commands: []string{"python build.py"}}
	for _, cmd := range []string{
		"python build.py ",      // NBSP: becomes part of the file name
		"python build.py\u0085", // NEL
		"python build.py ",      // line separator
		" python build.py",      // part of the program name
	} {
		if !mandatoryApproval("run_terminal", spec, g, map[string]any{"command": cmd}) {
			t.Errorf("FINDING: grant pre-authorizes %q, but %q (a different argv once run) runs inside the envelope without a person (autonomy.go mandatoryApproval trims before PermitsCommand; run_terminal runs it untrimmed)", "python build.py", cmd)
		}
	}
}

// Lookalikes, case, inner whitespace and other tools never match an exact
// grant command.
func TestFG_F8_GrantCommandLookalikesStillAsk(t *testing.T) {
	spec := builtinSpecs["run_terminal"]
	g := &agentevents.Grant{ID: "g1", Level: agentevents.LevelL3, Commands: []string{"go test ./..."}, Operations: []string{"run_terminal", "node_run", "build_app"}}
	for _, cmd := range []string{
		"GO test ./...", "go  test ./...", "go test ./…", "ｇｏ test ./...", "go test ./... && del x",
		"go test ./...;rm -rf ~", "go\ttest ./...", "go test ./...\u200b", "\u202ego test ./...",
	} {
		if !mandatoryApproval("run_terminal", spec, g, map[string]any{"command": cmd}) {
			t.Errorf("lookalike %q of an exact grant command ran without a person", cmd)
		}
		if !mandatoryApproval("run_command", spec, g, map[string]any{"command": cmd}) {
			t.Errorf("run_command lookalike %q ran without a person", cmd)
		}
	}
	// node_run is human-only/ask-always whatever the grant lists.
	if !mandatoryApproval("node_run", ToolSpec{Name: "node_run", Risk: RiskExec, SideEffect: true, HumanOnly: true}, g, map[string]any{"command": "go test ./..."}) {
		t.Error("node_run ran inside an envelope without a person")
	}
}

// CoerceArgs only produces values a model could have sent as JSON anyway
// (a bool or a finite float64), only for a declared boolean/number
// parameter, never touches a string parameter (paths, commands), and never
// changes the caller's map.
func TestFG_CoerceArgs_OnlyTypedNonStringParams(t *testing.T) {
	spec := ToolSpec{Parameters: obj([]string{"command"}, map[string]any{
		"command": str("c"), "path": str("p"),
		"flag": boolean("f"),
		"n":    map[string]any{"type": "integer"},
		"x":    map[string]any{"type": "number"},
	})}
	inputs := []string{"true", "false", " TRUE ", "1", "-1", "1e3", "0x1p4", "NaN", "Inf", "-Inf", "1e400", "1_000", "", " ", "yes", "0", "5.5", "+7", ".5", " 5"}
	for _, in := range inputs {
		args := map[string]any{"command": in, "path": in, "flag": in, "n": in, "x": in, "extra": in}
		orig := map[string]any{}
		for k, v := range args {
			orig[k] = v
		}
		out := CoerceArgs(spec, args)
		if !reflect.DeepEqual(args, orig) {
			t.Fatalf("CoerceArgs changed the caller's map for %q", in)
		}
		for _, k := range []string{"command", "path", "extra"} {
			if out[k] != in {
				t.Errorf("string/unknown param %s changed: %q -> %#v", k, in, out[k])
			}
		}
		switch v := out["flag"].(type) {
		case bool:
		case string:
			if v != in {
				t.Errorf("flag string changed")
			}
		default:
			t.Errorf("flag became %T", v)
		}
		for _, k := range []string{"n", "x"} {
			switch v := out[k].(type) {
			case float64:
				if math.IsNaN(v) || math.IsInf(v, 0) {
					t.Errorf("%s became non-finite from %q", k, in)
				}
			case string:
				if v != in {
					t.Errorf("%s string changed", k)
				}
			default:
				t.Errorf("%s became %T", k, v)
			}
		}
	}
}

// The approval a coerced call asks for carries the coerced value: the card,
// the hash and the run all see the same map (loop.go reassigns args before
// building params). Checked here at the level of the function contract:
// CoerceArgs is deterministic.
func TestFG_CoerceArgs_Deterministic(t *testing.T) {
	spec := builtinSpecs["write_file"]
	a := CoerceArgs(spec, map[string]any{"path": "a", "content": "true", "create_dirs": "true"})
	b := CoerceArgs(spec, map[string]any{"path": "a", "content": "true", "create_dirs": "true"})
	if !reflect.DeepEqual(a, b) || a["content"] != "true" || a["create_dirs"] != true {
		t.Fatalf("unexpected coercion: %#v", a)
	}
}

// FG-RO-1: the read-only notice is keyword driven. A read-only run whose
// request and answer describe a change without one of the listed words gets
// no server statement, and the model's false claim stands alone.
func TestFG_ReadOnlyNotice_FalseClaimWithoutKeywords(t *testing.T) {
	cases := []struct{ req, answer string }{
		{"Set the port to 8080 in config.yaml", "Done. config.yaml now listens on 8080."},
		{"Make main.go print hello", "Done: main.go now prints hello."},
		{"Replace the old logo with logo2.png", "Replaced. The new logo is in place."},
		{"Turn off debug logging in settings.json", "Debug logging is now off in settings.json."},
	}
	for _, c := range cases {
		if !ReadOnlyNoticeDue(c.req, LoopResult{Answer: c.answer}) {
			t.Errorf("FINDING: read-only run asked %q and answered %q (a false claim of a change), but no read_only_notice is sent (loop.go changeIntent misses it)", c.req, c.answer)
		}
	}
}

// The notice is the server's: nothing in the model's text can produce the
// event, and the denied-tool path always produces it.
func TestFG_ReadOnlyNotice_DeniedToolAlwaysNotifies(t *testing.T) {
	if !ReadOnlyNoticeDue("hello", LoopResult{Steps: []LoopStep{{Outcome: "denied"}}}) {
		t.Fatal("a denied tool call in a read-only run did not produce the notice")
	}
	if strings.Contains(readOnlySystemNote, "allow") && !strings.Contains(readOnlySystemNote, "the person can allow") {
		t.Fatal("the read-only note suggests the model can allow changes itself")
	}
}
