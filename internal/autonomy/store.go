// Package autonomy keeps autonomy levels and authorization envelopes
// durably (owner decision Q-4; D17, D42): each chat's level and interaction
// intent, each person's default level, per-channel levels, the L3 and L4
// grants a person creates, and the history of L4 scheduled runs. It stores
// and validates; enforcement is in internal/agents (levelGate) and the API.
package autonomy

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

// Limits on envelopes: never unbounded.
const (
	MaxL3Window   = 4 * time.Hour       // an L3 grant lives at most this long
	MaxL4Window   = 30 * 24 * time.Hour // an L4 schedule lives at most this long (renewable)
	MinInterval   = 15                  // minutes between L4 runs, at least
	MaxTokens     = 1_000_000
	MaxStepsLimit = 20
	MaxDepthLimit = 3
	MaxFanout     = 8
	MaxRetries    = 3
	MaxTaskLen    = 4000
)

// Errors.
var (
	ErrNotFound     = errors.New("autonomy: not found")
	ErrRevoked      = errors.New("autonomy: the grant was revoked")
	ErrExpired      = errors.New("autonomy: the grant has expired")
	ErrHolder       = errors.New("autonomy: the grant's person is disabled or can no longer run agents")
	ErrUsed         = errors.New("autonomy: the grant was already used (an L3 grant authorizes one run)")
	ErrInvalid      = errors.New("autonomy: invalid grant")
	ErrMismatch     = errors.New("autonomy: the run doesn't match its grant (task, session or person)")
	ErrLevel        = errors.New("autonomy: unknown autonomy level")
	ErrNotSchedule  = errors.New("autonomy: not an L4 schedule")
	ErrBadIntent    = errors.New("autonomy: unknown interaction intent")
	ErrNoEventFeeds = errors.New("autonomy: event-triggered runs aren't available yet; use a schedule")
)

// Setting is a stored level (and, for a chat, its intent).
type Setting struct {
	Level     string    `json:"level"`
	Intent    string    `json:"intent,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

// Record is a stored grant with its life-cycle state.
type Record struct {
	agentevents.Grant
	CreatedAt   time.Time  `json:"created_at"`
	CreatedBy   string     `json:"created_by"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
	RevokedBy   string     `json:"revoked_by,omitempty"`
	MaxUses     int        `json:"max_uses"` // 1 for L3; 0 (unlimited until expiry) for L4
	Uses        int        `json:"uses"`
	IntervalMin int        `json:"interval_minutes,omitempty"`
	Retries     int        `json:"max_retries,omitempty"`
	TaskHash    string     `json:"task_hash"`
	// Cron is the schedule as a cron expression (E6), instead of an interval.
	Cron string `json:"cron,omitempty"`
	// Trigger is "webhook" for an automation started by its webhook, or
	// "file" for one started when files in its workspace change (E6).
	Trigger string `json:"trigger,omitempty"`
	// Watch is a file automation's path, relative to its workspace.
	Watch string `json:"watch,omitempty"`
	// HookToken is returned once, when a webhook automation is created;
	// only its hash is stored.
	HookToken string `json:"hook_token,omitempty"`
	hookHash  string
}

// State is the grant's state now: active, revoked, expired or used.
func (r Record) State(now time.Time) string {
	switch {
	case r.RevokedAt != nil:
		return "revoked"
	case !now.Before(r.ExpiresAt):
		return "expired"
	case r.MaxUses > 0 && r.Uses >= r.MaxUses:
		return "used"
	}
	return "active"
}

// SlotRun is one L4 scheduled run.
type SlotRun struct {
	GrantID    string     `json:"grant_id"`
	Slot       int64      `json:"slot"`
	RunID      string     `json:"run_id,omitempty"`
	Status     string     `json:"status"` // running, done, failed, skipped
	Attempts   int        `json:"attempts"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// Store is the durable autonomy store.
type Store struct {
	mu  sync.Mutex
	db  *sql.DB
	now func() time.Time
	// holder, when set, reports whether a grant's person may still run
	// agents (active, holding agents:run). A grant whose person can't is
	// refused at every check: disabling a person stops their in-flight
	// L3/L4 runs at the next step (E3 round 4, R4-3).
	holder atomic.Pointer[func(principal string) bool]
}

// SetHolderCheck installs the check on a grant's person. nil removes it.
func (s *Store) SetHolderCheck(fn func(principal string) bool) {
	if fn == nil {
		s.holder.Store(nil)
		return
	}
	s.holder.Store(&fn)
}

// holderOK reports whether principal may still use grants.
func (s *Store) holderOK(principal string) bool {
	fn := s.holder.Load()
	return fn == nil || (*fn)(principal)
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (
	kind       TEXT NOT NULL,
	key        TEXT NOT NULL,
	level      TEXT NOT NULL,
	intent     TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	updated_by TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (kind, key)
);
CREATE TABLE IF NOT EXISTS grants (
	id          TEXT PRIMARY KEY,
	level       TEXT NOT NULL,
	principal   TEXT NOT NULL,
	session_id  TEXT NOT NULL,
	data        TEXT NOT NULL,
	task_hash   TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	created_by  TEXT NOT NULL,
	expires_at  INTEGER NOT NULL,
	revoked_at  INTEGER,
	revoked_by  TEXT NOT NULL DEFAULT '',
	max_uses    INTEGER NOT NULL,
	uses        INTEGER NOT NULL DEFAULT 0,
	interval_min INTEGER NOT NULL DEFAULT 0,
	retries     INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS slot_runs (
	grant_id    TEXT NOT NULL,
	slot        INTEGER NOT NULL,
	run_id      TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL,
	attempts    INTEGER NOT NULL DEFAULT 0,
	started_at  INTEGER NOT NULL,
	finished_at INTEGER,
	error       TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (grant_id, slot)
);`

// Open opens (creating) the store at path.
func Open(path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("autonomy: open: %w", err)
	}
	_ = f.Close()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("autonomy: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("autonomy: schema: %w", err)
	}
	// E6 columns, added to stores made by earlier versions.
	for _, col := range []string{"cron TEXT NOT NULL DEFAULT ''", "hook_hash TEXT NOT NULL DEFAULT ''", "watch TEXT NOT NULL DEFAULT ''"} {
		if err := addColumn(db, "grants", col); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("autonomy: schema: %w", err)
		}
	}
	return &Store{db: db, now: time.Now}, nil
}

// addColumn adds def to table unless the column exists.
func addColumn(db *sql.DB, table, def string) error {
	name, _, _ := strings.Cut(def, " ")
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid, notnull, pk int
		var n, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &n, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if n == name {
			return nil
		}
	}
	_ = rows.Close()
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + def)
	return err
}

// Close closes the store.
func (s *Store) Close() error { return s.db.Close() }

// ValidLevel reports whether level is one of L0–L4.
func ValidLevel(level string) bool {
	switch level {
	case agentevents.LevelL0, agentevents.LevelL1, agentevents.LevelL2, agentevents.LevelL3, agentevents.LevelL4:
		return true
	}
	return false
}

// Rank orders levels (L0 lowest); -1 for unknown.
func Rank(level string) int {
	if !ValidLevel(level) {
		return -1
	}
	return int(level[1] - '0')
}

// --- settings ---------------------------------------------------------------

// Setting kinds.
const (
	KindSession = "session"
	KindUser    = "user"
	KindChannel = "channel"
)

// Set stores a level (L0–L2 only: L3 and L4 exist only as grants) and
// returns what was there before.
func (s *Store) Set(kind, key, level, intent, by string) (Setting, bool, error) {
	if Rank(level) < 0 || Rank(level) > 2 {
		return Setting{}, false, fmt.Errorf("%w: %q (L3 and L4 need a grant)", ErrLevel, level)
	}
	if intent != "" && !agentevents.ValidMode(intent) {
		return Setting{}, false, ErrBadIntent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, had, err := s.getLocked(kind, key)
	if err != nil {
		return Setting{}, false, err
	}
	_, err = s.db.Exec(`INSERT INTO settings (kind, key, level, intent, updated_at, updated_by) VALUES (?,?,?,?,?,?)
		ON CONFLICT(kind, key) DO UPDATE SET level = excluded.level, intent = excluded.intent, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		kind, key, level, intent, s.now().UnixMilli(), by)
	return prev, had, err
}

// Get returns a stored level.
func (s *Store) Get(kind, key string) (Setting, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(kind, key)
}

func (s *Store) getLocked(kind, key string) (Setting, bool, error) {
	var st Setting
	var at int64
	err := s.db.QueryRow(`SELECT level, intent, updated_at, updated_by FROM settings WHERE kind = ? AND key = ?`, kind, key).
		Scan(&st.Level, &st.Intent, &at, &st.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return Setting{}, false, nil
	}
	if err != nil {
		return Setting{}, false, err
	}
	st.UpdatedAt = time.UnixMilli(at)
	// A value this binary doesn't know never grants anything: it reads
	// as the default (L1), the lowest acting level.
	if !ValidLevel(st.Level) || Rank(st.Level) > 2 {
		st.Level = agentevents.LevelL1
	}
	if st.Intent != "" && !agentevents.ValidMode(st.Intent) {
		st.Intent = ""
	}
	return st, true, nil
}

// --- grants -----------------------------------------------------------------

// GrantRequest is what a person asks for. KnownTool reports whether a tool
// name exists (the caller passes the agents registry).
type GrantRequest struct {
	agentevents.Grant
	Window      time.Duration
	IntervalMin int
	MaxRetries  int
	// EventSource is "webhook" for an automation started by its webhook,
	// "file" for one started when Watch changes, or "" for a schedule
	// (Interval or Cron).
	EventSource string
	// Watch is the path a file automation watches, relative to the grant's
	// workspace (ValidWatch).
	Watch string
	// Cron schedules it by a cron expression instead of an interval.
	Cron string
}

// TaskHash is the hash a run's task must match.
func TaskHash(task string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(task)))
	return hex.EncodeToString(sum[:])
}

// Validate checks a grant request against the hard limits.
func Validate(req GrantRequest, knownTool func(string) bool) error {
	g := req.Grant
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrInvalid, why) }
	switch {
	case req.EventSource != "" && req.EventSource != "webhook" && req.EventSource != "file" && req.EventSource != "git":
		return ErrNoEventFeeds
	case (req.EventSource == "file" || req.EventSource == "git") && g.Workspace == "":
		return bad("a file or git automation needs a workspace")
	case req.EventSource == "file" && ValidWatch(req.Watch) != nil:
		return ValidWatch(req.Watch)
	case req.EventSource == "git" && ValidBranch(req.Watch) != nil:
		return ValidBranch(req.Watch)
	case req.EventSource != "file" && req.EventSource != "git" && req.Watch != "":
		return bad("watch is only for a file or git automation")
	case g.Level == agentevents.LevelL3 && (req.EventSource != "" || req.Cron != ""):
		return bad("an L3 grant has no schedule or trigger")
	case g.Level != agentevents.LevelL3 && g.Level != agentevents.LevelL4:
		return bad("level must be L3 or L4")
	case g.SessionID == "" || g.PrincipalID == "":
		return bad("session and person are required")
	case strings.TrimSpace(g.Task) == "" || len(g.Task) > MaxTaskLen:
		return bad("a task of 1–4000 characters is required")
	case len(g.Operations) == 0 || len(g.Operations) > 64:
		return bad("list the operations it may run (1–64)")
	case g.Network != "on" && g.Network != "off":
		return bad(`network must be "on" or "off"`)
	case g.TokenBudget < 1000 || g.TokenBudget > MaxTokens:
		return bad("token budget must be 1,000–1,000,000")
	case g.MaxSteps < 1 || g.MaxSteps > MaxStepsLimit:
		return bad("max steps must be 1–20")
	case g.MaxDepth < 0 || g.MaxDepth > MaxDepthLimit:
		return bad("max delegation depth must be 0–3")
	case g.MaxFanout < 0 || g.MaxFanout > MaxFanout:
		return bad("max fan-out must be 0–8")
	case req.Window <= 0:
		return bad("a time limit is required")
	case g.Level == agentevents.LevelL3 && req.Window > MaxL3Window:
		return bad("an L3 grant lasts at most 4 hours")
	case g.Level == agentevents.LevelL4 && req.Window > MaxL4Window:
		return bad("an L4 schedule lasts at most 30 days (renewable)")
	case g.Level == agentevents.LevelL4 && countTriggers(req) != 1:
		return bad("an L4 automation has exactly one of: an interval, a cron expression, a webhook, a file watch")
	case g.Level == agentevents.LevelL4 && req.Cron == "" && req.EventSource == "" && req.IntervalMin < MinInterval:
		return bad("an L4 schedule runs at most every 15 minutes")
	case g.Level == agentevents.LevelL3 && req.IntervalMin != 0:
		return bad("an L3 grant has no schedule")
	case req.MaxRetries < 0 || req.MaxRetries > MaxRetries:
		return bad("retries must be 0–3")
	}
	for _, op := range g.Operations {
		if knownTool != nil && !knownTool(op) {
			return bad("unknown operation " + op)
		}
	}
	for _, c := range g.Commands {
		if strings.TrimSpace(c) == "" || len(c) > 500 {
			return bad("pre-authorized commands must be 1–500 characters")
		}
	}
	if req.Cron != "" {
		if _, err := ParseCron(req.Cron); err != nil {
			return bad(err.Error())
		}
	}
	return nil
}

func countTriggers(req GrantRequest) int {
	n := 0
	if req.IntervalMin > 0 {
		n++
	}
	if req.Cron != "" {
		n++
	}
	if req.EventSource == "webhook" || req.EventSource == "file" || req.EventSource == "git" {
		n++
	}
	return n
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "g-" + hex.EncodeToString(b), nil
}

// CreateGrant stores a validated grant.
func (s *Store) CreateGrant(req GrantRequest, createdBy string, knownTool func(string) bool) (Record, error) {
	if err := Validate(req, knownTool); err != nil {
		return Record{}, err
	}
	id, err := newID()
	if err != nil {
		return Record{}, err
	}
	now := s.now()
	g := req.Grant
	g.ID, g.Task, g.ExpiresAt = id, strings.TrimSpace(g.Task), now.Add(req.Window)
	maxUses := 1
	if g.Level == agentevents.LevelL4 {
		maxUses = 0
	}
	data, err := json.Marshal(g)
	if err != nil {
		return Record{}, err
	}
	cronExpr, token, hookHash := "", "", ""
	if req.Cron != "" {
		c, _ := ParseCron(req.Cron)
		cronExpr = c.String()
	}
	if req.EventSource == "webhook" {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return Record{}, err
		}
		token = "gh_" + hex.EncodeToString(b)
		hookHash = hashToken(token)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	watch := ""
	switch req.EventSource {
	case "file":
		watch = filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(req.Watch))))
	case "git":
		watch = GitWatchPrefix + req.Watch // a branch (ValidBranch)
	}
	if _, err := s.db.Exec(`INSERT INTO grants (id, level, principal, session_id, data, task_hash, created_at, created_by, expires_at, max_uses, interval_min, retries, cron, hook_hash, watch)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, g.Level, g.PrincipalID, g.SessionID, string(data), TaskHash(g.Task),
		now.UnixMilli(), createdBy, g.ExpiresAt.UnixMilli(), maxUses, req.IntervalMin, req.MaxRetries, cronExpr, hookHash, watch); err != nil {
		return Record{}, fmt.Errorf("autonomy: create grant: %w", err)
	}
	r, err := s.grantLocked(id)
	r.HookToken = token // shown once
	return r, err
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

const grantCols = `data, task_hash, created_at, created_by, expires_at, revoked_at, revoked_by, max_uses, uses, interval_min, retries, cron, hook_hash, watch`

func scanGrant(sc interface{ Scan(...any) error }) (Record, error) {
	var r Record
	var data string
	var created, expires int64
	var revoked sql.NullInt64
	if err := sc.Scan(&data, &r.TaskHash, &created, &r.CreatedBy, &expires, &revoked, &r.RevokedBy, &r.MaxUses, &r.Uses, &r.IntervalMin, &r.Retries, &r.Cron, &r.hookHash, &r.Watch); err != nil {
		return Record{}, err
	}
	if r.hookHash != "" {
		r.Trigger = "webhook"
	}
	if r.Watch != "" {
		r.Trigger = "file"
		if strings.HasPrefix(r.Watch, GitWatchPrefix) {
			r.Trigger = "git"
		}
	}
	if err := json.Unmarshal([]byte(data), &r.Grant); err != nil {
		return Record{}, err
	}
	// The row's columns are authoritative over the JSON copy.
	r.CreatedAt, r.ExpiresAt = time.UnixMilli(created), time.UnixMilli(expires)
	if revoked.Valid {
		t := time.UnixMilli(revoked.Int64)
		r.RevokedAt = &t
	}
	return r, nil
}

func (s *Store) grantLocked(id string) (Record, error) {
	r, err := scanGrant(s.db.QueryRow(`SELECT `+grantCols+` FROM grants WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	return r, err
}

// GetGrant returns a grant.
func (s *Store) GetGrant(id string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grantLocked(id)
}

// Grants lists a person's grants (all of them when principal is ""), newest first.
func (s *Store) Grants(principal string) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, args := `SELECT `+grantCols+` FROM grants`, []any{}
	if principal != "" {
		q += ` WHERE principal = ?`
		args = append(args, principal)
	}
	rows, err := s.db.Query(q+` ORDER BY created_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Record
	for rows.Next() {
		r, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CheckGrant reports whether a grant still authorizes (revocation and
// expiry take effect at the next step of a running run).
func (s *Store) CheckGrant(id string) error {
	r, err := s.GetGrant(id)
	if err != nil {
		return err
	}
	switch r.State(s.now()) {
	case "revoked":
		return ErrRevoked
	case "expired":
		return ErrExpired
	}
	if !s.holderOK(r.PrincipalID) {
		return ErrHolder
	}
	return nil
}

// UseGrant claims a grant for one run: it must be active, belong to the
// person and the chat, and the task must be exactly the authorized one. An
// L3 grant is used once (a replayed run is refused).
func (s *Store) UseGrant(id, principal, session, task string) (Record, error) {
	if !s.holderOK(principal) {
		return Record{}, ErrHolder
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.grantLocked(id)
	if err != nil {
		return Record{}, err
	}
	switch r.State(s.now()) {
	case "revoked":
		return Record{}, ErrRevoked
	case "expired":
		return Record{}, ErrExpired
	case "used":
		return Record{}, ErrUsed
	}
	if r.PrincipalID != principal || r.SessionID != session || r.TaskHash != TaskHash(task) {
		return Record{}, ErrMismatch
	}
	res, err := s.db.Exec(`UPDATE grants SET uses = uses + 1 WHERE id = ? AND revoked_at IS NULL AND (max_uses = 0 OR uses < max_uses)`, id)
	if err != nil {
		return Record{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Record{}, ErrUsed
	}
	return s.grantLocked(id)
}

// Revoke ends a grant now. Revoking an ended grant is a no-op.
func (s *Store) Revoke(id, by string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.grantLocked(id); err != nil {
		return Record{}, err
	}
	if _, err := s.db.Exec(`UPDATE grants SET revoked_at = ?, revoked_by = ? WHERE id = ? AND revoked_at IS NULL`, s.now().UnixMilli(), by, id); err != nil {
		return Record{}, err
	}
	return s.grantLocked(id)
}

// RevokeWorkspace ends every grant for work in dir, as told by same (two
// spellings can be one folder), and reports how many it ended.
func (s *Store) RevokeWorkspace(same func(dir string) bool, by string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT ` + grantCols + ` FROM grants WHERE revoked_at IS NULL`)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		r, err := scanGrant(rows)
		if err != nil {
			_ = rows.Close()
			return 0, err
		}
		if r.Workspace != "" && same(r.Workspace) {
			ids = append(ids, r.ID)
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for i, id := range ids {
		if _, err := s.db.Exec(`UPDATE grants SET revoked_at = ?, revoked_by = ? WHERE id = ? AND revoked_at IS NULL`, s.now().UnixMilli(), by, id); err != nil {
			return i, err
		}
	}
	return len(ids), nil
}

// Renew extends an active L4 schedule (from now, at most MaxL4Window).
func (s *Store) Renew(id string, window time.Duration) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.grantLocked(id)
	if err != nil {
		return Record{}, err
	}
	if r.Level != agentevents.LevelL4 {
		return Record{}, ErrNotSchedule
	}
	if r.RevokedAt != nil {
		return Record{}, ErrRevoked
	}
	// An expired schedule stays expired: a new grant is a new decision
	// (E3 round 2, R2-3).
	if !r.Grant.ExpiresAt.IsZero() && !s.now().Before(r.Grant.ExpiresAt) {
		return Record{}, ErrExpired
	}
	if window <= 0 || window > MaxL4Window {
		return Record{}, fmt.Errorf("%w: renew for up to 30 days", ErrInvalid)
	}
	until := s.now().Add(window)
	r.Grant.ExpiresAt = until
	data, _ := json.Marshal(r.Grant)
	if _, err := s.db.Exec(`UPDATE grants SET expires_at = ?, data = ? WHERE id = ?`, until.UnixMilli(), string(data), id); err != nil {
		return Record{}, err
	}
	return s.grantLocked(id)
}

// --- L4 schedules -------------------------------------------------------------

// Due returns the active L4 schedules and the slot each is due for now.
func (s *Store) Due() (map[string]int64, []Record, error) {
	all, err := s.Grants("")
	if err != nil {
		return nil, nil, err
	}
	now := s.now()
	slots := map[string]int64{}
	var out []Record
	for _, r := range all {
		if r.Level != agentevents.LevelL4 || r.State(now) != "active" {
			continue
		}
		switch {
		case r.Cron != "":
			// The latest fire time, if recent and not before the grant
			// existed; a slot is a fire time's minute, run at most once.
			c, err := ParseCron(r.Cron)
			if err != nil {
				continue
			}
			prev, ok := c.Prev(now.In(time.Local))
			if !ok || now.Sub(prev) > cronCatchUp || prev.Before(r.CreatedAt.Truncate(time.Minute)) {
				continue
			}
			slots[r.ID] = prev.Unix() / 60
		case r.IntervalMin > 0:
			slots[r.ID] = now.Unix() / int64(r.IntervalMin*60)
		default:
			continue // a webhook automation runs only when triggered
		}
		out = append(out, r)
	}
	return slots, out, nil
}

// FileTriggers lists the active L4 file and git automations.
func (s *Store) FileTriggers() ([]Record, error) {
	all, err := s.Grants("")
	if err != nil {
		return nil, err
	}
	now := s.now()
	var out []Record
	for _, r := range all {
		if r.Level == agentevents.LevelL4 && (r.Trigger == "file" || r.Trigger == "git") && r.State(now) == "active" {
			out = append(out, r)
		}
	}
	return out, nil
}

// cronCatchUp is how late a missed fire time still runs (a scheduler
// that was down for longer skips it rather than running stale work).
const cronCatchUp = 10 * time.Minute

// ErrHookRefused is a webhook call that doesn't start anything.
var ErrHookRefused = errors.New("autonomy: webhook refused")

// HookSlot checks a webhook call for grant id with token (constant-time,
// against the stored hash) and returns the grant and the slot it may run:
// one per minute, so a flood starts at most one run a minute.
func (s *Store) HookSlot(id, token string) (Record, int64, error) {
	r, err := s.GetGrant(id)
	if err != nil || r.Trigger != "webhook" || r.Level != agentevents.LevelL4 {
		return Record{}, 0, ErrHookRefused
	}
	if subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(r.hookHash)) != 1 {
		return Record{}, 0, ErrHookRefused
	}
	if r.State(s.now()) != "active" {
		return Record{}, 0, fmt.Errorf("%w: the automation is %s", ErrHookRefused, r.State(s.now()))
	}
	if !s.holderOK(r.PrincipalID) {
		return Record{}, 0, fmt.Errorf("%w: %w", ErrHookRefused, ErrHolder)
	}
	return r, s.now().Unix() / 60, nil
}

// NextFires returns the next n fire times of a cron automation.
func NextFires(expr string, from time.Time, n int) []time.Time {
	c, err := ParseCron(expr)
	if err != nil {
		return nil
	}
	var out []time.Time
	t := from
	for i := 0; i < n; i++ {
		nx, ok := c.Next(t)
		if !ok {
			break
		}
		out = append(out, nx)
		t = nx
	}
	return out
}

// ClaimSlot records that the scheduler starts (grant, slot); false when
// that slot already ran or is running: each slot runs at most once, so a
// restart or a second scheduler never repeats its side effects.
func (s *Store) ClaimSlot(grantID string, slot int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`INSERT OR IGNORE INTO slot_runs (grant_id, slot, status, attempts, started_at) VALUES (?,?,?,?,?)`,
		grantID, slot, "running", 1, s.now().UnixMilli())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Retry marks another attempt of a failed slot; false when its retries are
// spent.
func (s *Store) Retry(grantID string, slot int64, maxRetries int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE slot_runs SET attempts = attempts + 1, status = 'running', finished_at = NULL
		WHERE grant_id = ? AND slot = ? AND status = 'failed' AND attempts <= ?`, grantID, slot, maxRetries)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// FinishSlot records a slot's run and outcome.
func (s *Store) FinishSlot(grantID string, slot int64, runID, status, errText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE slot_runs SET run_id = ?, status = ?, finished_at = ?, error = ? WHERE grant_id = ? AND slot = ?`,
		runID, status, s.now().UnixMilli(), errText, grantID, slot)
	return err
}

// History returns a schedule's runs, newest first.
func (s *Store) History(grantID string, limit int) ([]SlotRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT grant_id, slot, run_id, status, attempts, started_at, finished_at, error FROM slot_runs
		WHERE grant_id = ? ORDER BY slot DESC LIMIT ?`, grantID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SlotRun
	for rows.Next() {
		var r SlotRun
		var started int64
		var fin sql.NullInt64
		if err := rows.Scan(&r.GrantID, &r.Slot, &r.RunID, &r.Status, &r.Attempts, &started, &fin, &r.Error); err != nil {
			return nil, err
		}
		r.StartedAt = time.UnixMilli(started)
		if fin.Valid {
			t := time.UnixMilli(fin.Int64)
			r.FinishedAt = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// InterruptRunning marks slots left running by a stopped process as
// interrupted (at startup). An interrupted slot is never retried: its run
// may have acted before it stopped, and repeating it could repeat a side
// effect. Only a run that failed cleanly is retried.
func (s *Store) InterruptRunning() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE slot_runs SET status = 'interrupted', finished_at = ?, error = 'interrupted by a restart; not retried' WHERE status = 'running'`, s.now().UnixMilli())
	return err
}
