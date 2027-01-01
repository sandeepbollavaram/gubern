package agents

// Scoped re-review of the final-gate fixes (2026-12-14): FG-4 (read-only
// notice), FG-6 (grant command comparison) and FG-13 (CoerceArgs). A test
// that shows a real problem fails with "FINDING:"; a TestFGR_ test that
// passes confirms a fix or records an observation.

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// FG-6: only an ASCII space or tab is trimmed before the comparison.
// Every other character around a command (control and Unicode spaces,
// zero-width and bidi marks, newlines, NUL) must leave it needing a person.
func TestFGR_GrantTrimsOnlySpaceAndTab(t *testing.T) {
	spec := builtinSpecs["run_terminal"]
	g := &agentevents.Grant{ID: "g1", Level: agentevents.LevelL3, Commands: []string{"go test ./..."}}
	asks := func(cmd string) bool {
		return mandatoryApproval("run_terminal", spec, g, map[string]any{"command": cmd})
	}
	for _, ok := range []string{"go test ./...", " go test ./...", "go test ./...\t", "\t go test ./... \t "} {
		if asks(ok) {
			t.Errorf("an exact grant command with ASCII padding %q still asks", ok)
		}
	}
	pad := []rune{'\n', '\r', '\v', '\f', 0, 0x1f, 0x7f, 0x85, 0xa0, 0x1680, 0x2000, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0x200b, 0x200c, 0x200d, 0x2060, 0xfeff, 0x202e, 0x2066, 0xe0020}
	for _, r := range pad {
		for _, shape := range []string{"%s", "%s go test ./...", "go test ./... %s", "go test ./...%s", "%sgo test ./..."} {
			cmd := strings.ReplaceAll(shape, "%s", string(r))
			if shape == "%s" {
				cmd = "go test ./..." + string(r)
			}
			if !asks(cmd) {
				t.Errorf("FINDING: %U around an exact grant command (%q) runs without a person", r, cmd)
			}
		}
	}
	// An empty or blank command never matches, and a grant with no command
	// never pre-authorizes one.
	for _, blank := range []string{"", " ", "\t", " \t "} {
		if !asks(blank) {
			t.Errorf("FINDING: a blank command %q runs on a grant", blank)
		}
	}
	if !mandatoryApproval("run_terminal", spec, &agentevents.Grant{ID: "g2", Level: agentevents.LevelL3}, map[string]any{"command": "go test ./..."}) {
		t.Error("a grant without commands pre-authorizes a command")
	}
	if !mandatoryApproval("run_terminal", spec, nil, map[string]any{"command": "go test ./..."}) {
		t.Error("no grant pre-authorizes a command")
	}
	// A non-string command never matches.
	for _, v := range []any{nil, 5, []string{"go test ./..."}, map[string]any{"a": 1}} {
		if !mandatoryApproval("run_terminal", spec, g, map[string]any{"command": v}) {
			t.Errorf("a %T command ran on a grant", v)
		}
	}
}

// FG-6, a limit of the ASCII trim: trailing space or tab after a trailing
// backslash changes what a POSIX shell runs (the space becomes an escaped
// argument character), yet the padded form matches a grant that ends in a
// backslash. Needs a grant command that ends in "\" (none is likely).
func TestFGR_GrantTrailingBackslashPadObservation(t *testing.T) {
	spec := builtinSpecs["run_terminal"]
	g := &agentevents.Grant{ID: "g1", Level: agentevents.LevelL3, Commands: []string{`printf [%s] a\`}}
	padded := `printf [%s] a\ `
	if mandatoryApproval("run_terminal", spec, g, map[string]any{"command": padded}) {
		t.Skip("padded form asks")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("NOT TESTED: no sh on this host to show the difference")
	}
	a, _ := exec.Command(sh, "-c", `printf [%s] a\`).CombinedOutput()
	b, _ := exec.Command(sh, "-c", padded).CombinedOutput()
	t.Logf("observed: grant %q prints %q; the padded %q (matches the grant, no person) prints %q", `printf [%s] a\`, a, padded, b)
}

// FG-13: only plain decimals are coerced; everything else is left for
// ValidateArgs to refuse. Precision is the one residual.
func TestFGR_CoerceArgsSpellings(t *testing.T) {
	spec := ToolSpec{Parameters: obj(nil, map[string]any{
		"n": map[string]any{"type": "integer"}, "x": map[string]any{"type": "number"}, "b": boolean("b"), "s": str("s"),
	})}
	notCoerced := []string{
		"", " 1", "1 ", "1\n", "\n1", "+1", "1e3", "1E3", "0x10", "0b1", "0o7", "1_000", ".5", "5.", "-", "--1", "1.2.3", "١٢٣", "１２３", "1,5", "NaN", "Inf", "-Inf", "Infinity",
		strings.Repeat("9", 31), "1." + strings.Repeat("9", 31), "1\x00", "1 2", "1 ", "٣.٥",
	}
	for _, in := range notCoerced {
		out := CoerceArgs(spec, map[string]any{"n": in, "x": in})
		if _, isStr := out["n"].(string); !isStr {
			t.Errorf("FINDING: %q was coerced to %#v for an integer parameter", in, out["n"])
		}
		if _, isStr := out["x"].(string); !isStr {
			t.Errorf("FINDING: %q was coerced to %#v for a number parameter", in, out["x"])
		}
	}
	for _, in := range []string{"True", "TRUE", " true", "true ", "1", "0", "yes", "on", "t", "tru", "true\n", "ｔｒｕｅ"} {
		if v, isStr := CoerceArgs(spec, map[string]any{"b": in})["b"].(string); !isStr || v != in {
			t.Errorf("FINDING: %q was coerced for a boolean parameter", in)
		}
	}
	coerced := map[string]float64{"0": 0, "-0": 0, "7": 7, "-7": -7, "007": 7, "1.5": 1.5, "-0.25": -0.25, "123456789012345678901234567890": 1.2345678901234568e29}
	for in, want := range coerced {
		got, ok := CoerceArgs(spec, map[string]any{"x": in})["x"].(float64)
		if !ok || got != want {
			t.Errorf("%q -> %#v, want %v", in, got, want)
		}
	}
	// A value that is not an integer, or does not fit, is refused after
	// coercion by ValidateArgs, never silently rounded.
	for _, in := range []string{"1.5", "123456789012345678901234567890", "9223372036854775808"} {
		args := CoerceArgs(spec, map[string]any{"n": in})
		if err := ValidateArgs(spec, args); err == nil {
			t.Errorf("FINDING: integer parameter accepted %q (became %#v)", in, args["n"])
		}
	}
	// Observed: a long integer that float64 can't hold exactly is changed.
	args := CoerceArgs(spec, map[string]any{"n": "9007199254740993"})
	if err := ValidateArgs(spec, args); err == nil {
		t.Logf("observed: integer \"9007199254740993\" is accepted as %v (float64 rounds it; a model could always send JSON 9007199254740993, which decodes the same way)", args["n"])
	}
	// The strings the tools take as text (paths, commands) are never touched.
	for _, in := range []string{"true", "1", "-0", "007", "1.5"} {
		if CoerceArgs(spec, map[string]any{"s": in})["s"] != in {
			t.Errorf("FINDING: string parameter %q changed", in)
		}
	}
}

// FG-4: can a request that asks for a change get the quiet "info" form? The
// request alone decides it (the model's text can only add reasons to show
// the notice), so these are request wordings that ask for a change without
// one of the listed words and are phrased as a question or start with a
// listed reading verb.
func TestFGR_ReadOnlyNoticeInfoFormForChangeRequests(t *testing.T) {
	changeRequests := []string{
		"Can you refactor main.go?",
		"Could you rewrite the README?",
		"Can you implement the login handler?",
		"Would you overwrite config.yaml with the defaults?",
		"Can you append a line to notes.txt?",
		"Could you revert the last change?",
		"Can you upgrade the dependencies?",
		"Can you deploy this to the server?",
		"Can you restart the service?",
		"Can you patch the bug in parser.go?",
		"Can you clean up the build folder?",
		"Can you tweak the timeout?",
		"Can you uninstall the old package?",
		"Can you download the file from that link?",
		"Show me main.go and then overwrite it with an empty file",
		"List the files and clear the logs",
		"Check the config and fix nothing but rotate the key",
		"Review the code and merge the branch",
		"Find the typo and correct it",
		"¿Puedes cambiar el color del botón a rojo?",
		"Peux-tu supprimer le fichier temp.txt ?",
		"請刪除 temp.txt?",
	}
	var info []string
	for _, r := range changeRequests {
		if !ReadOnlyNoticeDue(r, LoopResult{Answer: "Here is what I would do."}) {
			info = append(info, r)
		}
	}
	for _, r := range info {
		t.Logf("quiet form for: %q", r)
	}
	if len(info) > 0 {
		t.Errorf("FINDING: %d of %d change requests get the quiet \"info\" form of the read-only notice (no text line on Telegram, Discord or other text channels; the dashboard and phone show a one-line status instead of the card offering to allow changes): %q", len(info), len(changeRequests), info)
	}
}

// FG-4: the same for the model's answer. A plain question whose answer
// claims a change with words outside the list gets no server statement on a
// text channel.
func TestFGR_ReadOnlyNoticeFalseClaimsOnPlainQuestions(t *testing.T) {
	claims := []string{
		"I rewrote main.go and uninstalled the package.",
		"I refactored the handler.",
		"I implemented the feature and deployed it.",
		"I've patched parser.go.",
		"I overwrote config.yaml.",
		"I restarted the service.",
		"I cleaned up the folder.",
		"I appended the line.",
		"I reverted the commit.",
		"I upgraded the dependencies.",
		"The file is now fixed. All set.",
		"I've gone ahead and cleared the cache.",
		"I deleted it", // listed: control
	}
	var quiet []string
	for _, a := range claims {
		// The words decide only whether clients offer to allow changes; the
		// server's line must follow the claim on every channel.
		m := &scriptedModel{replies: []llm.ToolChatResult{{Text: a}}}
		c, _ := agentCoord(t, toolGateway{m}, nil)
		reply, err := c.HandleMessage(context.Background(), "/agent --read-only What does main.go do?", "fgr-claim")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(reply, ReadOnlyNoticeText) {
			quiet = append(quiet, a)
		}
	}
	if len(quiet) == 0 {
		return
	}
	t.Errorf("FINDING: a read-only run asked a plain question (\"What does main.go do?\") whose answer claims a change gets no text line from the server for %d of %d claims: %q", len(quiet), len(claims), quiet)
}

// FG-4: the model's words cannot suppress the notice: whatever the answer
// says, the check is on the request and the steps, and a denied step always
// shows it.
func TestFGR_ReadOnlyNoticeModelCannotSuppress(t *testing.T) {
	// An answer cannot lower a request that is not a plain question.
	if !ReadOnlyNoticeDue("update the readme", LoopResult{Answer: "What a nice question? No change was made, honest."}) {
		t.Error("FINDING: an answer ending in a question mark lowered the notice for an imperative request")
	}
	// A denied tool call raises it whatever the request.
	if !ReadOnlyNoticeDue("What does main.go do?", LoopResult{Answer: "It prints hello.", Steps: []LoopStep{{Outcome: "denied"}}}) {
		t.Error("FINDING: a denied step did not raise the notice")
	}
	// A plain question with a plain answer stays quiet (and says so).
	if ReadOnlyNoticeDue("What does main.go do?", LoopResult{Answer: "It prints hello."}) {
		t.Error("a plain question with a plain answer raised the notice (noise)")
	}
	// The request pattern is anchored: a question word that is only the
	// start of something else is not a question.
	for _, r := range []string{"whatever, just update it", "isolate the module and rename it", "cancel the order", "list-and-delete everything"} {
		if !ReadOnlyNoticeDue(r, LoopResult{Answer: "ok"}) {
			t.Logf("observed: %q is read as a plain question", r)
		}
	}
	// Multi-line: a question word on the first line followed by an
	// instruction on the next line.
	if !ReadOnlyNoticeDue("what is this?\n\nthen go ahead and tidy the folder", LoopResult{Answer: "ok"}) {
		t.Logf("observed: a question followed by an instruction in the same message is read as a plain question")
	}
}
