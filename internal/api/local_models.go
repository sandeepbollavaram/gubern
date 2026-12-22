package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/models"
)

// LocalModels manages the local model server's models (E5a stage 2):
// listing, and requests to pull or remove that always open an approval.
type LocalModels interface {
	List(ctx context.Context) (list any, server string, err error)
	// Request opens the approval for pulling (remove=false) or removing a
	// model and returns its id; the action runs only once it is approved.
	Request(ctx context.Context, name, session string, remove bool) (approvalID string, err error)
}

// SetLocalModels wires /api/models/local.
func (s *Server) SetLocalModels(l LocalModels) { s.localModels = l }

// handleLocalModels serves GET /api/models/local.
func (s *Server) handleLocalModels(w http.ResponseWriter, r *http.Request) {
	if s.localModels == nil {
		http.Error(w, "no AI models are configured on this server", http.StatusServiceUnavailable)
		return
	}
	list, server, err := s.localModels.List(r.Context())
	if errors.Is(err, models.ErrNoLocalServer) {
		s.writeJSON(w, http.StatusOK, map[string]any{"models": []any{}, "server": "", "note": err.Error()})
		return
	}
	if err != nil {
		// A stopped local server is a normal state, not a failure of this
		// page: say so (the list is empty because nothing answered).
		s.writeJSON(w, http.StatusOK, map[string]any{"models": []any{}, "server": server,
			"note": "The local model server at " + server + " isn't answering, so its models can't be listed. Start it and refresh."})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"models": list, "server": server})
}

// handleLocalModelRequest serves POST /api/models/local/pull and
// /api/models/local/remove {"model": name}: it opens a HIGH-risk approval
// in a session the caller owns. Nothing is downloaded or deleted here.
func (s *Server) handleLocalModelRequest(remove bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.localModels == nil {
			http.Error(w, "no AI models are configured on this server", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil || req.Model == "" {
			http.Error(w, `body must be {"model": "<name>"}`, http.StatusBadRequest)
			return
		}
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		session := "models-local-" + hex.EncodeToString(b)
		s.recordOwner(r, resSession, session)
		id, err := s.localModels.Request(r.Context(), req.Model, session, remove)
		switch {
		case errors.Is(err, models.ErrBadLocalName):
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "reason": "bad-model-name"})
			return
		case errors.Is(err, models.ErrNoLocalServer):
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "reason": "no-local-server"})
			return
		case err != nil:
			http.Error(w, "the approval couldn't be opened", http.StatusServiceUnavailable)
			return
		}
		s.writeJSON(w, http.StatusAccepted, map[string]any{"approval_id": id, "session_id": session})
	}
}

// handleHardware serves GET /api/models/hardware: measured numbers, and
// recommendations labelled estimates (G-MOD-4).
func (s *Server) handleHardware(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, models.MeasureHardware(time.Now()))
}
