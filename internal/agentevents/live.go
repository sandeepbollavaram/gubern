package agentevents

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"
)

// The step a tool is running as, so a command can stream its output to the
// clients while it runs (live terminal). Set by whoever emitted the step's
// tool_start.

type stepKey struct{}

type step struct{ session, id string }

// WithStep returns ctx carrying the session and step id of a running tool.
func WithStep(ctx context.Context, session, stepID string) context.Context {
	return context.WithValue(ctx, stepKey{}, step{session, stepID})
}

// Live limits: updates at most every LiveEvery (or once LiveChunk bytes
// wait), and no more than LiveMax bytes per step; the rest arrives with
// tool_end and in the session history.
const (
	LiveEvery = 250 * time.Millisecond
	LiveChunk = 2 << 10
	LiveMax   = 64 << 10
)

// LiveWriter streams what is written to it as tool_output events for the
// step in ctx. It returns nil when there's no sink or no step, so callers
// can skip it. Close flushes the rest.
func LiveWriter(ctx context.Context) *Live {
	st, ok := ctx.Value(stepKey{}).(step)
	if !ok || SinkFrom(ctx) == nil {
		return nil
	}
	return &Live{ctx: ctx, st: st}
}

// Live is an io.Writer that batches output into tool_output events.
type Live struct {
	ctx  context.Context
	st   step
	mu   sync.Mutex
	buf  []byte
	sent int
	last time.Time
	done bool
}

func (l *Live) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done || l.sent >= LiveMax {
		return len(p), nil
	}
	l.buf = append(l.buf, p...)
	if len(l.buf) >= LiveChunk || time.Since(l.last) >= LiveEvery {
		l.flush()
	}
	return len(p), nil
}

// Close sends what's left and stops.
func (l *Live) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flush()
	l.done = true
	return nil
}

func (l *Live) flush() {
	if len(l.buf) == 0 || l.sent >= LiveMax {
		l.buf = l.buf[:0]
		return
	}
	n := len(l.buf)
	if room := LiveMax - l.sent; n > room {
		n = room
	}
	// Don't split a UTF-8 character across events.
	for n > 0 && n < len(l.buf) && !utf8.RuneStart(l.buf[n]) {
		n--
	}
	chunk := string(l.buf[:n])
	l.buf = append(l.buf[:0], l.buf[n:]...)
	l.sent += n
	l.last = time.Now()
	Emit(l.ctx, Event{Type: ToolOutput, SessionID: l.st.session, StepID: l.st.id, Text: chunk})
}
