# Track P.2: replicated approvals and identity

Status: design, 2026-11-09. Part of Track P in `agent-platform-phases-2-5.md`.

## Problem

In a cluster, each node keeps approvals, identity (principals, credentials,
grants, devices, pairing codes) and API keys in its own SQLite and JSON files.
So:

- A decision made on node B (the dashboard or phone talking to B) never
  reaches a run waiting on node A.
- A key issued on A doesn't authenticate on B; a device paired on A is unknown
  to B.
- At startup, `approvals.Open` cancels every pending approval, because on one
  node "pending at startup" means "its run is gone". In a cluster the run may
  still be waiting on another node.

Single-node installs must keep working exactly as now, with no Raft and no
extra cost.

## Decision

Replicate these stores through the Raft log (CP). Every write becomes a
command in the log; every node applies the same commands in the same order to
its own SQLite. Reads stay local.

Alternatives considered:

- **Proxy everything to the leader** (one copy of the data). Simpler to write,
  but every read crosses the network and a leader change loses the data that
  lived on the old leader. Rejected.
- **Shared database** (Postgres). Adds a dependency that the single binary
  promise rules out. Rejected for now.

## How it works

### Commands

```
Command{Store: "approvals", Op: "decide", Args: <json>, At: <leader time>, Node: <origin node id>}
```

- Each store registers an applier: `Apply(op string, args []byte, at time.Time) (result []byte, err error)`.
- Appliers are deterministic. Everything that varies between nodes is fixed in
  the command before it is logged: ids, timestamps (`At` is the leader's
  clock), hashes of new keys (the plaintext key never enters the log), the
  pairing code's hash.
- An applier returns a result that the caller on the originating node gets
  back (the approval after the decision, the created principal, an error such
  as "already decided").

### Exactly once

State changes are conditional inside the applier, so replaying or racing is
harmless:

- `decide`: only `pending → approved|rejected`; a second decision returns the
  first one unchanged with `ErrAlreadyDecided`.
- `claim pairing`: only an unused, unexpired code; the second claim fails.
- `expire`: only a still-pending approval past `expires_at` (by `At`).

Since every node applies the same log in the same order, every node agrees on
which decision won.

### Writes from a follower

A write on a follower is forwarded to the leader, which proposes it and
returns the applier's result. Forwarding uses the management API port with a
dedicated internal route (`POST /internal/cluster/apply`) authenticated by an
HMAC over the body with the cluster secret (the gossip key). The leader's API
address travels in the gossip node metadata. If there is no leader, the write
fails with a clear error ("no cluster leader; approvals are read-only until
one is elected"). Writes never apply locally without a quorum.

### Waiting runs

A run waits on its own node (`Service.Wait`). When the decide command is
applied on that node, the existing change hooks wake the waiter, the same path
as today. Nothing else changes for the run.

### Time-based changes

Expiry is a command too. The leader scans for due approvals and proposes
`expire` for them, so all nodes expire the same approvals at the same log
position. Followers do not expire anything themselves.

### Startup

In cluster mode, `Open` no longer cancels all pending approvals. Each approval
records its origin node. A node that restarts proposes `cancel-orphans` for
pending approvals it created (its runs died with it). P.5 changes this so a
run checkpointed elsewhere can resume instead of being cancelled.

### Snapshots

The FSM snapshot is the set of replicated tables, written store by store
(rows as JSON lines, with a schema version). Restore truncates and reloads
them. This lets Raft compact the log.

### What stays local

- The event log and audit log stay per node in P.2 (append-only, each node's
  record of what it did); shipping them is a later item.
- Run state, memory databases and checkpoints stay local until P.3.
- Secrets stay local (each node's master key differs).

## Single node

With no cluster, stores write to SQLite directly, as today. The replication
layer is only wired when `buildCluster` starts a manager.

## Steps

1. **P.2a, framework.** A multiplexing FSM with store appliers, the command
   envelope, leader forwarding, and snapshot and restore. Tests: three
   in-process nodes; a write on a follower reaches all; a node restored from
   a snapshot matches.
2. **P.2b, approvals.** Create, decide, cancel and expire as commands; a
   decision on node B wakes a waiter on node A; two concurrent decisions on
   different nodes, one wins everywhere.
3. **P.2c, identity and API keys.** Principals, credentials, grants, devices,
   pairing claims and key hashes as commands; a key issued on A
   authenticates on B; a pairing code can be redeemed once cluster-wide.

## Risks

- **Determinism.** An applier that reads the clock or a random source would
  make nodes diverge. Tests run the same command sequence on two stores and
  compare every table.
- **Latency.** Each decision costs one Raft round trip (low milliseconds on a
  LAN). Approvals are human-speed, so this is fine.
- **Partitions.** A minority side can read but not decide. This is deliberate
  (CP): a decision that might not stick is worse than no decision.
