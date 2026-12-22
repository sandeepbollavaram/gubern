package agents

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// CheckpointForStorage is a run checkpoint as it may be stored (owner
// decision 2026-11-17, Option 3; doc 38 §13.15 N1): what a tool returned is
// what the agent observed (file and page text, command output, snapshots),
// so a stored checkpoint keeps its size only and a resumed run looks again;
// browser and connector tool arguments keep their identifiers and the page
// an approved open names, and every other string (typed text, chosen
// values, a connector's payload) keeps its length only. Secret redaction is
// the caller's (the storage seam's) and comes on top.
func CheckpointForStorage(cp RunCheckpoint) RunCheckpoint {
	msgs := make([]llm.ChatMessage, len(cp.State.Messages))
	for i, m := range cp.State.Messages {
		// A failed completion check's output is observed content too
		// (doc 38 §13.16 R9-2).
		if m.Role == "user" && strings.HasPrefix(m.Content, CheckFailedPrefix) {
			m.Content = fmt.Sprintf("%s[%d bytes of check output were not kept in the stored checkpoint]", CheckFailedPrefix, len(m.Content)-len(CheckFailedPrefix))
		}
		if m.Role == "tool" && m.Content != "" {
			name := m.ToolName
			if name == "" {
				name = "the tool's"
			}
			m.Content = fmt.Sprintf("[%d bytes of %s output were not kept in the stored checkpoint; run the tool again if you need them]", len(m.Content), name)
		}
		if len(m.ToolCalls) > 0 {
			calls := make([]llm.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				if agentevents.ObservingTool(tc.Name) {
					tc.Arguments = withholdArgsFor(tc.Name, tc.Arguments)
					raw, _ := json.Marshal(tc.Arguments)
					tc.RawArgs = string(raw)
				}
				calls[j] = tc
			}
			m.ToolCalls = calls
		}
		msgs[i] = m
	}
	cp.State.Messages = msgs
	return cp
}

// checkpointArgKeys are the browser arguments records keep (identifiers and
// a key name; a URL is withheld too, doc 38 §13.17 R10-4); connectorArgKeys the
// connector ones: identifiers only (a connector's url or key argument can
// carry a token or a typed value; doc 38 §13.16 R9-6).
var (
	checkpointArgKeys = map[string]bool{"browser_session": true, "session_id": true, "ref": true, "key": true}
	connectorArgKeys  = map[string]bool{"session_id": true}
)

// withholdArgsFor is withholdArgs with the keep-list for tool.
func withholdArgsFor(tool string, args map[string]any) map[string]any {
	if agentevents.BrowserTool(tool) {
		return withholdArgsKeeping(args, checkpointArgKeys)
	}
	return withholdArgsKeeping(args, connectorArgKeys)
}

// withholdArgs keeps the browser keep-list (callers that know the tool use
// withholdArgsFor).
func withholdArgs(args map[string]any) map[string]any {
	return withholdArgsKeeping(args, connectorArgKeys)
}

func withholdArgsKeeping(args map[string]any, keep map[string]bool) map[string]any {
	if args == nil {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		switch t := v.(type) {
		case string:
			if keep[k] {
				out[k] = t
			} else {
				out[k] = fmt.Sprintf("[%d characters withheld]", len([]rune(t)))
			}
		case map[string]any, []any:
			out[k] = "[withheld]"
		default:
			out[k] = v
		}
	}
	return out
}

// learnableSteps keeps the action lines of a run's steps (a command run, a
// tool called, an outcome mark), each clipped, and drops everything else
// (command output, file text, matches).
func learnableSteps(steps []string) []string {
	var out []string
	for _, s := range steps {
		for _, line := range strings.Split(s, "\n") {
			for _, p := range []string{"$ ", "→ ", "✓ ", "✗ ", "⛔ ", "⚠ "} {
				if strings.HasPrefix(line, p) {
					if r := []rune(line); len(r) > 160 {
						line = string(r[:160]) + "…"
					}
					out = append(out, line)
					break
				}
			}
		}
	}
	return out
}
