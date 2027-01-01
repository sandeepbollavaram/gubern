# Configuration

Gubern reads a single [CUE](https://cuelang.org) file (default
`gubern.cue` / `/etc/gubern/gubern.cue`). CUE gives schema validation and
clear errors. Validate without starting:

```bash
gubern check --config gubern.cue
```

Reload a running server after editing (no restart, never drops connections):

```bash
gubern reload
```

## Top-level sections

```cue
cluster:       { ... }   // node + cluster identity
tls:           { ... }   // certificate provider
routes:        [ ... ]   // proxy listeners
security:      { ... }   // edge protection, blocklists
secrets:       { ... }   // declared secret keys + injection
observability: { ... }   // logging, metrics, tracing
```

### cluster

```cue
cluster: {
  name: "my-cluster"   // identity; shown in /api/status
}
```

> **Note:** the cluster name is **not** a secret and is no longer used to derive
> any encryption key (see [security.md](security.md)). At-rest keys come from a
> random master key.

`cluster.forward_transport` is how a member sends its writes to the leader:
`"http"` (the default) signs them but anyone on that network can read them;
`"mtls"` encrypts them on a separate listener (`forward_port`, default 7948, on
`GUBERN_CLUSTER_BIND`) where both ends prove that they belong to the cluster.
Whoever holds the cluster secret can be any member, so guard it. Use the same
value on every member: mixed clusters refuse each other's writes. The cluster
name must then be 1 to 255 characters from `a-z`, `0-9`, dot, hyphen and
underscore. Open the port between members only, and keep their clocks within a
minute of each other: a forwarded write older than that is refused.
Members of this version and earlier ones can't forward to each other in either
mode, so upgrade all members together with writes paused.

Raft's port (7947) always uses mutual TLS with certificates derived from
`GUBERN_CLUSTER_SECRET`, whatever `forward_transport` says, and gossip (7946) is
encrypted with the same secret. Still open the cluster's ports to members only.
A member that can't prove itself is logged (`raft: refused a connection`, at most
once a minute): check that the secret and the cluster name are the same and that
the clocks differ by less than about four hours. A machine you take out of the
cluster still knows the secret, so change it on the others.

A member's ID comes from its hostname, and two members with one ID can't form a
cluster. Rented servers are often all called the same: give each its own
`GUBERN_NODE_NAME` before it first starts (it is part of the ID that the cluster
and the machine's certificates use, so don't change it later).

### tls

```cue
tls: {
  provider:    "internal"   // "internal" | "letsencrypt" | "zerossl"
  acme_email:  "you@example.com"
  min_version: "TLS1.2"     // "TLS1.2" | "TLS1.3"
}
```

- `internal` — a local CA issues certs (great for dev / mTLS mesh).
- `letsencrypt` / `zerossl` — ACME, requires a reachable HTTP-01 challenge.

TLS is hardened by default: forward-secret ECDHE-only cipher suites, 24h
session-ticket-key rotation.

### routes

```cue
routes: [
  { name: "web",  protocol: "https", listen: 443,
    backends: [{ host: "127.0.0.1", port: 8080 }] },
  { name: "db",   protocol: "tcp",   listen: 5432, mtls: true,
    backends: [{ host: "127.0.0.1", port: 5432 }] },
  { name: "edge", protocol: "h3",    listen: 8443,
    backends: [{ host: "127.0.0.1", port: 9000 }] },
]
```

Protocols: `http`, `https`, `tcp`, `udp`, `h3` (HTTP/3 over QUIC), `grpc`. Set
`mtls: true` to require a client certificate from the cluster CA. It applies to
`tcp`, `https`, `h3` and `grpc` routes; a plain `http` or `udp` route with `mtls: true`
fails to start, as does any mTLS route when no cluster mTLS config is available.

A `grpc` route takes TLS and HTTP/2 on the edge and speaks cleartext HTTP/2
(h2c) to the backends, so keep them on this machine or a private network. Calls
are not cut by the server's ordinary timeouts: only the caller's deadline and
the route's own `timeout` end them, or `idle_timeout` (default `15m`) when
nothing is sent either way for that long. HTTP/2 pings don't count as use, so a
stream that stays silent for hours needs a longer `idle_timeout`. At most 4096
calls are open at once on a route, and 512 from one address. Refusals (rate
limit, policy, no backend) come back as gRPC statuses. `health_check` uses the standard gRPC health
service, and its `path` is ignored. Plugins are refused on these routes.

On `https`, `http`, `h3` and `grpc` routes a caller can't tell a backend who it
is: headers such as `X-Real-IP`, `Forwarded`, `X-Forwarded-Client-Cert`,
`True-Client-IP` and `CF-Connecting-IP` are dropped and `X-Real-IP` is set to the
address Gubern saw. `X-Forwarded-For` is kept as a chain with that address added
last (on `grpc` routes it holds that address only), so trust only its last entry.
Behind a load balancer or CDN that address is the balancer's.

### security

```cue
security: {
  rate_limit: { rpm: 600, burst: 100 }
  ip_blocklist: ["10.0.0.0/8"]
  ip_allowlist: []           // when non-empty, only these are allowed
  block_tor: false
}
```

The management API additionally enforces per-API-key and global rate limits and
per-IP burst auto-banning (>100 req/s → 5-min ban).

`security.presence` turns on at-PC confirmation with Windows Hello. It is off by default. See [security.md](security.md#at-pc-confirmation-windows-hello-off-by-default).

```cue
security: presence: {
  enabled:               false              // default
  listen:                "127.0.0.1:9091"   // IPv4 loopback only; the page is http://localhost:9091
  allow_backup_eligible: false              // synced passkeys refused; device-bound only
}
```

### secrets

```cue
secrets: {
  store: "local"          // "local" | "vault" | "aws-ssm" | "gcp-sm"
  keys:  ["db_password", "jwt_secret"]
}
```

At startup Gubern checks which declared keys are set and warns about the
missing ones; it never passes secret values to other processes.

`inject_env` is no longer supported. It used to be documented as injecting
secrets into managed processes, but nothing ever did that, so it was removed.
A config that still sets it loads, and `gubern start` and `gubern check` warn
that it is ignored (as does a set `GUBERN_SECRETS_INJECT_ENV`).

Only the backend **selection** lives in config. All credentials/endpoints come
from the environment, never the config file. Set values with:

```bash
gubern secret set db_password 's3cret' --expires-in 90d --rotate-every 30d
```

### agents

| Field | Default | Meaning |
|---|---|---|
| `local_tools` | | Workspace trust (`trusted_root`, `auto_mode`), the command sandbox, and the browser tool. |
| `policy.deny_tools` / `policy.ask_tools` | `[]` | Tools that never run, and tools that always need an approval. |
| `legacy_dispatch` | `false` | One engine. **Changed:** the default was `true`. Now every chat message that isn't an explicit command runs as an agent-loop run: the model picks the tools, under the same approvals, with step events, live output and checkpoints. `true` brings back the old keyword dispatcher, which sends research, DevOps, pipeline, build and file phrases straight to their own handlers. It is a temporary compatibility setting and will be removed. `/agent`, `/team`, `/orchestrate` and the local slash commands (`/ls`, `/run`, …) behave the same either way. The loop offers the specialists as typed tools (`research`, `build_app`, `run_pipeline`, `devops_*`), each behind the same decision point and approvals, and an orchestration's tasks run as child runs. In an `assist` chat the loop is read-only, but research is still offered: the query the model wrote is shown for approval before it goes to web search. |
| `memory_compiler` | `"new"` | How each agent-loop turn's prompt is built. **New:** `"new"` uses the context compiler. The rules, the request and a short run ledger (how many tool results were observed, and what a completion check verified) are always sent. The newest turns are kept while they fit the model's context window, and the latest step is always kept. Older turns are left out first, with a note saying so. The window comes from the model registry (probe local models with `POST /api/models/probe`); when it is unknown, nothing is left out. Each turn's prompt structure (tiers, sizes, why each is included; never content) shows in the run view. `"legacy"` sends every message every turn, as before. |
| `default_mode` | `"assist"` | The mode a new chat starts in: `ask` answers only, `assist` reads and prepares, `operate` may change things behind approvals. **Changed:** the default was `operate`; it is now `assist` (Gubern's autonomy level L1). Set `default_mode: "operate"` to keep the old behaviour. |
| `channel_mode` | `"assist"` | The mode a message from Telegram, Discord, Slack or WhatsApp runs in. **Changed:** channel messages used to run as `operate`. |
| `channel_modes` | | Per-channel override, for example `channel_modes: telegram: "operate"`. Only `telegram`, `discord`, `slack` and `whatsapp` are accepted. |
| `default_autonomy_level` / `channel_autonomy_level` | | The canonical form of the two modes above, and wins over them when set: `"L1"` (Assisted, the same as `assist`) or `"L2"` (Approval, the same as `operate`). L0 (Manual), L3 (Autonomous) and L4 (Continuous) aren't available yet and are refused. The API takes the same values as `autonomy_level` on `POST /api/agents/submit`, and reports the chat's level in the `X-Gubern-Autonomy-Level` header. |

Set `agents.local_tools.sandbox.mode: "isolated"` to refuse startup unless Linux bubblewrap or Windows AppContainer provides filesystem isolation. On Windows also set `agents.local_tools.sandbox.windows: "appcontainer"`. The defaults remain `"auto"` and `"job"`. Unlike `"required"`, `"isolated"` rejects a process-only Job Object. Network access is a separate setting, and Forge refuses builds it cannot isolate.

Gubern's own files are protected: agent file tools and PC file access can read, but never change, its active configuration, its executable and its data directories (keys, identities, approvals, audit log). Change the configuration on the computer itself.

A change that can't be recorded in the audit log doesn't run: if the log can't be written, consequential actions (file changes, commands, pushes, turning switches on) are refused, and reads continue.

### observability

```cue
observability: {
  log_level: "info"            // debug | info | warn | error
  log_sink:  "stderr"          // stderr | file
  metrics:   true              // Prometheus at /metrics
  tracing:   { enabled: false, otlp_endpoint: "" }
}
```

## Environment variables

| Variable | Purpose |
|---|---|
| `GUBERN_MASTER_KEY` | Inline master key (hex/base64). Overrides the key file. |
| `GUBERN_MASTER_KEY_FILE` | Path to the master key file. |
| `GUBERN_TRUST_LOOPBACK` | `false` to require auth on the control plane even from loopback. |
| `GUBERN_API_TLS_LISTEN` | Address(es) of the management API's TLS listener for other devices: one, or several separated by commas (for example `0.0.0.0:9443`, or `192.168.1.20:9443,100.101.102.103:9443` for a LAN and a Tailscale address). Off when unset. Every listener serves the same certificate. See [remote-access.md](remote-access.md). Pairing links then use it and carry its certificate fingerprint, which the phone pins. See [security.md](security.md#transport-security). |
| `GUBERN_PUBLIC_URL` | Address(es) other devices and webhooks use to reach this server. The first is used for Telegram's webhook and as the pairing link's main address; further entries, separated by commas (for example a Tailscale MagicDNS name), are alternates the phone tries when the first can't be reached. See [remote-access.md](remote-access.md). |
| `GUBERN_API_LISTEN` | Management API address (plain HTTP). Default `127.0.0.1:9090`, this machine only: other devices reach Gubern over the TLS listener (`GUBERN_API_TLS_LISTEN`). Set `:9090` to listen on every interface in plain HTTP, as releases before this one did (not recommended). `gubern stop`, `status`, `reload`, `ui` and `code` read it too, so set it in the shell you run them from (or pass `--api-port` / `--addr`). |
| `GUBERN_EDGE_BIND_HOST` | Interface the edge listens on: route listeners and the ACME challenge server on :80. Default empty (all interfaces); set an address such as `10.0.0.5` or `127.0.0.1` to restrict it. |
| `GUBERN_ANTHROPIC_KEY`, `GUBERN_OPENAI_KEY`, `GUBERN_DEEPSEEK_KEY`, `GUBERN_GEMINI_KEY`, `GUBERN_GROQ_KEY`, `GUBERN_OPENROUTER_KEY` | AI provider keys. |
| `GUBERN_BEDROCK_REGION` + `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | AWS Bedrock. |
| `GUBERN_AZURE_OPENAI_KEY` / `_ENDPOINT` / `_DEPLOYMENT` | Azure OpenAI. |
| `GUBERN_TELEGRAM_TOKEN`, `GUBERN_TELEGRAM_DEFAULT_CHAT` | Telegram bot. |
| `GUBERN_TELEGRAM_ALLOWED_IDS` | Comma-separated chat and user IDs allowed to command the bot. Empty allows nobody. The sender's own user ID must be listed for both messages and approval buttons; in a group chat, list the group ID **and** each member allowed to command the bot. |
| `GUBERN_TELEGRAM_SECRET` | Secret Telegram sends with each webhook update (`secret_token`); `/webhook/telegram` refuses updates without it. Unset: a random one is generated per start and registered when Gubern sets the webhook itself (`GUBERN_PUBLIC_URL`). Set it if you register the webhook yourself. |
| `GUBERN_WA_PHONE_ID`, `GUBERN_WA_TOKEN` | WhatsApp Cloud API (outbound messages and alerts). |
| `GUBERN_WA_APP_SECRET` | Verifies `X-Hub-Signature-256` on inbound messages. **Required for `/webhook/whatsapp` to be mounted**; without it, WhatsApp is outbound-only. |
| `GUBERN_WA_VERIFY_TOKEN` | Token for Meta's webhook verification handshake. An empty token never matches. |
| `GUBERN_WA_ALLOWED_NUMBERS` | Comma-separated sender numbers allowed to drive the agent (any formatting; digits are compared). Empty allows nobody: a valid signature only proves Meta delivered the message. |
| `GUBERN_SLACK_WEBHOOK` | Slack incoming webhook for outbound alerts. |
| `GUBERN_SLACK_SIGNING_SECRET` | Verifies slash-command requests. **Required for `/webhook/slack` to be mounted**; without it, Slack is outbound-only. |
| `GUBERN_SLACK_ALLOWED_USERS` | Registered Slack operators (comma-separated): full access, i.e. agent requests, `deploy`, `reload`. Each entry is a user ID (`U012AB`) or team-scoped (`T012AB:U012AB`). **Empty allows nobody**: unregistered people can only run `/vortex whoami`, which prints the IDs to register. |
| `GUBERN_SLACK_READONLY_USERS` | Slack users who may run `status`, `logs` and `help` only. Same format. |
| `GUBERN_SLACK_ALLOWED_TEAMS` | Optional: restrict all registered users to these workspace (team) IDs. |
| `GUBERN_STUDIO_WORKSPACE` | Enables Studio under `/studio/` (browser terminal, git panel, DB console, and code-server if installed) for this directory. Off when unset. Admin API keys only: the terminal is a shell that bypasses the approval gate. code-server listens on a Unix socket in a private directory (Windows: a random loopback port protected by a random per-launch password that Gubern signs in with for you), never on a public or fixed port. |
| `GUBERN_STUDIO_DB_READONLY` | Reserved. The Studio DB console lists mTLS TCP routes but ships no database driver, so it runs no queries yet; when one is added, this defaults to read-only. |
| `GUBERN_SECRET_STORE`, `GUBERN_AUDIT_LOG`, `GUBERN_MTLS_STORE` | Relocate on-disk state. Relocated state stays protected: agent and PC-file tools can't read or change it. A store that is a folder (secret, mTLS, plugin, raft, policy) is protected as that folder; for a file (the audit log and its `audit-keys.json`, `GUBERN_MASTER_KEY_FILE`, `GUBERN_NAMESPACE_STORE`) the whole folder that holds it is protected, so give relocated state a folder of its own, never a project or home folder. |

Environment variables always take precedence over the saved `gubern setup`
config.

## Execution nodes (`nodes`)

```cue
nodes: {
	enabled: false // default
}
```

`enabled: true` lets enrolled machines run commands a person approves
(experimental). See "Execution nodes" in `security.md` before turning it on.
It takes effect at the next start.

## Language servers (`agents.lsp`)

```cue
agents: lsp: {
	// Servers that can run the project's code, allowed although the code
	// tools ask nobody. Default: none. Go's server needs no entry.
	project_code: [] // any of "rust", "typescript", "python"
}
```

See "Language servers" in `security.md`. It takes effect at the next start.
