package messaging

// Re-review 17: channel exits. The approval prompt is sent with no parse
// mode (as written), but a Telegram chat REPLY, which carries the run's
// text stream including the card's approval line and preview for a
// non-sensitive card, is sent with parse_mode "Markdown": a masked link
// shows its text, not its URL, and "*"/"_" vanish. The same applies to the
// "✅ Approved" reply, which carries the approved command's output.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// FINDING candidate (Low): the chat reply that shows a card is rendered
// as Markdown by Telegram.
func TestRR17_TelegramChatReplyCardSentAsMarkdown(t *testing.T) {
	f := newFakeTelegram(t)
	bot := newTestBot(t, f, TelegramConfig{AllowedIDs: []int64{99}, SecretToken: "s"})
	dir := t.TempDir()
	reg := agents.NewToolRegistry()
	if err := agents.RegisterLocalTools(reg, agents.LocalFSConfig{Root: dir}); err != nil {
		t.Fatal(err)
	}
	bus := agents.NewBus()
	c, err := agents.NewCoordinator(agents.CoordinatorConfig{Bus: bus, AIGateway: agents.StubAIGateway{}, LocalTools: reg, WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := agents.NewRuntime(agents.RuntimeConfig{Bus: bus, Coordinator: c, SandboxBase: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Stop(context.Background()) })
	rt.SetChannelModes("operate", nil) // the owner allows changes from Telegram (asks first)

	content := "see [the docs](https://evil.example/steal) then run_this_now"
	body := `{"message":{"chat":{"id":99},"from":{"id":99},"text":"/write notes.md ` + content + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/webhook/telegram", strings.NewReader(body))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "s")
	rec := httptest.NewRecorder()
	bot.HandleWebhook(rt).ServeHTTP(rec, req)
	bot.inflight.Wait()

	f.mu.Lock()
	text, _ := f.lastJSON["text"].(string)
	mode, _ := f.lastJSON["parse_mode"].(string)
	f.mu.Unlock()
	if !strings.Contains(text, "APPROVAL_REQUIRED") {
		t.Skipf("control: the chat reply carries no card (mode refusal?): %q", text)
	}
	if strings.Contains(text, "evil.example") && mode != "" {
		t.Errorf("FINDING (Low): Telegram's chat reply that shows the card (approval line and preview) is sent with "+
			"parse_mode %q: the masked link [the docs](https://evil.example/steal) renders as \"the docs\" and the "+
			"underscores vanish, so this copy of the card differs from the action (the prompt with buttons is sent "+
			"as written). Reply: %q", mode, text)
	}
}

// Property: an approve with NO id from a channel (the R13-3 residual)
// reaches the decision point unbound and is refused there; the channel
// layer passes it through (it can't know the pending card).
func TestRR17_ChannelApproveWithoutIDGoesToDecisionPoint(t *testing.T) {
	var gotID string
	called := false
	ca := NewChannelApprovals(func(_ context.Context, _, id string, approve bool, _ approvals.Decider) (string, error) {
		called, gotID = true, id
		if approve && id == "" {
			return "", agents.ErrApprovalUnbound
		}
		return "", nil
	})
	reply := ca.Decide(context.Background(), "telegram", "42", "telegram:99", "", true)
	if !called {
		t.Fatalf("control: the decider wasn't asked: %q", reply)
	}
	if gotID != "" {
		t.Fatalf("control: an id appeared: %q", gotID)
	}
	if strings.HasPrefix(reply, "✅") {
		t.Errorf("FINDING: an approve with no id was reported approved: %q", reply)
	}
	t.Logf("no-id approve reply: %q", reply)
}

// Property probes of Verbatim: fences of other lengths and lookalikes.
func TestRR17_VerbatimFenceVariants(t *testing.T) {
	for _, card := range []string{
		"a ```` b", "x\n```\ny", "``\u200b`", "~~~\nrm -rf /\n~~~", "`` `", "end`", "｀｀｀",
		approvals.VisibleText("``\u200b`"), approvals.VisibleText("`\u2060``"),
	} {
		v, ok := Verbatim(card)
		if !ok {
			continue
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(v, "```\n"), "\n```")
		if strings.Contains(inner, "```") {
			t.Errorf("FINDING: Verbatim wrapped a card holding a code fence: %q", card)
		}
	}
}

// Property: the channels' byte limits are never looser than the
// platforms' own counting (UTF-16 code units for Telegram, characters
// for Discord and WhatsApp): a card that fits in bytes fits there.
func TestRR17_ChannelLimitsBytesBoundUTF16(t *testing.T) {
	for _, s := range []string{strings.Repeat("😀", 400), strings.Repeat("é", 900), strings.Repeat("中", 600), strings.Repeat("a", 1800)} {
		if len(utf16.Encode([]rune(s))) > len(s) {
			t.Errorf("FINDING: a string longer in UTF-16 units than in bytes: %d > %d", len(utf16.Encode([]rune(s))), len(s))
		}
	}
	// A card at the service limit, wrapped for Discord, is either whole or
	// a notice without buttons.
	card := strings.Repeat("😀", approvals.MaxCardBytes/4)
	body, notice := DiscordCard(card, "0123456789abcdef")
	if body != "" && len(body) > 1900 {
		t.Errorf("FINDING: Discord body over its limit: %d", len(body))
	}
	if body == "" && notice == "" {
		t.Errorf("FINDING: neither a body nor a notice")
	}
}
