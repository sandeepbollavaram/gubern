package messaging

// Re-review 18 (independent, fresh context): the channel shown-record
// (R13-3, R14-7) and the verbatim code block (R13-1).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// FINDING candidate (Low): for Discord the shown-record's place is the
// bot as a whole ("discord"), not the approval channel the card was
// posted to. A /approve id:<id> slash command from any other channel or
// a DM (an interaction's channel_id isn't even read) passes the check,
// although the whole card was never shown there (R14-7 made Telegram's
// place the chat and WhatsApp's the number).
func TestRR18_DiscordApproveFromAnotherChannelPassesShownCheck(t *testing.T) {
	bot, err := NewDiscordBot(DiscordConfig{PublicKey: strings.Repeat("ab", 32), BotToken: "t", ApprovalChannel: "c-approvals",
		AllowedUsers: []string{"u1"}, BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	var decided []string
	ca := NewChannelApprovals(func(_ context.Context, _, id string, approve bool, d approvals.Decider) (string, error) {
		if approve {
			decided = append(decided, id+"@"+d.Channel)
		}
		return "ok", nil
	}).WithDiscord(bot)
	const id = "0123456789abcdef"
	ca.markShown("discord", id) // the card went whole to the approval channel

	var in discordInteraction
	raw := `{"type":2,"channel_id":"dm-elsewhere","user":{"id":"u1"},"data":{"name":"approve","options":[{"name":"id","value":"` + id + `"}]}}`
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	reply := bot.command(context.Background(), nil, in, "u1")
	if len(decided) == 1 {
		t.Errorf("FINDING (Low): a Discord /approve from channel %q (not the approval channel %q, where the card was "+
			"shown) approved %s: the shown-record's place for Discord is the whole bot; reply=%v",
			"dm-elsewhere", "c-approvals", id, reply)
	}
}

// Property: no card text breaks out of the verbatim code block: any run of
// three backticks is refused (sent as a notice without buttons), and
// shorter runs, tildes, look-alike backticks and escaped zero-width
// characters stay inside the block.
func TestRR18_VerbatimHasNoBreakout(t *testing.T) {
	for _, card := range []string{
		"a ``` b", "````", "x\n```\ny", "``" + "`", " ```js", "~~~\nfoo\n~~~", "``\u200b`", "｀｀｀",
		"ends with ``", "`` starts", "back\\\n", "``\n`",
	} {
		shown := approvals.VisibleText(card)
		v, ok := Verbatim(shown)
		if strings.Contains(shown, "```") {
			if ok {
				t.Errorf("FINDING: a card holding a fence was wrapped: %q", shown)
			}
			continue
		}
		if !ok {
			continue
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(v, "```\n"), "\n```")
		if strings.Contains(inner, "```") || inner != shown {
			t.Errorf("FINDING: the wrapped card can close its block early or changed: %q -> %q", shown, v)
		}
		// The block's closing fence must be on its own line.
		if !strings.HasSuffix(v, "\n```") {
			t.Errorf("FINDING: closing fence not on its own line: %q", v)
		}
	}
}
