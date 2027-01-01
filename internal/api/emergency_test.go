package api

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// stopRuntime is a runtime with an emergency stop.
type stopRuntime struct {
	multiRuntime
	mu    sync.Mutex
	state EmergencyState
}

func (s *stopRuntime) EmergencyStop(by, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = EmergencyState{Stopped: true, By: by, Reason: reason, At: time.Now()}
	return nil
}

func (s *stopRuntime) EmergencyRelease(by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = EmergencyState{By: by, At: time.Now()}
	return nil
}

func (s *stopRuntime) EmergencyState() EmergencyState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// R3 G-17: anyone who may decide approvals can stop (a phone included);
// only a person at the PC holding system:manage can release; a viewer can
// do neither.
func TestEmergencyStop_WhoMayStopAndRelease(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	_, ownerKey := f.principal(t, authz.Person, "owner")
	_, viewerKey := f.principal(t, authz.Person, "viewer")
	_, p := f.pair(t, ownerKey, `{"purpose":"device","label":"phone"}`)
	_, phone := f.redeem(t, p.Code)

	if rec := f.do(http.MethodPost, "/api/emergency-stop", viewerKey, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer stop = %d", rec.Code)
	}
	rec := f.do(http.MethodPost, "/api/emergency-stop", phone.Secret, `{"reason":"it's deleting things"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("phone stop = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		State EmergencyState `json:"state"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.State.Stopped || out.State.Reason != "it's deleting things" {
		t.Fatalf("state = %+v", out.State)
	}
	if rec := f.do(http.MethodPost, "/api/emergency-stop/release", phone.Secret, ``); rec.Code != http.StatusForbidden {
		t.Fatalf("phone release = %d (must be at the PC)", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/emergency-stop/release", viewerKey, ``); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer release = %d", rec.Code)
	}
	if !rt.EmergencyState().Stopped {
		t.Fatal("a refused release released the stop")
	}
	if rec := f.atPCDo(t, http.MethodPost, "/api/emergency-stop/release", ownerKey, ``); rec.Code != http.StatusOK {
		t.Fatalf("owner release = %d %s", rec.Code, rec.Body)
	}
	if rt.EmergencyState().Stopped {
		t.Fatal("still stopped after the owner released it")
	}
	if rec := f.do(http.MethodGet, "/api/emergency-stop", viewerKey, ``); rec.Code != http.StatusOK {
		t.Fatalf("viewer read = %d", rec.Code)
	}
}
