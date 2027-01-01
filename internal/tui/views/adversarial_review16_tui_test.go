package views

// Re-review 16: the agents view escapes terminal controls (termSafe) in
// every chunk and reply. The code view (`gubern code`) shows the
// direct-chat reply (POST /api/agents/{id}/chat, which reaches the
// coordinator through HandleMessage, not the stream boundary) and its
// streamed replies in the chat panel as written.

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestRR16_CodeViewDirectChatRendersTerminalEscapesRaw(t *testing.T) {
	m := NewCode(nil)
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	m = mm.(CodeModel)
	mm, _ = m.Update(DirectReplyMsg{Agent: "coordinator", Content: "all good\x1b[8m hidden \x1b[2J\x1b[H\u202e"})
	m = mm.(CodeModel)
	out := m.renderChat()
	if !strings.Contains(out, "all good") {
		t.Skipf("control: the reply isn't in the chat panel: %q", out)
	}
	if strings.Contains(out, "\x1b[8m") || strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\u202e") {
		t.Errorf("FINDING (Low): the code view's chat panel writes a direct-chat reply's terminal escapes and bidi " +
			"controls to the terminal as written (conceal, clear screen, cursor home): no termSafe on this view")
	}
}

// Property: the agents view escapes the same reply.
func TestRR16_AgentsViewEscapesReply(t *testing.T) {
	if got := termSafe("all good\x1b[8m hidden\u202e"); strings.Contains(got, "\x1b") || strings.Contains(got, "\u202e") {
		t.Errorf("FINDING: termSafe leaves controls: %q", got)
	}
}
