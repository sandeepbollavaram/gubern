package nodes

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// The control plane's side: the node registry, the one-time enrolment codes
// and the calls waiting for or running on a node.

// Timings. A node polls continuously; one not heard from for offlineAfter is
// offline.
const (
	codeLife     = 10 * time.Minute
	offlineAfter = 15 * time.Second
	resultSlack  = 30 * time.Second
	checkEvery   = 200 * time.Millisecond
	maxCommand   = 8 << 10
	// maxEnded is how many given-up calls per node are remembered, so a late
	// result for one is recorded, and nothing else a node sends is.
	maxEnded       = 64
	defaultTimeout = 30
	maxTimeout     = 600
)

// Errors a dispatched call can end with.
var (
	ErrUnknownNode = errors.New("nodes: no such node")
	ErrOffline     = errors.New("nodes: the node isn't connected; nothing was sent")
	ErrStopped     = errors.New("nodes: the emergency stop is on")
	ErrRevoked     = errors.New("nodes: the node was revoked")
	// ErrUnknownOutcome means the node got the call and no result came back:
	// it may have run. It is never sent again.
	ErrUnknownOutcome = errors.New("nodes: the node received the command but didn't report back; it may or may not have run, and it won't be retried")
	ErrCode           = errors.New("nodes: invalid, used or expired code")
)

// Node is an enrolled machine.
type Node struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	PrincipalID string     `json:"principal_id"`
	KeyID       string     `json:"key_id"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

// View is a node as it is listed.
type View struct {
	Node
	Online   bool       `json:"online"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}

// Result is what a node reports for a call.
type Result struct {
	// Status is "done" (the command ran to an exit), "refused" (the node's
	// checks rejected it) or "killed" (stopped or timed out).
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Sandbox  string `json:"sandbox,omitempty"`
}

// Message is the answer to a node's poll.
type Message struct {
	Version int `json:"version"`
	// Type is "idle", "execute", "cancel", "stop" or "revoked".
	Type   string       `json:"type"`
	Grant  *SignedGrant `json:"grant,omitempty"`
	Cancel []string     `json:"cancel,omitempty"`
}

type pending struct {
	id          string
	signed      SignedGrant
	delivered   bool
	deliveredAt time.Time
	done        chan outcome // buffered 1
}

type outcome struct {
	res Result
	err error
}

type nodeState struct {
	lastSeen time.Time
	calls    []*pending
	cancels  []string
	// ended lists delivered calls that ended without a result.
	ended []string
	wake  chan struct{} // buffered 1
}

type code struct {
	name    string
	expires time.Time
}

// Hub is the control plane's node service.
type Hub struct {
	dir     string
	cluster string
	stopped func() bool
	key     ed25519.PrivateKey

	// record writes an audit entry; nil records nothing (tests).
	record Recorder

	mu    sync.Mutex
	nodes map[string]*Node
	state map[string]*nodeState
	codes map[string]code // SHA-256 of the code
	now   func() time.Time
}

// File names in the hub's folder, which is Gubern's protected state folder:
// agent and PC-file tools can neither read nor change it (D18).
const (
	registryFile = "nodes.json"
	keyFile      = "node-grant.key"
)

// Recorder writes one audit entry and reports whether it is durable.
type Recorder func(ctx context.Context, action, resource string, detail map[string]any) error

// ErrNotRecorded means the call's audit entry couldn't be written, so
// nothing was sent (D19).
var ErrNotRecorded = errors.New("nodes: the audit log can't be written, so the command was not sent")

// SetRecorder sets where dispatches are recorded. Call it before use.
func (h *Hub) SetRecorder(r Recorder) { h.record = r }

// Open loads (or creates) the registry and the grant signing key in dir.
// stopped reports the emergency stop; nil means never stopped.
func Open(dir, cluster string, stopped func() bool) (*Hub, error) {
	if cluster == "" {
		return nil, errors.New("nodes: a cluster name is required")
	}
	if stopped == nil {
		stopped = func() bool { return false }
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("nodes: %w", err)
	}
	h := &Hub{dir: dir, cluster: cluster, stopped: stopped, nodes: map[string]*Node{}, state: map[string]*nodeState{}, codes: map[string]code{}, now: time.Now}
	keyPath := filepath.Join(dir, keyFile)
	raw, err := os.ReadFile(keyPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, fmt.Errorf("nodes: %w", err)
		}
		// Private from the moment it exists (E10R2-5), then checked like a
		// key read back would be.
		if err := writePrivate(keyPath, []byte(hex.EncodeToString(seed))); err != nil {
			return nil, fmt.Errorf("nodes: writing the grant key: %w", err)
		}
		if err := checkPrivate(keyPath); err != nil {
			_ = os.Remove(keyPath)
			return nil, err
		}
		h.key = ed25519.NewKeyFromSeed(seed)
	case err != nil:
		return nil, fmt.Errorf("nodes: reading the grant key: %w", err)
	default:
		// Whoever can read it can make grants every node obeys.
		if err := checkPrivate(keyPath); err != nil {
			return nil, err
		}
		seed, derr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if derr != nil || len(seed) != ed25519.SeedSize {
			// Never replaced silently: every node pins it.
			return nil, errors.New("nodes: the grant key file is damaged")
		}
		h.key = ed25519.NewKeyFromSeed(seed)
	}
	data, err := os.ReadFile(filepath.Join(dir, registryFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("nodes: reading the registry: %w", err)
	}
	if len(data) > 0 {
		var list []Node
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, fmt.Errorf("nodes: the registry is damaged: %w", err)
		}
		for i := range list {
			h.nodes[list[i].ID] = &list[i]
		}
	}
	return h, nil
}

// PublicKey is what nodes pin.
func (h *Hub) PublicKey() ed25519.PublicKey { return h.key.Public().(ed25519.PublicKey) }

// Cluster is the cluster name grants carry.
func (h *Hub) Cluster() string { return h.cluster }

func randomID(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("nodes: %w", err)
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

// NewNodeID returns an id for a node being enrolled.
func NewNodeID() (string, error) {
	id, err := randomID(8)
	return "n-" + id, err
}

// ValidName checks a node's display name: it appears on approval cards.
func ValidName(name string) error {
	if name == "" || len(name) > 40 {
		return errors.New("nodes: the name must be 1 to 40 characters")
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return errors.New("nodes: the name may use letters, digits, '-', '_' and '.'")
		}
	}
	return nil
}

// NewCode makes a one-time enrolment code for a node to be called name.
func (h *Hub) NewCode(name string) (string, time.Time, error) {
	if err := ValidName(name); err != nil {
		return "", time.Time{}, err
	}
	c, err := randomID(15)
	if err != nil {
		return "", time.Time{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	for k, v := range h.codes {
		if !now.Before(v.expires) {
			delete(h.codes, k)
		}
	}
	for _, n := range h.nodes {
		if n.RevokedAt == nil && strings.EqualFold(n.Name, name) {
			return "", time.Time{}, fmt.Errorf("nodes: a node named %q already exists", name)
		}
	}
	if len(h.codes) >= 10 {
		return "", time.Time{}, errors.New("nodes: too many unused codes; wait for them to expire")
	}
	exp := now.Add(codeLife)
	h.codes[codeKey(c)] = code{name: name, expires: exp}
	return c, exp, nil
}

func codeKey(c string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(c))))
	return hex.EncodeToString(sum[:])
}

// RedeemCode uses a code once and returns the name it was made for.
func (h *Hub) RedeemCode(c string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	want := codeKey(c)
	for k, v := range h.codes {
		if subtle.ConstantTimeCompare([]byte(k), []byte(want)) == 1 {
			delete(h.codes, k)
			if !h.now().Before(v.expires) {
				break
			}
			return v.name, nil
		}
	}
	return "", ErrCode
}

// Add registers an enrolled node.
func (h *Hub) Add(n Node) error {
	if err := ValidName(n.Name); err != nil {
		return err
	}
	if n.ID == "" || n.PrincipalID == "" || n.KeyID == "" {
		return errors.New("nodes: incomplete node")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, x := range h.nodes {
		if x.ID == n.ID || (x.RevokedAt == nil && (strings.EqualFold(x.Name, n.Name) || x.PrincipalID == n.PrincipalID)) {
			return fmt.Errorf("nodes: a node named %q already exists", n.Name)
		}
	}
	n.CreatedAt, n.RevokedAt = h.now(), nil
	h.nodes[n.ID] = &n
	if err := h.save(); err != nil {
		delete(h.nodes, n.ID)
		return err
	}
	return nil
}

// save writes the registry atomically. Callers hold h.mu.
func (h *Hub) save() error {
	list := make([]Node, 0, len(h.nodes))
	for _, n := range h.nodes {
		list = append(list, *n)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(h.dir, registryFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("nodes: writing the registry: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(h.dir, registryFile)); err != nil {
		return fmt.Errorf("nodes: writing the registry: %w", err)
	}
	return nil
}

// List returns every node, revoked ones included, by name.
func (h *Hub) List() []View {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []View{}
	for _, n := range h.nodes {
		v := View{Node: *n}
		if st := h.state[n.ID]; st != nil && !st.lastSeen.IsZero() {
			seen := st.lastSeen
			v.LastSeen = &seen
			v.Online = n.RevokedAt == nil && h.now().Sub(seen) < offlineAfter
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Find returns the active node with this id, or this name.
func (h *Hub) Find(idOrName string) (Node, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.nodes[idOrName]; n != nil && n.RevokedAt == nil {
		return *n, nil
	}
	for _, n := range h.nodes {
		if n.RevokedAt == nil && strings.EqualFold(n.Name, idOrName) {
			return *n, nil
		}
	}
	return Node{}, ErrUnknownNode
}

// ByPrincipal returns the active node a principal is.
func (h *Hub) ByPrincipal(principal string) (Node, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range h.nodes {
		if n.RevokedAt == nil && n.PrincipalID == principal {
			return *n, true
		}
	}
	return Node{}, false
}

// Revoke ends a node: its calls fail at once and its next poll tells it so.
// It takes effect even when it can't be saved, and the error then says so.
func (h *Hub) Revoke(id string) (Node, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[id]
	if n == nil || n.RevokedAt != nil {
		return Node{}, ErrUnknownNode
	}
	now := h.now()
	n.RevokedAt = &now
	if st := h.state[id]; st != nil {
		h.failAll(st, ErrRevoked)
		wake(st)
	}
	// Removing a node only narrows, so a failed save never undoes it.
	if err := h.save(); err != nil {
		return *n, err
	}
	return *n, nil
}

// stateOf returns a node's live state. Callers hold h.mu.
func (h *Hub) stateOf(id string) *nodeState {
	st := h.state[id]
	if st == nil {
		st = &nodeState{wake: make(chan struct{}, 1)}
		h.state[id] = st
	}
	return st
}

func wake(st *nodeState) {
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

// failAll ends every call of a node. A delivered one may have run, so its
// error says so. Callers hold h.mu.
func (h *Hub) failAll(st *nodeState, why error) {
	for _, p := range st.calls {
		err := why
		if p.delivered {
			err = fmt.Errorf("%w; %w", why, ErrUnknownOutcome)
			st.noteEnded(p.id)
		}
		p.done <- outcome{err: err}
	}
	st.calls, st.cancels = nil, nil
}

// noteEnded remembers a delivered call that ended without a result. Callers
// hold h.mu.
func (st *nodeState) noteEnded(id string) {
	st.ended = append(st.ended, id)
	if len(st.ended) > maxEnded {
		st.ended = st.ended[len(st.ended)-maxEnded:]
	}
}

// remove drops one call. Callers hold h.mu.
func remove(st *nodeState, p *pending) bool {
	for i, x := range st.calls {
		if x == p {
			st.calls = append(st.calls[:i], st.calls[i+1:]...)
			return true
		}
	}
	return false
}

// Dispatch sends one approved call to a node and waits for its result. The
// caller has had a person approve exactly this call on this node. It is sent
// at most once.
func (h *Hub) Dispatch(ctx context.Context, nodeID string, c Call) (_ Result, err error) {
	if c.Command == "" || len(c.Command) > maxCommand || strings.ContainsRune(c.Command, 0) {
		return Result{}, errors.New("nodes: the command is empty or too long")
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = defaultTimeout
	}
	c.TimeoutSeconds = min(c.TimeoutSeconds, maxTimeout)
	if h.stopped() {
		return Result{}, ErrStopped
	}
	id, err := randomID(16)
	if err != nil {
		return Result{}, err
	}
	var p *pending
	// Whatever ends this call without a result is recorded, so a dispatch
	// record never stands alone.
	defer func() {
		if err == nil {
			return
		}
		action := "node.call.not_sent"
		if p != nil {
			h.mu.Lock()
			if p.delivered {
				action = "node.call.unknown"
			}
			h.mu.Unlock()
		}
		h.note(action, nodeID, id, err)
	}()
	// ready is the node's state when a call can be queued for it now.
	ready := func() (*nodeState, error) {
		n := h.nodes[nodeID]
		if n == nil {
			return nil, ErrUnknownNode
		}
		if n.RevokedAt != nil {
			return nil, ErrRevoked
		}
		st := h.stateOf(nodeID)
		if st.lastSeen.IsZero() || h.now().Sub(st.lastSeen) >= offlineAfter {
			return nil, ErrOffline
		}
		return st, nil
	}
	h.mu.Lock()
	_, err = ready()
	h.mu.Unlock()
	if err != nil {
		return Result{}, err
	}
	// Recorded before it is queued, so no command reaches a node without a
	// durable entry linking the approval's session, the grant and the node.
	if h.record != nil {
		detail := map[string]any{"grant": id, "call_sha256": c.Hash()}
		if session := ProvenanceFrom(ctx); session != "" {
			detail["session"] = session
		}
		if rerr := h.record(ctx, "node.call.dispatch", "node:"+nodeID, detail); rerr != nil {
			return Result{}, fmt.Errorf("%w: %v", ErrNotRecorded, rerr)
		}
	}

	h.mu.Lock()
	st, err := ready()
	if err != nil {
		h.mu.Unlock()
		return Result{}, err
	}
	now := h.now()
	signed, err := Sign(h.key, Grant{
		Version: ProtocolVersion, Cluster: h.cluster, ID: id, Node: nodeID, CallHash: c.Hash(), Call: c,
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(MaxGrantLife).UnixMilli(),
	})
	if err != nil {
		h.mu.Unlock()
		return Result{}, err
	}
	p = &pending{id: id, signed: signed, done: make(chan outcome, 1)}
	st.calls = append(st.calls, p)
	wake(st)
	h.mu.Unlock()

	limit := now.Add(time.Duration(c.TimeoutSeconds)*time.Second + resultSlack)
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	// give up ends the wait: a call the node has is cancelled there, and its
	// outcome is unknown.
	give := func(why error) (Result, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !remove(st, p) {
			o := <-p.done // it ended meanwhile
			return o.res, o.err
		}
		if p.delivered {
			st.noteEnded(p.id)
			st.cancels = append(st.cancels, p.id)
			wake(st)
			return Result{}, fmt.Errorf("%w; %w", why, ErrUnknownOutcome)
		}
		return Result{}, why
	}
	for {
		select {
		case o := <-p.done:
			return o.res, o.err
		case <-ctx.Done():
			return give(ctx.Err())
		case <-tick.C:
			if h.stopped() {
				return give(ErrStopped)
			}
			t := h.now()
			h.mu.Lock()
			seen := st.lastSeen
			h.mu.Unlock()
			if t.Sub(seen) >= offlineAfter {
				return give(ErrOffline)
			}
			if t.After(limit) {
				return give(errors.New("nodes: no result in time"))
			}
		}
	}
}

// note records how a call ended when no result did. Best effort: the
// dispatch, if there was one, is already on record.
func (h *Hub) note(action, nodeID, grant string, why error) {
	if h.record == nil {
		return
	}
	_ = h.record(context.Background(), action, "node:"+nodeID, map[string]any{"grant": grant, "reason": why.Error()})
}

// Liveness is what a credential check found.
type Liveness int

const (
	// Live: the node's key and identity still stand.
	Live Liveness = iota
	// Gone: definitely revoked or disabled. The node's calls end and it is
	// told "revoked".
	Gone
	// Unknown: the check couldn't tell (the store was busy or failed). No
	// call is handed out, and nothing is revoked: the node asks again
	// (E10R2-3: a failed lookup used to look like a revocation).
	Unknown
)

// Check is a credential check for Poll.
type Check func() Liveness

// AliveBool adapts a yes/no check: false means Gone.
func AliveBool(f func() bool) Check {
	return func() Liveness {
		if f() {
			return Live
		}
		return Gone
	}
}

// Poll answers one poll from an enrolled node, waiting up to hold for
// something to say. The caller has authenticated the node; checks, when
// given, say whether that credential still stands, and are asked again before
// a call is handed out (a poll is held for seconds). They run without the
// hub's lock, which every node shares: a slow identity store must not delay
// another node's poll or its stop (E10R2-2).
func (h *Hub) Poll(ctx context.Context, nodeID string, hold time.Duration, checks ...Check) Message {
	msg := func(t string) Message { return Message{Version: ProtocolVersion, Type: t} }
	deadline := time.NewTimer(hold)
	defer deadline.Stop()
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		stopped := h.stopped()
		h.mu.Lock()
		n := h.nodes[nodeID]
		if n == nil || n.RevokedAt != nil {
			h.mu.Unlock()
			return msg("revoked")
		}
		st := h.stateOf(nodeID)
		st.lastSeen = h.now()
		if stopped {
			h.failAll(st, ErrStopped)
			h.mu.Unlock()
			return msg("stop")
		}
		if len(st.cancels) > 0 {
			m := msg("cancel")
			m.Cancel, st.cancels = st.cancels, nil
			h.mu.Unlock()
			return m
		}
		var next *pending
		for _, p := range st.calls {
			if !p.delivered {
				next = p
				break
			}
		}
		if next != nil {
			if len(checks) > 0 {
				h.mu.Unlock()
				live := Live
				for _, c := range checks {
					if live = c(); live != Live {
						break
					}
				}
				h.mu.Lock()
				// Everything may have changed while the lock was free: read
				// it all again, and hand out only the call that was checked.
				n = h.nodes[nodeID]
				if n == nil || n.RevokedAt != nil {
					h.mu.Unlock()
					return msg("revoked")
				}
				st = h.stateOf(nodeID)
				if live == Gone {
					h.failAll(st, ErrRevoked)
					h.mu.Unlock()
					return msg("revoked")
				}
				if live == Unknown || next.delivered || !slices.Contains(st.calls, next) {
					// Not now: wait for the next tick and look again.
					h.mu.Unlock()
					if !h.waitTick(ctx, deadline.C, tick.C, nil) {
						return msg("idle")
					}
					continue
				}
			}
			// Read again here, with the lock held: it may have changed since
			// this turn began.
			if h.stopped() {
				h.failAll(st, ErrStopped)
				h.mu.Unlock()
				return msg("stop")
			}
			next.delivered, next.deliveredAt = true, h.now()
			m := msg("execute")
			signed := next.signed
			m.Grant = &signed
			h.mu.Unlock()
			return m
		}
		wakeCh := st.wake
		h.mu.Unlock()
		if !h.waitTick(ctx, deadline.C, tick.C, wakeCh) {
			return msg("idle")
		}
	}
}

// waitTick waits for the poll's next look: a wake, a tick, or (false) the
// end of the poll.
func (h *Hub) waitTick(ctx context.Context, deadline, tick <-chan time.Time, wake <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-deadline:
		return false
	case <-wake:
	case <-tick:
	}
	return true
}

// Complete records a node's result for a call that was delivered to it.
func (h *Hub) Complete(nodeID, grantID string, r Result) error {
	switch r.Status {
	case "done", "refused", "killed":
	default:
		return errors.New("nodes: unknown result status")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil || n.RevokedAt != nil {
		return ErrRevoked
	}
	st := h.stateOf(nodeID)
	st.lastSeen = h.now()
	for _, p := range st.calls {
		if p.id == grantID && p.delivered {
			remove(st, p)
			p.done <- outcome{res: r}
			return nil
		}
	}
	// A late result for a call this node really had, once. Anything else a
	// node sends is not worth a record (E10 review, E10-1).
	for i, id := range st.ended {
		if id == grantID {
			st.ended = append(st.ended[:i], st.ended[i+1:]...)
			return ErrNoCall
		}
	}
	return ErrBadCall
}

// ErrNoCall means a result arrived for a call nobody is waiting for any more
// (stopped, revoked or given up). ErrBadCall means a result for no call of
// this node's.
var (
	ErrNoCall  = errors.New("nodes: this call is no longer waiting for a result")
	ErrBadCall = errors.New("nodes: no such call for this node")
)

type provenanceKey struct{}

// WithProvenance names the chat session a dispatch comes from, for its record.
func WithProvenance(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, provenanceKey{}, session)
}

// ProvenanceFrom is the session set by WithProvenance, or "".
func ProvenanceFrom(ctx context.Context) string {
	s, _ := ctx.Value(provenanceKey{}).(string)
	return s
}
