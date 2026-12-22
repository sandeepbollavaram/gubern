package api

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// MessageHit is one chat message matching a search.
type MessageHit struct {
	SessionID string
	Role      string
	Content   string
	At        time.Time
}

// messageSearcher is implemented by runtimes with a searchable conversation
// store (full-text over every message).
type messageSearcher interface {
	SearchMessages(query string) ([]MessageHit, error)
}

type chatHit struct {
	SessionID string    `json:"session_id"`
	Title     string    `json:"title"`
	Role      string    `json:"role"`
	Snippet   string    `json:"snippet"`
	At        time.Time `json:"at"`
}

type approvalHit struct {
	ID          string    `json:"id"`
	SessionID   string    `json:"session_id"`
	Tool        string    `json:"tool"`
	Risk        string    `json:"risk"`
	Status      string    `json:"status"`
	Description string    `json:"description"`
	Command     string    `json:"command,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// handleSearch serves GET /api/search?q=: chats (full text, one hit per
// conversation, newest first) and approvals (tool, description, command),
// each filtered by what the caller may read. PC files have their own
// search (/api/files/search), which the clients call alongside.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < 2 {
		http.Error(w, "q needs at least 2 characters", http.StatusBadRequest)
		return
	}
	chats := []chatHit{}
	if ms, ok := s.agentRuntime.(messageSearcher); ok && s.agentRuntime != nil {
		titles := map[string]string{}
		for _, ss := range s.agentRuntime.ListSessions() {
			titles[ss.SessionID] = ss.Summary
		}
		hits, err := ms.SearchMessages(q)
		if err != nil {
			s.log.Warn("chat search failed", "err", err)
		}
		seen := map[string]bool{}
		for _, h := range hits {
			if seen[h.SessionID] || !s.canAccess(r, authz.SessionsRead, resSession, h.SessionID) {
				continue
			}
			seen[h.SessionID] = true
			chats = append(chats, chatHit{SessionID: h.SessionID, Title: titles[h.SessionID], Role: h.Role, Snippet: snippet(h.Content, q), At: h.At})
			if len(chats) >= 30 {
				break
			}
		}
	}
	apps := []approvalHit{}
	if s.approvalStore != nil && s.holds(r, authz.ApprovalsRead) {
		list, err := s.approvalStore.List(approvals.Filter{Limit: 500})
		if err == nil {
			needle := strings.ToLower(q)
			for _, a := range list {
				hay := strings.ToLower(a.Tool + " " + a.Description + " " + a.Command)
				if !strings.Contains(hay, needle) || !s.canAccess(r, authz.ApprovalsRead, resSession, a.SessionID) {
					continue
				}
				apps = append(apps, approvalHit{ID: a.ID, SessionID: a.SessionID, Tool: a.Tool, Risk: a.Risk, Status: string(a.Status), Description: a.Description, Command: a.Command, CreatedAt: a.CreatedAt})
				if len(apps) >= 30 {
					break
				}
			}
			sort.SliceStable(apps, func(i, j int) bool { return apps[i].CreatedAt.After(apps[j].CreatedAt) })
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"query": q, "chats": chats, "approvals": apps})
}

// snippet is about 140 characters of text around the first match of q.
func snippet(text, q string) string {
	text = strings.Join(strings.Fields(text), " ")
	low, needle := strings.ToLower(text), strings.ToLower(q)
	at := strings.Index(low, needle)
	if at < 0 {
		// Full-text matched a word form; show the start.
		at = 0
	}
	from := max(0, at-50)
	to := min(len(text), at+len(needle)+90)
	for from > 0 && !utf8Start(text[from]) {
		from--
	}
	for to < len(text) && !utf8Start(text[to]) {
		to++
	}
	out := text[from:to]
	if from > 0 {
		out = "…" + out
	}
	if to < len(text) {
		out += "…"
	}
	return out
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
