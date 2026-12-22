package identity

// Replicating the identity store (Track P.2c, design:
// docs/design/track-p2-replicated-state.md).
//
// Rather than turn every write method into a replicated operation, the store
// replicates at the SQL level. In cluster mode a write runs as usual inside a
// transaction, but a thin driver wrapper records every statement it executes
// with its exact arguments (ids, hashes and times are already computed by
// then) and the number of rows it changed. The transaction is rolled back
// locally and the recorded batch goes through Raft. Every node replays it in
// one transaction and checks each statement changes the same number of rows;
// if any differs (another node got there first: a pairing code already used,
// a principal already created), the whole batch aborts with ErrConflict on
// every node. That gives exactly-once semantics without per-method code.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// StoreName is the identity store's name in the replicated log.
const StoreName = "identity"

// ErrConflict is returned when a replicated write lost a race: another node's
// write changed the same rows first. Retrying re-reads the current state.
var ErrConflict = errors.New("identity: the change conflicted with another node's; try again")

// ErrClusterNotReady is returned by writes on a clustered store before the
// cluster replicator is attached.
var ErrClusterNotReady = errors.New("identity: the cluster isn't ready yet; try again in a moment")

// Proposer replicates a write (the cluster Replicator).
type Proposer interface {
	Propose(ctx context.Context, store, op string, args any) ([]byte, error)
	NodeID() string
	// Sync waits until this node has applied everything committed so far.
	Sync(ctx context.Context) error
}

// ErrorCodes maps Apply's error codes to sentinels for the cluster.
func ErrorCodes() map[string]error {
	return map[string]error{"identity_conflict": ErrConflict}
}

type codedErr struct {
	code string
	err  error
}

func (e *codedErr) Error() string { return e.err.Error() }
func (e *codedErr) Code() string  { return e.code }
func (e *codedErr) Unwrap() error { return e.err }

// --- the recording driver -------------------------------------------------------

// arg is one statement argument with its driver type kept, so replay passes
// exactly the same value.
type arg struct {
	T string `json:"t"` // n(il) i(nt64) f(loat64) b(ool) s(tring) y(bytes) t(ime)
	V string `json:"v,omitempty"`
}

type stmt struct {
	Q    string `json:"q"`
	Args []arg  `json:"a,omitempty"`
	Rows int64  `json:"r"` // rows changed on the origin
}

func encodeArg(v driver.Value) (arg, error) {
	switch x := v.(type) {
	case nil:
		return arg{T: "n"}, nil
	case int64:
		return arg{T: "i", V: fmt.Sprint(x)}, nil
	case float64:
		b, _ := json.Marshal(x)
		return arg{T: "f", V: string(b)}, nil
	case bool:
		return arg{T: "b", V: fmt.Sprint(x)}, nil
	case string:
		return arg{T: "s", V: x}, nil
	case []byte:
		return arg{T: "y", V: base64.StdEncoding.EncodeToString(x)}, nil
	case time.Time:
		return arg{T: "t", V: x.UTC().Format(time.RFC3339Nano)}, nil
	}
	return arg{}, fmt.Errorf("identity: can't replicate argument of type %T", v)
}

func (a arg) value() (any, error) {
	switch a.T {
	case "n":
		return nil, nil
	case "i":
		var n int64
		_, err := fmt.Sscan(a.V, &n)
		return n, err
	case "f":
		var f float64
		err := json.Unmarshal([]byte(a.V), &f)
		return f, err
	case "b":
		return a.V == "true", nil
	case "s":
		return a.V, nil
	case "y":
		return base64.StdEncoding.DecodeString(a.V)
	case "t":
		return time.Parse(time.RFC3339Nano, a.V)
	}
	return nil, fmt.Errorf("identity: unknown argument type %q", a.T)
}

// recorder collects the statements executed while it is on.
type recorder struct {
	mu    sync.Mutex
	on    bool
	stmts []stmt
	err   error
}

func (r *recorder) start() {
	r.mu.Lock()
	r.on, r.stmts, r.err = true, nil, nil
	r.mu.Unlock()
}

func (r *recorder) stop() ([]stmt, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on = false
	return r.stmts, r.err
}

func (r *recorder) record(q string, args []driver.NamedValue, res driver.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.on {
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		r.err = err
		return
	}
	s := stmt{Q: q, Rows: n}
	for _, a := range args {
		if a.Name != "" {
			r.err = errors.New("identity: named arguments can't be replicated")
			return
		}
		enc, err := encodeArg(a.Value)
		if err != nil {
			r.err = err
			return
		}
		s.Args = append(s.Args, enc)
	}
	r.stmts = append(r.stmts, s)
}

var driverSeq atomic.Int64

// recordingDriver wraps the sqlite driver so Exec calls can be recorded.
type recordingDriver struct {
	base driver.Driver
	rec  *recorder
}

func (d recordingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &recConn{Conn: c, rec: d.rec}, nil
}

type recConn struct {
	driver.Conn
	rec *recorder
}

func (c *recConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ex, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	res, err := ex.ExecContext(ctx, q, args)
	if err == nil {
		c.rec.record(q, args, res)
	}
	return res, err
}

func (c *recConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	qc, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return qc.QueryContext(ctx, q, args)
}

func (c *recConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	var (
		s   driver.Stmt
		err error
	)
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		s, err = pc.PrepareContext(ctx, q)
	} else {
		s, err = c.Conn.Prepare(q)
	}
	if err != nil {
		return nil, err
	}
	return &recStmt{Stmt: s, q: q, rec: c.rec}, nil
}

func (c *recConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return c.Conn.Begin() //nolint:staticcheck // fallback for drivers without BeginTx
}

func (c *recConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *recConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *recConn) CheckNamedValue(nv *driver.NamedValue) error {
	if ch, ok := c.Conn.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type recStmt struct {
	driver.Stmt
	q   string
	rec *recorder
}

func (s *recStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	var (
		res driver.Result
		err error
	)
	if ex, ok := s.Stmt.(driver.StmtExecContext); ok {
		res, err = ex.ExecContext(ctx, args)
	} else {
		vals := make([]driver.Value, len(args))
		for i, a := range args {
			vals[i] = a.Value
		}
		res, err = s.Stmt.Exec(vals) //nolint:staticcheck // fallback
	}
	if err == nil {
		s.rec.record(s.q, args, res)
	}
	return res, err
}

func (s *recStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if qc, ok := s.Stmt.(driver.StmtQueryContext); ok {
		return qc.QueryContext(ctx, args)
	}
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return s.Stmt.Query(vals) //nolint:staticcheck // fallback
}

// openRecording opens dsn with the sqlite driver wrapped in a recorder.
func openRecording(dsn string) (*sql.DB, *recorder, error) {
	probe, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, err
	}
	base := probe.Driver()
	_ = probe.Close()
	rec := &recorder{}
	name := fmt.Sprintf("sqlite-identity-recording-%d", driverSeq.Add(1))
	sql.Register(name, recordingDriver{base: base, rec: rec})
	db, err := sql.Open(name, dsn)
	if err != nil {
		return nil, nil, err
	}
	return db, rec, nil
}

// --- cluster mode -----------------------------------------------------------------

// Clustered marks the store as part of a cluster: writes are refused until
// Replicate attaches the cluster, so nothing is written only locally.
func (s *Store) Clustered() {
	s.repMu.Lock()
	s.clustered = true
	s.repMu.Unlock()
}

// Replicate attaches the cluster: from now on every write is replicated.
func (s *Store) Replicate(p Proposer) {
	s.repMu.Lock()
	s.rep = p
	s.repMu.Unlock()
}

// fresh brings this node up to date with the cluster before a write method
// reads local state (does the principal exist, is the code unused). It is a
// no-op on a single node. A failure is ignored here: the write itself then
// fails if there is no leader.
func (s *Store) fresh() {
	if p, _ := s.replication(); p != nil {
		_ = p.Sync(context.Background())
	}
}

func (s *Store) replication() (Proposer, bool) {
	s.repMu.Lock()
	defer s.repMu.Unlock()
	return s.rep, s.clustered
}

// txReplicated runs fn, records its writes, undoes them locally and
// replicates them; every node (this one included) then applies the batch.
func (s *Store) txReplicated(p Proposer, fn func(*sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// Read the latest cluster state first: the write's own checks (is the
	// code unused, does the principal exist) run against local data.
	if err := p.Sync(context.Background()); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	s.rec.start()
	ferr := fn(tx)
	stmts, rerr := s.rec.stop()
	_ = tx.Rollback()
	if ferr != nil {
		// Another node's write can land between the Sync above and fn's
		// statements: the same lost race applyBatch reports.
		if strings.Contains(ferr.Error(), "constraint failed") {
			return fmt.Errorf("%w: %w", ErrConflict, ferr)
		}
		return ferr
	}
	if rerr != nil {
		return rerr
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err = p.Propose(context.Background(), StoreName, "batch", stmts)
	return err
}

// Apply replays one replicated write. It is deterministic: statements carry
// their values, and AUTOINCREMENT ids follow the log order.
func (s *Store) Apply(op string, args []byte, _ time.Time, _ string) ([]byte, error) {
	switch op {
	case "batch":
		var stmts []stmt
		if err := json.Unmarshal(args, &stmts); err != nil {
			return nil, err
		}
		return nil, s.applyBatch(stmts)
	case "seed":
		var dump string
		if err := json.Unmarshal(args, &dump); err != nil {
			return nil, err
		}
		return nil, s.Restore(strings.NewReader(dump))
	}
	return nil, fmt.Errorf("identity: unknown op %q", op)
}

func (s *Store) applyBatch(stmts []stmt) error {
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for i, st := range stmts {
		vals := make([]any, len(st.Args))
		for j, a := range st.Args {
			if vals[j], err = a.value(); err != nil {
				return err
			}
		}
		res, err := tx.Exec(st.Q, vals...)
		if err != nil {
			// A constraint failure means another node created the same
			// thing first: a conflict, not a broken store.
			if strings.Contains(err.Error(), "constraint") {
				return &codedErr{"identity_conflict", fmt.Errorf("%w (statement %d: %v)", ErrConflict, i+1, err)}
			}
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != st.Rows {
			return &codedErr{"identity_conflict", fmt.Errorf("%w (statement %d changed %d rows here, %d on the node that made it)", ErrConflict, i+1, n, st.Rows)}
		}
	}
	return tx.Commit()
}

// replicatedTables are the tables in the replicated state, parents first.
var replicatedTables = []string{"principals", "credentials", "grants", "external_identities", "devices", "resource_owners", "identity_audit", "pairing_codes"}

type tableDump struct {
	Table string   `json:"table"`
	Cols  []string `json:"cols"`
	Rows  [][]arg  `json:"rows"`
}

// Snapshot writes every replicated table.
func (s *Store) Snapshot(w io.Writer) error {
	enc := json.NewEncoder(w)
	for _, t := range replicatedTables {
		rows, err := s.db.Query(`SELECT * FROM ` + t)
		if err != nil {
			return err
		}
		cols, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			return err
		}
		d := tableDump{Table: t, Cols: cols}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				_ = rows.Close()
				return err
			}
			row := make([]arg, len(cols))
			for i, v := range vals {
				a, err := encodeArg(v)
				if err != nil {
					_ = rows.Close()
					return err
				}
				row[i] = a
			}
			d.Rows = append(d.Rows, row)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if err := enc.Encode(d); err != nil {
			return err
		}
	}
	return nil
}

// Restore replaces every replicated table with the snapshot (empty: reset).
func (s *Store) Restore(r io.Reader) error {
	dec := json.NewDecoder(r)
	var dumps []tableDump
	for {
		var d tableDump
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("identity: restore: %w", err)
		}
		dumps = append(dumps, d)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`PRAGMA defer_foreign_keys = ON`); err != nil {
		return err
	}
	for i := len(replicatedTables) - 1; i >= 0; i-- {
		if _, err := tx.Exec(`DELETE FROM ` + replicatedTables[i]); err != nil {
			return err
		}
	}
	for _, d := range dumps {
		if !contains(replicatedTables, d.Table) || len(d.Rows) == 0 {
			continue
		}
		q := `INSERT INTO ` + d.Table + ` (` + strings.Join(d.Cols, ",") + `) VALUES (` + strings.TrimSuffix(strings.Repeat("?,", len(d.Cols)), ",") + `)`
		for _, row := range d.Rows {
			vals := make([]any, len(row))
			for i, a := range row {
				if vals[i], err = a.value(); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(q, vals...); err != nil {
				return fmt.Errorf("identity: restore %s: %w", d.Table, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.seeded.Store(true)
	return nil
}

// Seeded reports whether this node has the cluster's starting state (from the
// seed entry or a snapshot). A joining node waits for it before writing.
func (s *Store) Seeded() bool { return s.seeded.Load() }

// Seed replicates this node's whole identity state as the cluster's starting
// point (the node that bootstraps a fresh cluster from an existing install).
func (s *Store) Seed(ctx context.Context, p Proposer) error {
	var b strings.Builder
	if err := s.Snapshot(&b); err != nil {
		return err
	}
	_, err := p.Propose(ctx, StoreName, "seed", b.String())
	return err
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
