package api

// Re-review 18 (independent, fresh context): text-stream exits that cut a
// card. The non-streaming POST /api/agents/submit collects the reply up to
// maxAgentResponseBytes and then cuts it mid-chunk, with nothing in the
// response saying so.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// chunkRuntime streams the given chunks.
type chunkRuntime struct {
	stubRuntime
	chunks []string
}

func (r chunkRuntime) Submit(context.Context, string, string) (<-chan string, error) {
	ch := make(chan string, len(r.chunks))
	for _, c := range r.chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}

// FINDING candidate (Low): a reply over the cap is cut silently, inside an
// approval card: the approval line (bindable, with its id) survives and
// its preview is cut, and the JSON response carries no sign of the cut.
func TestRR18_NonStreamingSubmitCutsCardSilently(t *testing.T) {
	card := "[APPROVAL_REQUIRED|HIGH RISK|run_terminal] run: ./deploy.sh (action 0123456789abcdef)\n" +
		"$ ./deploy.sh\n" + strings.Repeat("│ step\n", 40) + "│ rm -rf /srv/data   <- the line that matters\n"
	filler := strings.Repeat("x", maxAgentResponseBytes-200) + "\n" // model text or command output before the card
	addr := newAgentTestServer(t, chunkRuntime{chunks: []string{filler, card}})

	resp, err := http.Post("http://"+addr+"/api/agents/submit", "application/json", strings.NewReader(`{"message":"go","session_id":"s18"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	got, _ := raw["response"].(string)
	if !strings.Contains(got, "(action 0123456789abcdef)") {
		t.Skipf("control: the approval line didn't survive the cap (len %d)", len(got))
	}
	if strings.Contains(got, "rm -rf /srv/data") {
		return // whole
	}
	_, flagged := raw["truncated"]
	if !flagged && resp.Header.Get("X-Gubern-Truncated") == "" {
		t.Errorf("FINDING (Low): the non-streaming reply was cut at %d bytes inside an approval card: the bindable "+
			"approval line survived, its preview's last lines didn't, and the response says nothing about the cut "+
			"(keys %v). Tail: %q", len(got), keys(raw), got[len(got)-120:])
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
