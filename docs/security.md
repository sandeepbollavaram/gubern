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

Provider keys in the key-slot store (`gubern keys`) are sealed the same way and
bound to their slot, provider and address, so a key that was changed, moved to
another slot or pointed at another address no longer opens. Keys stored by
earlier versions, which were encrypted but not authenticated, are sealed the
first time this version opens the store; `keyslots.sealed` beside the master
key records that, and an unsealed key is refused from then on. An earlier
version can't read sealed keys: add the slots again if you go back, and also
after restoring a key store that an earlier version made. A key that was stored
under another master key can't be read and has to be added again; if none can be
read, nothing is changed and putting the right master key back is enough.

An SSH password written under `servers` in the config still works, but startup
and `gubern check` warn about it: anyone who can read the file can read the
password. Use `key_path`.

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

### Auto-approve (off by default)

The owner can let routine approvals be decided automatically: Inbox → **Auto-approve…**
in the dashboard, or `PUT /api/approvals/auto {"enabled":true}`.

- **Who decides.** Each new approval is approved at once, through the same decision
  path as a person. The decision is made as the owner who turned it on, and the
  approval service's authorizer applies that person's own rights. It never approves
  what they couldn't.
- **What still applies.** Sandbox and policy denials happen before an approval exists.
  An action whose hash changed after approval still doesn't run.
- **What it never decides.** Only a person decides these:
  - shell commands (`run_terminal`, `run_command`, and any approval that carries a
    command, whatever its tool is called; owner decision F8, 2026-11-29);
  - app builds (`build_app`), which run build scripts the model wrote;
  - commands on execution nodes (`node_run`);
  - the ask-always actions (deletions, pushes, installs, restores, config changes,
    DevOps, network widening);
  - browser and connector actions;
  - escalations after untrusted content.

  The approval service refuses an automatic decision of these, and never consumes one
  stored as automatic. Read-only typed tools (`read_file`, `list_directory`,
  `git_status`, `git_diff`, search) need no approval at all. Inside an L3/L4 grant, a
  command the person listed word for word at the PC runs unasked; any other command
  asks.
- **Turning it on.** It needs a person's own credential holding `system:manage`, such
  as the dashboard session or an API or CLI key. A paired phone can't turn it on, not
  even the owner's, so a lost phone can't switch approvals off for everything.
- **Turning it off.** Anyone who may decide approvals can turn it off, from the
  dashboard banner or the phone's banner.
- **Record.** Every change is audited (`approvals.auto_approve_on`/`_off`, with where it
  came from). Every automatic decision is audited as `approval.approved` with
  `via: auto`. While it's on, the dashboard shows a red banner on every page, the phone
  shows a warning on Home, Inbox and Settings, and the server logs a warning at start.
- **Storage.** The switch lives in `auto-approve.json` beside `approvals.db`. If that
  file is unreadable or edited by hand, the server keeps the switch off and logs an
  error.

### PC files from devices (off by default)

The owner can let paired devices reach this computer's files: dashboard → **Files**, set to
**Read only** or **Read & write**. The API is `/api/files/*`, and the switch is
`PUT /api/files/access {"mode":"off|read|write"}`.

- **Scope.** Every drive and folder is reachable, except Gubern's own state: its data
  directory, its config and cache directories, the OS-default per-user `gubern` and
  `vortex` folders, and any folder named `.secrets`. Paths go through symlinks before
  that check, so a link can't reach a protected place. Protected folders are listed with
  a lock and can't be opened.
- **Turning it on.** It needs a person's own credential with `system:manage`. A paired
  phone can never turn it on.
- **Turning it off.** Anyone with `files:read` can turn it off, including the phone.
- **Permissions.** `files:read` and `files:write` are part of a new phone's default
  limit. A phone paired before this has neither, and must be paired again to use Files.
- **Safe downloads.** File contents are always sent as `application/octet-stream`
  attachments, with `nosniff` and a sandbox CSP, so an `.html` or `.svg` file from disk
  can never run as a page on the management API's origin.
- **Limits.** Uploads and saves go through a temporary file and a rename, up to 50 MB.
  Downloads go up to 200 MB. Deletes take a file or an empty folder only, never
  recursively.
- **Record.** Every list, read, write, mkdir, rename and delete is audited (`files.*`,
  with the device), as is every refusal of a protected path (`files.refused`) and every
  switch change (`files.access_*`). While it's on, the dashboard shows a banner on every
  page, the phone shows it on the Files tab, and the server logs a warning at start.

## Audit log

An entry's text often comes from a request, so every field is bounded: one too
long to keep is cut and records its size and SHA-256, and text is made valid
UTF-8 before it is signed. A large entry can't make the log unreadable.


Verification rejects duplicate JSON keys in any object, including inside arrays.
Keys are compared after JSON decoding, so `"a"` and `"\u0061"` are duplicates.
`"A"` and `"a"` are distinct. A log with duplicates can still be opened, queried
and appended to. Verification reports the first ambiguous entry as modified.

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

### Audit-key rotation

The audit log's signing key can be rotated without rewriting anything:

- **How a rotation is recorded.** A rotation is itself an entry, `audit.key.rotated`, signed with the old key. It names the new key's identifier, its fingerprint and a proof made with the new key.
- **Entries after it.** They are signed with the new key and name it (`"kid"`, format `"v":3`). Earlier entries keep their original signatures.
- **What `gubern audit verify` checks:**
  - every historical key, kept in `audit-keys.json` beside the log;
  - that each handover matches its fingerprint and proof.
- **What it refuses:**
  - a missing or substituted key;
  - a key change without a rotation entry;
  - an entry signed by a revoked key after its revocation.
- **Starting a rotation.** Only a person at the computer can propose one (`POST /api/maintenance/audit-key` with a reason). With at-PC confirmation on (below), the person confirms that exact rotation with Windows Hello first. It runs once, after an approval that only a person can decide, and only if the key it replaces is still current.
- **Back up `audit-keys.json` with the log.** Without it, rotated history can't be verified, and the server refuses to write new audit records until the key file is restored.
- **Until the first rotation nothing changes.** The log is written exactly as before.

### At-PC confirmation (Windows Hello; off by default)

Privileged operations at the computer (today: audit-key rotation) can require a WebAuthn confirmation with user verification, bound to that one operation. Turn it on with `security: presence: enabled: true`.

- **Where it happens.** A separate listener, `127.0.0.1:9091` by default, serves one page at `http://localhost:9091/confirm`. The page shows the exact operation, its action hash, the reason, the expiry and the enrolled authenticators. The WebAuthn RP ID is `localhost`.
- **What that listener refuses:**
  - any address but IPv4 loopback;
  - a Host other than `localhost:<port>`, which blocks DNS rebinding;
  - POSTs without the exact Origin, without the page's header or with a cross-site fetch;
  - forwarding and proxy headers;
  - API keys and device tokens;
  - CORS.

  Bodies are small and rate-limited, the CSP is strict, and the request ID travels only in the URL fragment.
- **What the server verifies:**
  - the challenge: single use, issued and held by the server, 2 minutes;
  - the origin and RP ID;
  - the signature with the enrolled public key;
  - the user-present and user-verified flags;
  - the credential's owner and revocation;
  - the sign counter (a counter that goes backwards is refused);
  - that the confirmation came from the same dashboard session and owner that asked.

  A confirmation is consumed once, for the operation whose hash it was made for. If the operation changed in the meantime (for example, the key rotated), it is refused. The operation's own approval is still required afterwards.
- **What it doesn't prove.** The authenticator's attestation isn't checked, so the server can't prove the hardware is Windows Hello or how the user was verified. Both the page and Settings say so.
- **Enrollment.**
  - Run `gubern presence enroll-code` in a terminal on the computer: it prints a one-time code, valid for 10 minutes, and only its hash is stored.
  - Start the enrollment in Settings, Advanced, then type the code on the page and use Windows Hello.
  - A second authenticator also needs a confirmation from one that's already enrolled.
  - Backup-eligible (synced) credentials are refused unless `allow_backup_eligible` is set.
  - An API key alone can't enroll, replace or revoke a credential.
- **Lost device.** `gubern presence enroll-code --recover` issues a recovery code. Enrolling with it revokes every earlier credential. The last active credential can't be revoked from the dashboard.
- **Failures.** Every enrollment, confirmation, refusal and revocation is written to the audit log; if the audit can't be written, nothing changes. If confirmation is on but its listener can't start, at-PC operations are refused rather than falling back to the API-key step-up.
- **While it's off.** The API-key step-up applies. A script that holds the owner's key can pass that step-up, which is why turning confirmation on is recommended once Windows Hello is set up.

## Transport security

- **Management API.** Plain HTTP binds `127.0.0.1:9090` by default, so only
  this machine can use it. Other devices (the phone app, a dashboard on
  another computer) use the **TLS listener**, `GUBERN_API_TLS_LISTEN` (for
  example `0.0.0.0:9443`, or a VPN address).
  - Its certificate comes from a separate internal CA kept in its own
    encrypted store. It is valid for two years and stays the same across
    restarts and address changes.
  - Pairing links carry the listener's `https` address and the certificate's
    SHA-256 (`fp=`), and the app accepts exactly that certificate.
  - When the certificate nears expiry it is reissued, and devices pair again.
  - Both listeners bind exclusively: another program can't bind the same
    port on a more specific address and receive loopback traffic (on Windows,
    `SO_EXCLUSIVEADDRUSE`). Authentication and authorization are the same on
    both.
  - `GET /api/status` reports the machine name and the fingerprint
    (`machine`), and every approval carries the same `machine` so a person
    can see which computer an action is for.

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

## Agent browser sessions

With `agents.local_tools.browser: auto`, agents can keep a browser session open across the steps of a run. Each session runs its own Chrome with a fresh profile.

- **Reading needs no approval.** A snapshot (URL, title, visible text, accessibility tree, screenshot) or an element inspection changes nothing. Field values are never read. What a page says counts as untrusted content: after a run reads a page, its consequential actions need a person.
- **Acting always asks.** Navigating, clicking, typing, pressing keys, scrolling, hovering and choosing options are each previewed before they run. The preview shows:
  - the session, the page, its origin and the target element;
  - the exact text or key;
  - the expected effect, and whether information may leave;
  - a screenshot with the agent's cursor, drawn by Gubern rather than the page.

  The approval covers only that action on that page and element. If anything changed by the time it runs, the action is refused as stale, and a person must approve a fresh one. Each approved action runs once.
- **Consequential actions need a person.** Submitting a form, a button that submits, Enter in a field, and controls named like send, buy, pay, delete, sign in or publish need explicit human approval. Auto-approve and autonomy levels L3 and L4 can't satisfy it.
- **What agents never do:**
  - type into password, one-time-code, card, account or identity fields;
  - type anywhere on a page with a password field (sign-in and sign-up forms);
  - type into embedded frames;
  - type into a field Gubern can't classify; you have to type there yourself.

  Uploads and downloads are blocked, dialogs are dismissed, and pop-up windows are closed.
- **Navigation:**
  - Only http(s) URLs are opened.
  - Every page load, link, form post and redirect hop must stay on an origin that an approval covered. Anything else is blocked.
  - Every connection goes through a filter that refuses private, internal, loopback and link-local addresses after DNS resolution.
- **Sessions are owned.** Each session belongs to the person and the run that opened it. Another user or run can't use it. The next run of the same conversation can take it over after the first ends. The dashboard's Browser page shows only your own sessions.
- **Cleanup:** a session closes, and its profile (cookies, storage, history) is deleted, when:
  - you close it, or the run closes it;
  - the run is cancelled or fails;
  - it has been idle for 5 minutes;
  - the emergency stop is used;
  - Chrome crashes;
  - Gubern stops.

  On Windows, Chrome helper processes left behind by a crash are stopped first. Profiles left by a Gubern process that died are deleted at the next start, and nothing is restored after a restart.
- **Limits:**
  - three sessions at a time, one tab each;
  - a session whose run has ended may be closed to make room;
  - 20-second actions;
  - screenshots up to 200 KiB, page text up to 32 KiB.

## Model evaluation

`POST /api/models/evaluate` (Models page → **Evaluate**) asks one local model
five fixed tool-calling questions. Only the replies are read: **no tool is
executed**. Only a model on this computer or its private network is evaluated,
so nothing leaves it and nothing costs money. The result is measured on this
machine, shown with its date and score, and a model that couldn't make a valid
tool call is no longer used for runs that need tools. It needs `system:manage`,
is audited, and is refused during the emergency stop. Results last until the
server restarts.

## Language servers

The code tools (`lsp_diagnostics`, `lsp_navigate`, and Studio's problems and
navigation) ask for no approval, so they only start a server that can't run the
project's code.

- **Go (`gopls`)** starts by default, with `GOTOOLCHAIN=local`, `GOPROXY=off`,
  `GOFLAGS=-mod=readonly -buildvcs=false` and `CGO_ENABLED=0`: it downloads
  nothing, edits no `go.mod` and runs no C compiler.
- **Rust, TypeScript/JavaScript and Python** servers can run code from the
  project (build scripts and `.cargo` settings, the project's TypeScript
  plugins, lint hooks in its files). They don't start unless you name them in
  `agents.lsp.project_code`. Do that only for code you would run yourself: an
  agent that writes such a file then gets it run by the next check, with no
  approval. Language servers are not sandboxed.
- No language server receives provider keys or other server secrets.
- Navigation lists only places inside the workspace and outside Gubern's own
  state. Hover text comes from the language server and may describe code from
  your dependencies.

## Agent sandbox

- Sandbox filesystem tools confine writes to a sandbox dir (lexical + symlink
  escape checks).
- Local FS/terminal tools: set `agents.local_tools.trusted_root` in `gubern.cue`
  (or `GUBERN_AGENTS_LOCAL_TOOLS_TRUSTED_ROOT`) to confine paths to that
  workspace (lexical + symlink checks). When unset, absolute paths are allowed
  after approval (approval remains the primary control). The agent team
  (`gubern start --team`) writes files without asking, so it always stays in
  `trusted_root`, or in the work folder when that is unset. `auto_mode` may waive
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
  `run_command` (background sub-agents) and Forge builds use it too.
- **Opt-in isolation.** Set `agents.local_tools.sandbox.mode: "isolated"` to
  require filesystem isolation at startup. This needs bubblewrap on Linux or
  `windows: "appcontainer"` on Windows. A Job Object alone is insufficient.
  Network access is configured separately. Forge refuses builds it cannot
  isolate, including Flutter builds. It covers agent commands, background
  sub-agents and Forge only: MCP connectors, language servers, the agent
  browser and execution nodes keep their own boundaries, described below.
  The typed git tools (`git_*`, run checkpoints) start git outside the
  sandbox; they go through `internal/gitsafe` instead (no hooks or
  fsmonitor, no repository-supplied programs, no local or file remotes).
- **Windows AppContainer grants.** Gubern records a permission change before
  applying it and checks interrupted grants against the ACL on startup. Removing
  a workspace through the API revokes its recorded grants, deletes its
  profile, and refuses further commands from runs that were still using it. A
  folder that was moved on the same disk is found by its identity and cleaned
  where it is now; a folder put in its place is left alone. A grant that can't
  be reached (its disk is gone) is reported, and the workspace's path gets a
  new profile identity, so the old grant can't come back to life. Changes to
  folders that contain one another are made one at a time. If cleanup fails,
  the workspace stays removed and the API response and `workspace.removed`
  audit detail report the error. Writable folders are never reached through a
  link; read-only ones (`read_paths`, a program's folder) may be, unless the
  link is inside a folder a command can write.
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
  Flutter writes into its own SDK folder. With an isolating adapter, Forge
  refuses Flutter in `"isolated"` mode and runs it unsandboxed in other modes.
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

A build with **no** pinned key can't authenticate a release: the checksum it
checks comes from the same release. `gubern self-update` therefore refuses to
install in that state, unless you pass `--allow-unsigned` to accept
integrity-only checking. Updates stay blocked until the owner pins the key.

## Host keys (DevOps SSH)

When a server entry sets `known_hosts`, Gubern verifies the remote host key
against that OpenSSH known_hosts file. With no file configured, connections
use trust-on-first-use (TOFU): the first key seen for a host is pinned in
`<config dir>/gubern/ssh_known_hosts`, and a later connection that presents a
different key is refused as a possible man-in-the-middle (remove the host's line
from that file after a legitimate rebuild). Prefer an explicit known_hosts file
for production fleets.

## Execution nodes (experimental; off by default)

With `nodes: { enabled: true }`, another machine can run shell commands that a
person approved here. Without that setting there are no node routes, no files
and no tool.

- **Enrolment.** A person at this computer makes a one-time code (10 minutes,
  one use; `POST /api/nodes/codes`). On the other machine:
  `gubern node join --server https://<server>:9443 --fingerprint <sha256> --state <folder>`
  with the code in `GUBERN_NODE_CODE`, then
  `gubern node run --state <folder> --workspace <folder>`.
- **Identity.** Each node has its own key, which can only poll for its calls and
  report results. It can't read anything else, sign in or approve, and no person
  or role holds that scope.
- **Approval.** Every `node_run` call asks a person, who sees the machine and the
  exact command. Auto-approve and L3/L4 grants never answer it.
- **Grants.** The server signs each approved call for one node, valid for two
  minutes. The node checks the signature, node, cluster, command hash and expiry,
  and records the grant on disk before running it, so it runs once.
- **Private files.** `join` needs a new or empty state folder and gives it its
  own permissions (this account and SYSTEM, or mode 0700); a node whose key or
  records others can read refuses to start, as does the server for its grant
  key. The workspace may not hold the Gubern program.
- **Commands.** On Windows a node doesn't search the working folder for a
  program named without a folder: write `.\script.cmd` to run one from the
  workspace.
- **Isolation.** A node runs commands only inside an isolating sandbox (Linux:
  bubblewrap; Windows: AppContainer) and refuses to start without one. The
  workspace is the only writable folder; there is no network. Keep the state
  folder outside the workspace (enforced). `--deny <text>` lets the node's owner
  refuse commands containing that text.
- **Stopping.** The emergency stop, revoking the node
  (`DELETE /api/nodes/{id}`), or losing the server for 10 seconds kills what the
  node is running. A command a node received but never reported is shown as
  unknown and is never re-run.
- **Network.** Nodes dial out; they need no open port. Use HTTPS with the
  certificate fingerprint (plain HTTP only to this machine). The server accepts
  node traffic from this machine and private networks only. Don't expose it to
  the internet.
- **Limits of this first stage.** One command tool only (no file or workspace
  sync, no streaming output); a bearer key over pinned TLS rather than client
  certificates; the node keeps a local log but doesn't ship its own audit
  records. One intermediate security review has been done and its findings fixed;
  the final review has not. Tested only between two folders on one machine.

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
  (`POST /internal/cluster/apply`, HMAC-SHA256 over the member it is for, a
  timestamp, a single-use nonce and the body, 60 s window). Over plain HTTP a
  write is also good for one run of the leader's process, so a captured one
  can't be played to it again after a restart. On a single node that route
  doesn't exist.
- By default forwarded writes travel over the management API in plain HTTP:
  they are authenticated, not encrypted, so keep cluster traffic on a private
  network, or set `cluster.forward_transport: "mtls"` on every member. Writes
  then go over TLS 1.3 to a listener of their own and the management API's
  route answers 404. The certificates are derived from the cluster secret: they
  prove membership, and anyone who has the secret can be any member.
- Raft between members always runs over mutual TLS with certificates derived
  from the cluster secret: a connection that can't prove it holds the secret
  never reaches Raft, and connections that stay silent give way to others, so
  they can't keep members out. Members of earlier versions, whose Raft port was open to
  anyone who could reach it, can't join.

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
