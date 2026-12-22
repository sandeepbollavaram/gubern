package browser

// Re-review 10 (independent, fresh context): records of a browser_open.
// §13.16 R9-5 made the open's record description keep the origin and a
// path hash (recordURL), so a token in a URL's path or query isn't kept.
// This test runs the real browser_open tool under agents.RunLoop and looks
// at the loop's other records of the same call: the signed audit log's
// intent entry, the stored tool_start/tool_end events and the stored
// checkpoint. The person rejects, so no page is opened.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

type rr10Model struct {
	mu    sync.Mutex
	calls []llm.ToolChatResult
}

func (m *rr10Model) ChatWithTools(context.Context, string, []llm.ChatMessage, []llm.ToolDef) (llm.ToolChatResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.calls) == 0 {
		return llm.ToolChatResult{Text: "ok"}, nil
	}
	r := m.calls[0]
	m.calls = m.calls[1:]
	return r, nil
}

type rr10Audit struct {
	mu  sync.Mutex
	all []string
}

func (a *rr10Audit) Append(_ context.Context, actor, action, resource string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	a.mu.Lock()
	a.all = append(a.all, action+" "+resource+" "+string(b))
	a.mu.Unlock()
	return nil
}

func TestRR10_OpenURLPathQueryInIntentAuditAndStepLabels(t *testing.T) {
	m := testManager(t)
	reg := agents.NewToolRegistry()
	for _, tl := range Tools(m) {
		if err := reg.Register(tl); err != nil {
			t.Fatal(err)
		}
	}
	const host = "rr10-unapproved-host.example"
	const token = "RR10RESETTOKEN-55091827"
	u := "https://" + host + "/account/reset?token=" + token
	args := map[string]any{"url": u}
	raw, _ := json.Marshal(args)
	model := &rr10Model{calls: []llm.ToolChatResult{{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "browser_open", Arguments: args, RawArgs: string(raw)}}}}}
	aud := &rr10Audit{}
	var mu sync.Mutex
	var stored []string
	var cards []agents.ApprovalRequest
	var last agents.LoopState
	ctx := agentevents.WithRunID(authz.WithPrincipal(context.Background(), "owner"), "run-rr10")
	// The run is at L2 (approval-gated actions ask a person): a run with no
	// level now gets the L1 default (E3 review F5).
	ctx = agentevents.WithLevel(ctx, agentevents.LevelL2)
	ctx = agentevents.WithSink(ctx, func(ev agentevents.Event) {
		s, keep := agentevents.ForStorage(ev)
		b, _ := json.Marshal(s)
		mu.Lock()
		if keep {
			stored = append(stored, string(b))
		}
		mu.Unlock()
	})
	res := agents.RunLoop(ctx, agents.LoopConfig{Model: model, Tools: reg, Audit: aud, Session: "chat-rr10",
		Approval: func(_ context.Context, req agents.ApprovalRequest) bool {
			cards = append(cards, req)
			return false // the person rejects: nothing opens
		},
		Checkpoint: func(st agents.LoopState) { last = st },
	}, "open the reset link")
	if len(cards) != 1 || !strings.Contains(cards[0].Description, token) {
		t.Fatalf("control: the person should be asked once on the full URL: %+v steps=%+v", cards, res.Steps)
	}
	if strings.Contains(cards[0].AuditDescription, token) {
		t.Fatalf("control: R9-5 regressed: the record description keeps the query: %q", cards[0].AuditDescription)
	}
	cpb, _ := json.Marshal(agents.CheckpointForStorage(agents.RunCheckpoint{Session: "chat-rr10", Task: "t", State: last}))
	aud.mu.Lock()
	audit := strings.Join(aud.all, "\n")
	aud.mu.Unlock()
	mu.Lock()
	events := strings.Join(stored, "\n")
	mu.Unlock()
	var where []string
	if strings.Contains(audit, token) {
		where = append(where, "signed audit log ("+excerptRR10(audit, token)+")")
	}
	if strings.Contains(events, token) {
		where = append(where, "stored run events ("+excerptRR10(events, token)+")")
	}
	if strings.Contains(string(cpb), token) {
		where = append(where, "stored checkpoint ("+excerptRR10(string(cpb), token)+")")
	}
	if len(where) > 0 {
		t.Errorf("FINDING (Low): a browser_open's URL path and query (and a host never approved) are kept verbatim in: %s. "+
			"§13.16 R9-5 cut them from the record description only; the loop's intent entry (auditIntent of RecordParams) "+
			"and CheckpointForStorage's keep-list (\"url\") keep the raw URL, so a token in a link the agent read on a page "+
			"stays in the signed chain even when the person rejects the open.", strings.Join(where, "; "))
	}
}

func excerptRR10(s, needle string) string {
	i := strings.Index(s, needle)
	lo, hi := i-120, i+len(needle)+40
	if lo < 0 {
		lo = 0
	}
	if hi > len(s) {
		hi = len(s)
	}
	return s[lo:hi]
}
