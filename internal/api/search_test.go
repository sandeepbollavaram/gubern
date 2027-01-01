package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// searchRuntime finds "deploy" in both people's sessions.
type searchRuntime struct{ multiRuntime }

func (searchRuntime) SearchMessages(q string) ([]MessageHit, error) {
	if !strings.Contains("deploy", strings.ToLower(q)) {
		return nil, nil
	}
	now := time.Now()
	return []MessageHit{
		{SessionID: "sa", Role: "user", Content: "please deploy the api tonight", At: now},
		{SessionID: "sa", Role: "agent", Content: "deploy finished", At: now.Add(-time.Minute)},
		{SessionID: "sb", Role: "user", Content: "deploy bob's secret project", At: now},
	}, nil
}

// Search everywhere: one hit per conversation, only what the caller may read.
func TestSearch_ChatsAreScopedToTheCaller(t *testing.T) {
	f := newAuthzFixture(t)
	f.s.SetAgentRuntime(searchRuntime{})
	ada, adaKey := f.principal(t, authz.Person, "operator")
	bob, _ := f.principal(t, authz.Person, "operator")
	if _, err := f.st.Claim("session", "sa", ada); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Claim("session", "sb", bob); err != nil {
		t.Fatal(err)
	}
	rec := f.do(http.MethodGet, "/api/search?q=deploy", adaKey, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("search = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Chats []chatHit `json:"chats"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Chats) != 1 || out.Chats[0].SessionID != "sa" || !strings.Contains(out.Chats[0].Snippet, "deploy the api") {
		t.Fatalf("ada's results = %+v; want her one conversation, never bob's", out.Chats)
	}
	if rec := f.do(http.MethodGet, "/api/search?q=d", adaKey, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("one-letter query = %d", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/search?q=deploy", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous search = %d", rec.Code)
	}
}

func TestSnippet_AroundTheMatch(t *testing.T) {
	long := strings.Repeat("filler ", 40) + "the BUDGET was approved " + strings.Repeat("tail ", 40)
	s := snippet(long, "budget")
	if !strings.Contains(s, "BUDGET was approved") || !strings.HasPrefix(s, "…") || !strings.HasSuffix(s, "…") || len(s) > 200 {
		t.Fatalf("snippet = %q", s)
	}
	if got := snippet("héllo wörld déploy now", "déploy"); !strings.Contains(got, "déploy") {
		t.Fatalf("utf-8 snippet = %q", got)
	}
}
