package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
)

// grantHolderActive reports whether the person behind grant g may still
// start runs: an active principal holding agents:run (E3 round 3, R3-4).
// Disabling an account, or taking away its agents:run, stops the
// unattended work it authorised on the next trigger or tick, the same as
// it stops its keys. With no identity store (old single-key setups) the
// grant alone decides, as before; an identity store that can't find or
// read the principal refuses.
func (s *Server) grantHolderActive(g autonomy.Record) bool {
	return s.principalCanRun(g.PrincipalID)
}

// principalCanRun reports whether principal is active and holds agents:run.
// With no identity store the answer is yes (single-key setups).
func (s *Server) principalCanRun(principal string) bool {
	if s.identity == nil {
		return true
	}
	sub, err := s.identity.Subject(principal)
	if err != nil {
		return false
	}
	return authz.Decide(sub, authz.AgentsRun, nil, time.Now()).Allow
}

// L4 Continuous (owner decision Q-4): scheduled runs of a person's L4
// grant. Each run is its own event-log run (its identity and history),
// under the grant's envelope; each schedule slot runs at most once (claimed
// in the store before it starts), so a restart or a second tick never
// repeats a slot's side effects; a run that failed cleanly is retried up to
// the grant's limit, an interrupted one never; the emergency stop,
// revocation and expiry stop everything at once; failures are audited and
// notified.

// RunAutonomySchedules runs the scheduler until ctx ends.
func (s *Server) RunAutonomySchedules(ctx context.Context, every time.Duration) {
	if s.autonomy == nil {
		return
	}
	if err := s.autonomy.InterruptRunning(); err != nil {
		s.log.Warn("autonomy: marking interrupted scheduled runs failed", "err", err)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.scheduleTick()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// scheduleTick starts the slots that are due.
func (s *Server) scheduleTick() {
	if s.autonomy == nil || s.events == nil || s.agentRuntime == nil {
		return
	}
	if st, ok := s.agentRuntime.(EmergencyStopper); ok && st.EmergencyState().Stopped {
		return // nothing starts during an emergency stop
	}
	s.fileTick() // file automations (E6 stage 2)
	slots, due, err := s.autonomy.Due()
	if err != nil {
		s.log.Warn("autonomy: reading schedules failed", "err", err)
		return
	}
	for _, g := range due {
		if !s.grantHolderActive(g) {
			continue // a disabled person's schedule doesn't run (R3-4)
		}
		slot := slots[g.ID]
		claimed, err := s.autonomy.ClaimSlot(g.ID, slot)
		if err != nil {
			continue
		}
		attempt := 1
		if !claimed {
			ok, rerr := s.autonomy.Retry(g.ID, slot, g.Retries)
			if rerr != nil || !ok {
				continue // ran, running, interrupted, or out of retries
			}
			attempt = 0 // the store counted it
		}
		go s.runScheduled(g, slot, attempt)
	}
}

// runScheduled runs one slot of grant g and records its outcome.
func (s *Server) runScheduled(g autonomy.Record, slot int64, _ int) {
	// Checked again here, at the moment the run would start: the person may
	// have been disabled between the tick (or the trigger) and now.
	if !s.grantHolderActive(g) {
		s.finishScheduled(g, slot, "", "failed", "the person who granted it is disabled or can no longer run agents")
		return
	}
	idem := fmt.Sprintf("sched-%s-%d-%d", g.ID, slot, time.Now().UnixNano())
	run, runCtx, _, err := s.events.StartRun(context.Background(), g.SessionID, g.PrincipalID, idem)
	if err != nil {
		_ = s.autonomy.FinishSlot(g.ID, slot, "", "failed", "starting the run failed")
		return
	}
	ctx := agentevents.WithSink(runCtx, func(ev agentevents.Event) { _, _ = s.events.Append(run.ID, ev) })
	ctx = agentevents.WithRunID(ctx, run.ID)
	ctx = s.withAutonomy(ctx, resolvedAutonomy{Level: agentevents.LevelL4, Intent: agentevents.ModeOperate, Source: "grant", Grant: &g})
	_ = s.events.SetTitle(run.ID, "Scheduled: "+g.Task)
	s.audit(g.PrincipalID, "autonomy.schedule.started", "grant:"+g.ID, map[string]any{"slot": slot, "run": run.ID})
	ch, err := s.agentRuntime.Submit(ctx, "/agent "+g.Task, g.SessionID)
	if err != nil {
		s.events.Finish(run.ID, eventlog.StatusFailed)
		s.finishScheduled(g, slot, run.ID, "failed", err.Error())
		return
	}
	for range ch { //nolint:revive // the text arrives as events
	}
	status := eventlog.StatusDone
	if runCtx.Err() != nil {
		status = eventlog.StatusCancelled
	}
	s.events.Finish(run.ID, status)
	final := status
	if r, err := s.events.Get(run.ID); err == nil {
		final = r.Status
	}
	if final == eventlog.StatusDone {
		s.finishScheduled(g, slot, run.ID, "done", "")
		return
	}
	s.finishScheduled(g, slot, run.ID, "failed", "the run ended "+final)
}

func (s *Server) finishScheduled(g autonomy.Record, slot int64, runID, status, why string) {
	_ = s.autonomy.FinishSlot(g.ID, slot, runID, status, why)
	s.audit(g.PrincipalID, "autonomy.schedule."+status, "grant:"+g.ID, map[string]any{"slot": slot, "run": runID, "reason": why})
	if status != "done" && s.notifier != nil {
		_ = s.notifier("Gubern: a scheduled run failed",
			fmt.Sprintf("The L4 schedule %s (%s) failed: %s. Run %s.", g.ID, truncateTitle(g.Task), why, runID))
	}
}

func truncateTitle(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}
