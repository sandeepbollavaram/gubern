package api

import (
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

// File-triggered L4 automations (E6 stage 2). Each scheduler tick compares
// a signature of each automation's watched files (names, sizes and
// modification times; autonomy.WatchSnapshot) with the last one seen. A
// change starts the automation's task, through the same slot claim as a
// webhook (at most one run a minute), the emergency stop, the holder check
// and the grant's expiry and revocation. Nothing about the change reaches
// the model: the task is the one the person approved.
//
// Loops: changes made while the automation's own run is going don't
// trigger it again; the baseline is re-taken when the run ends. A server
// start takes a baseline and never triggers by itself.

type fileWatchState struct {
	mu      sync.Mutex
	sig     map[string]string // grant → last signature
	running map[string]bool   // grant → a run it started is going
}

func (s *Server) fileWatch() *fileWatchState {
	s.fileWatchOnce.Do(func() {
		s.fileWatchSt = &fileWatchState{sig: map[string]string{}, running: map[string]bool{}}
	})
	return s.fileWatchSt
}

// fileTick checks every active file automation once. The caller has
// already checked the emergency stop.
func (s *Server) fileTick() {
	if s.autonomy == nil || s.events == nil || s.agentRuntime == nil {
		return
	}
	grants, err := s.autonomy.FileTriggers()
	if err != nil {
		s.log.Warn("autonomy: reading file automations failed", "err", err)
		return
	}
	st := s.fileWatch()
	seen := map[string]bool{}
	for _, g := range grants {
		seen[g.ID] = true
		if !s.grantHolderActive(g) || g.Workspace == "" {
			continue
		}
		sig, err := autonomy.WatchSignature(g.Workspace, g.Watch)
		if err != nil {
			continue // a link, a too-large tree, no repository: nothing runs
		}
		st.mu.Lock()
		prev, had := st.sig[g.ID]
		running := st.running[g.ID]
		if !had || running {
			if !running {
				st.sig[g.ID] = sig // first look: the baseline, no run
			}
			st.mu.Unlock()
			continue
		}
		if prev == sig {
			st.mu.Unlock()
			continue
		}
		slot := time.Now().Unix() / 60
		claimed, cerr := s.autonomy.ClaimSlot(g.ID, slot)
		if cerr != nil || !claimed {
			st.mu.Unlock()
			continue // already ran this minute: the change is seen again next tick
		}
		st.running[g.ID] = true
		st.sig[g.ID] = sig
		st.mu.Unlock()
		s.audit(g.PrincipalID, "autonomy."+g.Trigger+".triggered", "grant:"+g.ID, map[string]any{"slot": slot, "watch": g.Watch})
		go func(g autonomy.Record, slot int64) {
			s.runScheduled(g, slot, 1)
			after, _ := autonomy.WatchSignature(g.Workspace, g.Watch)
			st.mu.Lock()
			st.sig[g.ID] = after // the run's own changes don't trigger it again
			st.running[g.ID] = false
			st.mu.Unlock()
		}(g, slot)
	}
	// Forget automations that ended.
	st.mu.Lock()
	for id := range st.sig {
		if !seen[id] && !st.running[id] {
			delete(st.sig, id)
		}
	}
	st.mu.Unlock()
}
