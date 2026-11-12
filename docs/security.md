# Security Model

Gubern is designed to run an internet-facing edge and an autonomous agent on
the same box. This document explains the controls that make that safe.

## Key management

All at-rest encryption keys — the secret store, the TLS cert store, the mTLS
cluster CA, and the audit-log HMAC — are derived from a single random **master
key** via HKDF-SHA256 with a per-purpose label. The master key comes from:

1. `GUBERN_MASTER_KEY` (hex/base64, 32 bytes), or
2. a `0600` key file at `<config>/gubern/master.key` (or `<config>/vortex/` on installs from before the rename), generated with
   `crypto/rand` on first run.

The cluster name (which appears in `/health` and the dashboard) is **never**
used to derive a key. On upgrade, a one-time migration re-keys any legacy
cluster-name-keyed secret store and audit log onto the master key.

> **Rotate the master key** by setting `GUBERN_MASTER_KEY` to a new value and
> re-encrypting stores (a migration runs automatically when the old data is
> still decryptable). Back up the key file — losing it makes encrypted secrets
> unrecoverable.

## Secrets

Secrets are encrypted at rest with XChaCha20-Poly1305 (24-byte nonce). Only
set/unset state is ever exposed via the API; values are returned only to the
explicit `gubern secret get --reveal`. Secrets support expiry and rotation
metadata, with startup alerts (and Telegram notifications) for expired or
rotation-due secrets:

```bash
gubern secret set jwt_secret '...' --expires-in 90d --rotate-every 30d
```

## API keys & RBAC

API keys are bcrypt-hashed (with a SHA-256 prehash to fit bcrypt's 72-byte
limit); plaintext is shown once and never stored. The store is written
atomically on every issue/revoke.

**Identity and authorization** (design: `docs/design/identity-authorization.md`).
Every key is bound to a **principal**: a person, or a service principal for
automations. What a request may do comes from that principal's **scope
grants**, checked by one default-deny authorizer on every protected route
(`internal/api/authorize.go`, rules in `routeScopes`). Roles are only
templates that produce grants:

| Role | Can |
|---|---|
| `admin` / owner | everything; a *service* admin can't decide approvals |
| `operator` | everything a viewer can, plus run agents and decide approvals on **its own** sessions, start builds and orchestrations, DevOps commands, `/v1/*`, notifications |
| `viewer` | read status, audit, logs, agent catalog, and **its own** sessions, approvals and runs |
| `readonly` | server status only |

- **Approvals need a person.** Only a person principal can hold
  `approvals:decide`; an API-issued key is always a service principal, so no
  automation can approve its own actions.
- **Resources have owners.** A session belongs to whoever starts it (an
  empty `session_id` gets a fresh server-side id); approvals, checkpoints and
  orchestration runs follow their session; Forge jobs belong to their creator.
  Lists only show what the caller may open. Cross-session feeds (comms) and
  research reports need a `*` grant.
- **No escalation.** `POST /api/keys` refuses a role whose grants the caller
  doesn't hold.
- **Revocation is immediate.** Grants are read on every request.
- **The identity comes only from the credential.** No header, query or body
  field can name a principal.

**Dashboard sign-in uses a session cookie, not a stored key.** The
dashboard sends the API key once, to `POST /api/session`, and gets back a
`gubern_session` cookie: HttpOnly (page scripts can't read it), SameSite=Strict
(not sent on cross-site requests) and Secure when the request came over TLS.
It lasts 12 hours, or 30 days with "Remember on this device". The cookie is a
signed, expiring reference to the key, not the key: the key's principal,
grants, ceiling and revocation decide every request, so revoking the key ends
its sessions at once. `DELETE /api/session` signs out. Writes made with a
session must carry `X-Gubern-Request` and must not come from another origin
(`Origin`, `Sec-Fetch-Site`), so a cross-site page can't use the cookie; a
session can't open another session, and a paired device's credential can't
open one. A key in the `Authorization` header always wins over a cookie. The
signing key comes from the node's keyring (sessions survive a restart) or, in
a cluster, from `GUBERN_CLUSTER_SECRET` (every node accepts the cookie). A
sign-out is remembered on the node that handled it; other nodes stop the
session when it expires or its key is revoked. Earlier dashboards kept the key
in `sessionStorage`/`localStorage`; this version deletes it on load.

**Dashboard pages** are served with a Content-Security-Policy (`script-src
'self'`, no inline scripts, `frame-ancestors 'none'`, `object-src 'none'`,
`base-uri 'none'`), `X-Frame-Options: DENY`, `nosniff` and `Referrer-Policy:
no-referrer`. Styles allow inline attributes (charts set them).

**Upgrading from a version before milestone A:** on first start, keys created
by `gubern setup`, the TUI or first start are bound to the owner person. Every
other key becomes a service principal with its role's grants (never
approvals); a key with an unknown role gets none. This removes access that
`viewer`, `operator` and `readonly` keys had by mistake (audit N6). To restore
approvals for a key that a person uses, bind it to that person with `gubern
identity bind-key <key-id> --principal <id>` (`gubern identity list` shows
ids). Rolling back to an older binary reopens N6.

**Owner recovery:** stop the server, then run `gubern identity
recover-owner`. It refuses while a server answers, issues a new owner key into
the `tui-key` file (0600) and prints only its id. There is no network
equivalent.

**Loopback trust:** without a key, a loopback caller acts as the built-in
`local-loopback` service principal and reaches only the control-plane reads
and reload/stop it reached before (`/internal/reload`, `/internal/shutdown`,
`/metrics`, `/api/status`, `/api/plugins`, `/api/secrets/status`,
`/api/audit`, `/api/audit/verify`). Set `GUBERN_TRUST_LOOPBACK=false` to
require a key there too. Studio needs `system:manage` from a credential
(owner or admin), never loopback.

## Audit log

A tamper-evident, append-only log HMAC-chains every security-relevant event:
each entry's hash covers the previous entry's hash, so deleting, reordering,
or modifying any entry breaks the chain. `gubern audit verify` detects
tampering; `gubern audit report` produces compliance reports
(markdown/JSON/CSV); the log auto-archives to gzip at 100 MB and prunes
archives after two years.

Agent actions that need approval are recorded in three steps:
`agent.approval.requested` (tool, risk, the action shown), `agent.approval.decided`
(approved or rejected, and whether by the configured approver or the API) and
`agent.action.executed` (success or the error). Deciding an approval over the
API needs a person principal holding `approvals:decide` on that session.
Recording the deciding principal in the approval entry comes with the
durable approval service (milestone B).

Each request carries an action id, a digest of the tool, its parameters and
the preview, which is shown on the approval line and recorded in the audit
entry. An approve call that sends `action_id` only applies to that exact
action: if anything else is pending it gets `409` and nothing runs. The TUI
always sends it; API clients should too. Pending approvals expire after 15
minutes. In `/agent` runs the model can also be stopped by its budgets (20
turns, 250k tokens, at most 16 tool calls per turn). Each run ends with one
`agent.run.finished` entry: the task, why it stopped, turns, tokens, tool-call
outcomes, and whether its `--check` passed.

Each entry's hash covers its sequence number, timestamp, actor, action,
resource and (for entries marked `"v":2`) its `detail`: tool outcomes and
errors, Studio SQL queries, issued key owners, config hashes. Entries written
before v2 have no `v` field; their `detail` isn't covered, though everything
else is, and they keep verifying alongside newer entries. The chain detects
changes by anyone without the HMAC key; it doesn't stop someone from deleting
the whole file, so ship the log off the host if you need that.

## Transport security

- **TLS** is hardened: forward-secret ECDHE-only cipher suites (no `TLS_RSA_*`),
  24h session-ticket-key rotation, configurable min version.
- **mTLS** mesh: routes with `mtls: true` require a client cert issued by the
  cluster CA, rotated automatically.
- **Security headers** on every response: HSTS (over TLS),
  `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, a strict CSP, and
  `Server`/`X-Powered-By` stripped.

## Edge & rate limiting

- Per-IP, per-API-key (1000 req/min default; admin unlimited), and global
  (10000 req/min) rate limits.
- **Burst protection**: >100 requests/second from one IP triggers a 5-minute
  auto-ban, logged and alerted.
- IP allow/blocklists with optional Tor-exit blocking.

## Control-plane trust

`/internal/reload` and `/internal/shutdown` (the SIGHUP/SIGTERM equivalents
used by `gubern reload`/`stop`) are allowed from loopback without a key by
default. **Behind a same-host reverse proxy, set `GUBERN_TRUST_LOOPBACK=false`**
so every request presenting a loopback address must still carry a credential.

A browser on the same machine also connects from loopback, on behalf of
whatever site it has open, so loopback trust also requires the request to
name a loopback host (`127.0.0.1`, `::1`, `localhost`) and not be a
cross-site browser request (foreign `Origin`, or `Sec-Fetch-Site` other than
`same-origin`/`none`). A web page therefore can't stop or reload Gubern, and
a DNS-rebinding page can't read the audit log. The CLI and the dashboard
opened at `http://localhost:9090/dashboard/` are unaffected; open the
dashboard by another name and its control-plane reads need a key.

## Messaging webhooks

`/webhook/telegram`, `/webhook/whatsapp` and `/webhook/slack` are public (no
API key, per-IP rate limited) and pass messages to the agent runtime, so each
authenticates the platform itself and fails closed:

- **Telegram:** updates must carry the webhook secret (`GUBERN_TELEGRAM_SECRET`,
  or a random one Gubern generates and registers itself); without it the route
  refuses everything, since a chat ID alone is easy to forge. Approval buttons
  count only when the user who pressed them is allowed. Beyond that, only chat
  IDs in `GUBERN_TELEGRAM_ALLOWED_IDS` are served;
  empty allows nobody.
- **WhatsApp:** requests must carry a valid `X-Hub-Signature-256` for
  `GUBERN_WA_APP_SECRET`. The route isn't mounted without the secret. Only
  senders in `GUBERN_WA_ALLOWED_NUMBERS` reach the agent (empty allows
  nobody), because a valid signature proves Meta delivered a message, not
  that its sender may drive your agent.
- **Slack:** requests must carry a valid, fresh (±5 min) signature for
  `GUBERN_SLACK_SIGNING_SECRET`. The route isn't mounted without the secret.
  A valid signature proves Slack sent the request, not that the person may
  drive your agent, so access is per registered user and denied by default:
  `GUBERN_SLACK_ALLOWED_USERS` (operators) and `GUBERN_SLACK_READONLY_USERS`
  (status/logs), optionally pinned to `GUBERN_SLACK_ALLOWED_TEAMS`. Anyone
  else gets only `/vortex whoami`. Each user has their own agent session.

Command approval prompts go to the operator's configured Telegram chat, not
back to whoever sent the message, so a webhook sender can't approve their own
commands.

## Agent sandbox

- Sandbox filesystem tools confine writes to a sandbox dir (lexical + symlink
  escape checks).
- Local FS/terminal tools: set `agents.local_tools.trusted_root` in `gubern.cue`
  (or `GUBERN_AGENTS_LOCAL_TOOLS_TRUSTED_ROOT`) to confine paths to that
  workspace (lexical + symlink checks). When unset, absolute paths are allowed
  after approval (approval remains the primary control). `auto_mode` may waive
  repeated approval only for routine in-scope file mutations — never for shell,
  and never outside the trusted root. Defaults keep Auto Mode off globally.
  `agents.local_tools` is applied at process startup only; SIGHUP / `gubern reload`
  does not rebuild the local tool registry — restart after changing trust settings.
  Startup validation requires the coordinator working directory to be inside
  `trusted_root` (work dir ⊆ trusted_root) so the default shell cwd is not left
  outside the FS trust boundary. If `run_terminal` is invoked with an empty cwd
  and Root would escape `trusted_root`, the tool falls back to `trusted_root`
  (approved shell is still not a full OS jail).
- **OS sandbox for `run_terminal`** (`agents.local_tools.sandbox`, default
  `auto`). On Linux, bubblewrap isolates each command: only the workspace is
  writable, the home folder and server state aren't visible, it has its own
  PID namespace, a process cap, and with `network: "off"` no network. On
  Windows, a Job Object contains it: the whole tree dies with the command and
  processes and memory are capped, but files and network are **not** fenced.
  The escape suite (`internal/sandbox`, run in CI on Linux) tries writing and
  reading outside the workspace, symlinks out, path traversal, the network
  with it off, a fork bomb and signalling the server; each must fail, and
  each has a control showing the same action works where it is allowed.
  `run_command` (background sub-agents) and Forge builds use it too; on Linux
  Flutter builds stay unsandboxed (Flutter writes into its own SDK).
- **MCP connectors** (`/api/mcp/connectors`) are untrusted tool providers.
  A new connector is disabled; enabling it needs `system:manage` and a
  HIGH-risk approval showing what runs. Every tool call asks the shared
  Approval Service (bound to the arguments and the connector's version)
  unless an operator sets that tool to `allow`; release builds always ask.
  Read-only runs never get connector tools. Local servers run in the
  command sandbox with a scrubbed environment; HTTP servers go through the
  SSRF-safe dialer, https only (loopback for local), no redirects.
  Descriptions, results and resources are labelled third-party data and
  capped. Credentials live in the secret store, write-only through the API.
  See `docs/design/mcp-connector-architecture.md`.
- The **approval gate** is the primary control for machine-touching actions —
  keep it enabled for unattended runs.
- **Skills** (`SKILL.md` files in the workspace) are read as instructions for
  the model, never as permissions: loading one runs nothing, and actions a
  skill suggests go through the same approval gate. A skill in a repository
  you clone is third-party text, like any other file the model reads.
  When `/agent` reads a skill, the audit log records `agent.skill.read` with
  the skill name and the SHA-256 of the `SKILL.md` it catalogued.
- **Provider keys** are sent in request headers, never in URLs, so they can't
  appear in transport errors or logs (Gemini's key used to be a `?key=`
  parameter; fixed). The Telegram bot token is part of the API URL by
  Telegram's design, so its errors are redacted instead.
- **Forge** (app builds you request) is the exception: it compiles the
  generated project without a per-command prompt. `go build` doesn't run
  project code; `flutter build apk` runs the project's Gradle scripts, which
  the AI wrote. Builds run in a temporary directory with the same scrubbed
  environment as agent tools plus toolchain settings (Go/Gradle/Android/Java/
  Flutter paths and proxies), with no provider keys, tokens or master key.
  They run in the command sandbox above, except Flutter builds on Linux, which
  stay unsandboxed because Flutter writes into its own SDK folder.
- DevOps package names, domains and upstreams are validated before they are
  shown for approval or sent to a host (no shell or nginx injection, no path
  traversal).
- The research fetcher, data pipeline and `http_get` tool (not yet reachable
  from chat) use an **SSRF-safe dialer** that resolves
  once, validates every candidate IP (blocking loopback/RFC1918/link-local/
  metadata), dials the pinned IP, and re-validates every redirect hop —
  defeating DNS rebinding.
- The WASM plugin runtime is sandboxed with no host imports and memory/CPU
  caps.

## Supply chain

- Releases ship `checksums.txt` plus an **Ed25519 signature**; `gubern
  self-update` verifies the signature against a public key pinned in the binary
  before swapping — a compromised release that forges both the binary and its
  checksum still cannot be installed.
- SBOMs (SPDX) are generated per release archive and as a whole-repo document.
- CI runs `govulncheck` and dependency review.

### Release signing

The Ed25519 public key is pinned in `internal/update/signature.go`
(`ReleaseSigningPublicKey`). Releases signed with the matching private key
(GitHub Actions secret `VORTEX_SIGNING_KEY`) verify on `vortex self-update`.

To rotate:

```bash
./scripts/sign.sh keygen
# → replace ReleaseSigningPublicKey with the new PUBLIC_KEY
# → set the new PRIVATE_KEY as the CI secret VORTEX_SIGNING_KEY
# → cut a new release so every binary carries the rotated public key
```

When `VORTEX_SIGNING_KEY` is unset, GoReleaser skips signing (`--skip=sign`)
and ships integrity-only checksums — but a binary with a pinned public key
will refuse unsigned updates (`ErrNoSignature`). Keep the secret configured
for production releases.

## Host keys (DevOps SSH)

When a server entry sets `known_hosts`, Gubern verifies the remote host key
against that OpenSSH known_hosts file. With no file configured, connections
use trust-on-first-use (TOFU): the first key seen for a host is pinned in
`<config dir>/gubern/ssh_known_hosts`, and a later connection that presents a
different key is refused as a possible man-in-the-middle (remove the host's line
from that file after a legitimate rebuild). Prefer an explicit known_hosts file
for production fleets.

## Multi-node & containment (honest boundaries)

Gubern is **production-ready for single-node** deployments. In a cluster,
Raft keeps its log, term, vote and snapshots on disk (`<cache>/gubern/raft/
<cluster>`, or `GUBERN_RAFT_DIR`), so a restarted node rejoins with its
history. **Approvals are replicated** through Raft: a decision made on any
node wins exactly once everywhere and wakes the run on the node where it
waits; a minority partition can read approvals but not decide them.

- Cluster mode needs `GUBERN_CLUSTER_SECRET` (32 random bytes as hex, the same
  on every node, e.g. `openssl rand -hex 32`); a cluster won't start without
  it. It encrypts gossip and signs writes a follower forwards to the leader
  (`POST /internal/cluster/apply`, HMAC-SHA256 over a timestamp and the body,
  60 s window). On a single node that route doesn't exist.
- Forwarded writes travel over the management API in plain HTTP: they are
  authenticated, not encrypted, so keep cluster traffic on a private network.

**Identity and API keys are replicated** too: a key or paired phone works on
every node, a revoked key is refused everywhere, and a pairing code can be
redeemed once cluster-wide. Only bcrypt hashes travel; plaintext keys never
leave the node that issued them. Identity writes replicate as recorded SQL
statements with row-count checks, so a write that raced another node's fails
with a conflict on every node instead of half-applying. The node that
bootstraps a cluster seeds it with its existing people and keys.

- `gubern identity` (the local, offline admin command) edits only this
  node's files; in a cluster, manage identity through the API instead.

**Runs move when a node dies:** each /agent run's lease and latest
checkpoint are replicated; when its node leaves, the session's home node
among the survivors resumes it from the checkpoint (nothing that may already
have run is repeated). An approval is acted on once: by the run that waited
for it, or by the resumed run if that node died first, never both.

The audit and event logs and quota state are still per node. Agent tools use allow-lists,
approval gates and environment scrubbing everywhere. On Linux, commands also
run in a bubblewrap sandbox (namespaces, read-only system, private home); on
Windows a Job Object contains processes and memory but not files or network
unless AppContainer is enabled; macOS has no sandbox adapter yet.

## Reporting vulnerabilities

See [SECURITY.md](../SECURITY.md) for private reporting.
