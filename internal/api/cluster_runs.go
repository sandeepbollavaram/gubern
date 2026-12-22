package api

// Runs across a cluster (Track P.3): logged runs are recorded in the
// replicated run registry through these hooks, and a run whose node died is
// continued here with ResumeDetached.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
)

// RunHooks lets the cluster record logged runs.
type RunHooks struct {
	Started  func(ctx context.Context, runID, session, principal, message string)
	Finished func(ctx context.Context, runID, status string)
	// ClaimManual must succeed before a person resumes an interrupted run
	// here: the cluster may already have resumed it on another node.
	ClaimManual func(ctx context.Context, runID string) error
}

var runHooksMu sync.RWMutex

// SetRunHooks registers the run hooks (cluster mode).
func (s *Server) SetRunHooks(h RunHooks) {
	runHooksMu.Lock()
	s.runHooks = h
	runHooksMu.Unlock()
}

func (s *Server) hooks() RunHooks {
	runHooksMu.RLock()
	defer runHooksMu.RUnlock()
	return s.runHooks
}

func (s *Server) runStarted(runID, session, principal, message string) {
	if h := s.hooks(); h.Started != nil {
		go h.Started(context.Background(), runID, session, principal, message)
	}
}

func (s *Server) runFinished(runID, status string) {
	// Browser sessions follow their run: cancelled or failed runs close
	// them; a normal end leaves them for the conversation's next run.
	if s.browser != nil {
		s.browser.RunEnded(runID, status)
	}
	if h := s.hooks(); h.Finished != nil {
		go h.Finished(context.Background(), runID, status)
	}
}

// ResumeDetached continues, on this node, a run whose node left the cluster:
// a new run in the same session starts from the replicated checkpoint, as a
// manual resume would (recorded steps are not re-run, an in-flight side
// effect is never repeated, and an approval decided while the run moved is
// used once). Nobody is watching yet, so the usual detach grace applies.
func (s *Server) ResumeDetached(ctx context.Context, oldRunID, principal string, checkpoint []byte) (string, error) {
	if s.events == nil || s.agentRuntime == nil {
		return "", errors.New("api: runs can't be resumed here (no event log or agent runtime)")
	}
	var cp resumableCheckpoint
	if err := json.Unmarshal(checkpoint, &cp); err != nil || cp.Task == "" || cp.Session == "" {
		return "", errors.New("api: the run's checkpoint is unreadable")
	}
	// A takeover runs work in the recorded person's name, so the same rules
	// as any run they start apply: nothing new during the emergency stop,
	// and only for a person who is still active and may run agents (E3
	// round 4, R4-4). It runs at the chat's stored level, capped by the
	// person's own (never the node's, never higher).
	if st, ok := s.agentRuntime.(EmergencyStopper); ok && st.EmergencyState().Stopped {
		return "", errors.New("api: an emergency stop is on; the run isn't resumed")
	}
	if !s.principalCanRun(principal) {
		s.audit("system", "run.resume_refused", oldRunID, map[string]any{"session": cp.Session, "reason": "principal disabled or without agents:run"})
		return "", errors.New("api: the run's person is disabled or can no longer run agents")
	}
	auto := s.capToPerson(principal, s.storedAutonomy(principal, cp.Session))
	run, runCtx, _, err := s.events.StartRun(context.WithoutCancel(ctx), cp.Session, principal, "")
	if err != nil {
		return "", err
	}
	rctx := agentevents.WithSink(runCtx, func(ev agentevents.Event) {
		_, _ = s.events.Append(run.ID, ev)
	})
	rctx = agentevents.WithRunID(rctx, run.ID)
	rctx = agentevents.WithResume(rctx, oldRunID)
	rctx = s.withAutonomy(rctx, auto)
	if cp.Workspace != "" {
		rctx = agentevents.WithWorkspace(rctx, cp.Workspace)
	}
	message := cp.message()
	ch, err := s.agentRuntime.Submit(rctx, message, cp.Session)
	if err != nil {
		s.events.Finish(run.ID, eventlog.StatusFailed)
		return "", err
	}
	_ = s.events.SetTitle(run.ID, message)
	s.audit("system", "run.resumed_from_node", oldRunID, map[string]any{"session": cp.Session, "new_run": run.ID})
	s.runStarted(run.ID, cp.Session, principal, message)
	go func() {
		for range ch { //nolint:revive // the text arrives as events
		}
		status := eventlog.StatusDone
		if runCtx.Err() != nil {
			status = eventlog.StatusCancelled
		}
		s.events.Finish(run.ID, status)
		s.runFinished(run.ID, status)
	}()
	return run.ID, nil
}
