package api

import (
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Chat modes (R3). The server keeps each chat's mode and enforces it in the
// agents package (agents.ModeAllows): Ask runs no tools, Assist only reads,
// Operate may change things behind approvals. A request may switch its
// chat's mode; it is remembered for the chat's later messages.

type chatModes struct {
	mu   sync.Mutex
	byID map[string]string
	def  string
}

// SetDefaultChatMode sets the mode a new chat starts in (decision D-R3a).
// Unset, chats start in Operate, as before R3.
func (s *Server) SetDefaultChatMode(mode string) {
	if agentevents.ValidMode(mode) {
		s.modes.mu.Lock()
		s.modes.def = mode
		s.modes.mu.Unlock()
	}
}

// chatMode resolves a chat's mode: the requested one (remembered from now
// on), else what the chat had, else the default. ok is false for an
// unknown mode.
func (s *Server) chatMode(sessionID, requested string) (string, bool) {
	s.modes.mu.Lock()
	defer s.modes.mu.Unlock()
	if s.modes.byID == nil {
		s.modes.byID = map[string]string{}
	}
	if requested != "" {
		if !agentevents.ValidMode(requested) {
			return "", false
		}
		s.modes.byID[sessionID] = requested
		return requested, true
	}
	if m, ok := s.modes.byID[sessionID]; ok {
		return m, true
	}
	if s.modes.def != "" {
		return s.modes.def, true
	}
	// Decision D17: Assist (autonomy level L1) is the initial default.
	return agentevents.ModeAssist, true
}
