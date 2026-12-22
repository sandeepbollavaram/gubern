package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Emergency stop (decisions D12 and D42, R3 G-17). While Gubern is stopped:
//   - a new chat message gets a short notice and starts nothing;
//   - an agent run that is already going takes no further step and runs no
//     side-effecting tool (its model turn is refused at the next step);
//   - the direct path (slash commands, channels) refuses side effects.
//
// The API layer also cancels every live run and rejects every pending
// approval when the stop starts. The state survives a restart (it is saved
// next to the other switches): nothing resumes until a person releases it.

// ErrHalted: Gubern is in emergency stop.
var ErrHalted = errors.New("agents: Gubern is in emergency stop; nothing runs until a person releases it")

// HaltState describes an emergency stop.
type HaltState struct {
	Stopped bool      `json:"stopped"`
	By      string    `json:"by,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at,omitempty"`
}

type haltSwitch struct {
	mu    sync.RWMutex
	state HaltState
	path  string // where the state is saved ("" = memory only)
	// onHalt runs when a stop starts: resources that act on their own
	// (browser sessions) are stopped, not just refused new work.
	onHalt []func(reason string)
}

// OnHalt registers fn to run whenever an emergency stop starts.
func (c *Coordinator) OnHalt(fn func(reason string)) {
	c.halt.mu.Lock()
	defer c.halt.mu.Unlock()
	c.halt.onHalt = append(c.halt.onHalt, fn)
}

// SetHaltFile makes the emergency-stop state durable at path and loads it: a
// stop that was on when the process ended is still on.
func (c *Coordinator) SetHaltFile(path string) error {
	c.halt.mu.Lock()
	defer c.halt.mu.Unlock()
	c.halt.path = path
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		// Unreadable: fail safe, stopped.
		c.halt.state = HaltState{Stopped: true, By: "gubern", Reason: "the emergency-stop state couldn't be read: " + err.Error(), At: time.Now()}
		return err
	}
	var st HaltState
	if err := json.Unmarshal(b, &st); err != nil {
		c.halt.state = HaltState{Stopped: true, By: "gubern", Reason: "the emergency-stop state is invalid", At: time.Now()}
		return fmt.Errorf("agents: emergency-stop state: %w", err)
	}
	c.halt.state = st
	return nil
}

// Halt starts an emergency stop.
func (c *Coordinator) Halt(by, reason string) error {
	err := c.setHalt(HaltState{Stopped: true, By: by, Reason: reason, At: time.Now().UTC()})
	c.halt.mu.RLock()
	hooks := append([]func(string){}, c.halt.onHalt...)
	c.halt.mu.RUnlock()
	for _, fn := range hooks {
		fn(reason)
	}
	return err
}

// Release ends an emergency stop.
func (c *Coordinator) Release(by string) error {
	return c.setHalt(HaltState{Stopped: false, By: by, At: time.Now().UTC()})
}

func (c *Coordinator) setHalt(st HaltState) error {
	c.halt.mu.Lock()
	defer c.halt.mu.Unlock()
	c.halt.state = st
	if c.halt.path == "" {
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.halt.path), 0o700); err != nil {
		return err
	}
	tmp := c.halt.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.halt.path)
}

// Halted reports whether Gubern is in emergency stop.
func (c *Coordinator) Halted() bool {
	c.halt.mu.RLock()
	defer c.halt.mu.RUnlock()
	return c.halt.state.Stopped
}

// HaltState returns the current emergency-stop state.
func (c *Coordinator) HaltState() HaltState {
	c.halt.mu.RLock()
	defer c.halt.mu.RUnlock()
	return c.halt.state
}

// haltNotice is the reply to a message while stopped.
func (c *Coordinator) haltNotice() string {
	st := c.HaltState()
	msg := "⛔ Gubern is in emergency stop"
	if st.By != "" {
		msg += " (started by " + st.By + ")"
	}
	return msg + ". Nothing runs until a person releases it at the computer."
}
