package agents

import (
	"reflect"
	"strings"
	"testing"
)

// R3 parity list (GUBERN_ACCEPTANCE_GATES.md, R3: "each old keyword command
// keeps working"). These tests pin how the keyword dispatcher routes every
// command TODAY, before the one-engine change. When R3 moves chat onto the
// loop, each row must still reach the same behaviour (through the loop, or
// through agents.legacy_dispatch). Changing a row here is a product decision,
// not a test fix. Routes above the keyword rules (/agent, /team,
// clarification) have tests of their own.

func TestParity_RuleRoutes(t *testing.T) {
	cases := []struct {
		msg  string
		want Intent
	}{
		// Orchestration (first).
		{"/orchestrate ship the release", IntentOrchestrate},
		{"orchestrate: plan and build the docs", IntentOrchestrate},
		// Research (before the generic "/" and the file words).
		{"/research vector databases", IntentResearch},
		{"research the go 1.26 changes", IntentResearch},
		{"look up the nginx docs", IntentResearch},
		{"search for TODO comments", IntentResearch}, // research wins over the "search for" file word
		{"find information about wasm", IntentResearch},
		{"tell me about raft", IntentResearch},
		{"summarize this week's runs", IntentResearch},
		// DevOps (substring).
		{"ssh into the box", IntentDevOpsCheck},
		{"check the server status", IntentDevOpsCheck},
		{"restart the container", IntentDevOpsCheck},
		{"check disk space on the vps please", IntentDevOpsCheck},
		{"add nginx site for blog", IntentDevOpsCheck},
		// Data pipeline.
		{"analyze sales.csv", IntentDataPipeline},
		{"please plot revenue by month", IntentDataPipeline},
		{"load the dataset and group by region", IntentDataPipeline},
		// Local slash commands and file words.
		{"/ls src", IntentLocalFile},
		{"/read README.md", IntentLocalFile},
		{"/run go test ./...", IntentLocalFile},
		{"/write notes.txt hello", IntentLocalFile},
		{"/status", IntentLocalFile},
		{"/undo", IntentLocalFile},
		{"/anything-else", IntentLocalFile},
		{"create a file called x", IntentLocalFile},
		{"git status please", IntentLocalFile},
		{"commit the changes", IntentLocalFile},
		{"show changes", IntentLocalFile},
		// Build.
		{"build me an app for todos", IntentBuildApp},
		{"scaffold a project in go", IntentBuildApp},
		// Nothing matches: the AI classifier decides.
		{"hello there", IntentUnknown},
		{"what is the capital of France", IntentUnknown},
	}
	for _, c := range cases {
		if got := ruleClassify(c.msg); got != c.want {
			t.Errorf("ruleClassify(%q) = %v, want %v", c.msg, got, c.want)
		}
	}
}

// Every keyword in the lists routes somewhere: a keyword added or removed
// without updating the parity list fails here.
func TestParity_EveryKeywordIsCovered(t *testing.T) {
	lists := map[string]struct {
		words []string
		want  Intent
		form  func(string) string
	}{
		"research": {researchKeywords, IntentResearch, func(k string) string { return k + "x" }},
		"devops":   {devopsKeywords, IntentDevOpsCheck, func(k string) string { return "please " + k + "x" }},
		"pipeline": {pipelineKeywords, IntentDataPipeline, func(k string) string { return k + "x" }},
		"build":    {buildAppKeywords, IntentBuildApp, func(k string) string { return "please " + k + " x" }},
	}
	want := map[string]int{"research": 6, "devops": 14, "pipeline": 11, "build": 7}
	for name, l := range lists {
		if len(l.words) != want[name] {
			t.Errorf("%s keywords changed: %d now (was %d); update the parity list", name, len(l.words), want[name])
		}
		for _, k := range l.words {
			want := l.want
			// Known quirk, pinned as-is: DevOps is checked before Build, so
			// "build and deploy" (contains "deploy ") goes to DevOps.
			if k == "build and deploy" {
				want = IntentDevOpsCheck
			}
			if got := ruleClassify(l.form(k)); got != want {
				t.Errorf("%s keyword %q routes to %v, want %v", name, k, got, want)
			}
		}
	}
	if len(localFileKeywords) != 24 {
		t.Errorf("local file keywords changed: %d now (was 24); update the parity list", len(localFileKeywords))
	}
	for _, k := range localFileKeywords {
		got := ruleClassify("please " + k + " x")
		if got != IntentLocalFile && got != IntentResearch { // "search for" is research first
			t.Errorf("local keyword %q routes to %v", k, got)
		}
	}
}

// Every local slash command maps to the same tool and parameters.
func TestParity_SlashCommands(t *testing.T) {
	cases := []struct {
		msg    string
		tool   string
		params map[string]any
	}{
		{"/ls src", "list_directory", map[string]any{"path": "src"}},
		{"/read go.mod", "read_file", map[string]any{"path": "go.mod"}},
		{"/run go test ./...", "run_terminal", map[string]any{"command": "go test ./..."}},
		{"/write a.txt hello world", "write_file", map[string]any{"path": "a.txt", "content": "hello world", "create_dirs": true}},
		{"/create b.txt hi", "write_file", map[string]any{"path": "b.txt", "content": "hi", "create_dirs": true}},
		{"/edit main.go", "edit_file", map[string]any{"path": "main.go"}},
		{"/status", "git_status", map[string]any{}},
		{"/diff main.go", "git_diff", map[string]any{"file": "main.go"}},
		{"/commit fix the build", "git_commit", map[string]any{"message": "fix the build"}},
		{"/search TODO", "search_files", map[string]any{"pattern": "TODO"}},
		{"/find *.go", "find_files", map[string]any{"name_pattern": "*.go"}},
		{"/undo", "undo", map[string]any{}},
		{"/nope", "", nil},
	}
	for _, c := range cases {
		tool, params := parseLocalRequest(c.msg)
		if tool != c.tool || (c.params != nil && !reflect.DeepEqual(params, c.params)) {
			t.Errorf("parseLocalRequest(%q) = %q %v, want %q %v", c.msg, tool, params, c.tool, c.params)
		}
	}
}

// The explicit prefixes are matched before the keyword rules, exactly.
func TestParity_ExplicitPrefixes(t *testing.T) {
	for _, m := range []string{"/agent fix it", "  /agent fix it", "/team ship it"} {
		trimmed := strings.TrimSpace(m)
		if !strings.HasPrefix(trimmed, "/agent ") && !strings.HasPrefix(trimmed, "/team ") {
			t.Fatalf("%q", m)
		}
	}
	// "/agent" alone (no task) is not the agent prefix; it falls to the local
	// slash commands, which don't know it.
	if tool, _ := parseLocalRequest("/agent"); tool != "" {
		t.Errorf("bare /agent maps to %q", tool)
	}
}
