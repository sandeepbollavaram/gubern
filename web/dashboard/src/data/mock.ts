// In-memory mock of the Gubern API for the Phase 1 prototype. It simulates
// streaming replies, grouped tool steps, approvals with a 10-minute timeout
// (one decided "in Telegram"), clarifying questions and a multi-step run so
// every flow in the UX spec can be clicked through without a server.
import type {
  ModelRegistry,
  AutoApprove,
  EmergencyStop,
  FileEntry,
  FilesAccess,
  Connector,
  Approval,
  AttentionItem,
  GubernClient,
  Identity,
  ModelInfo,
  Output,
  QuestionSet,
  RunPlan,
  SendOptions,
  SessionSummary,
  Skill,
  SystemSummary,
  TranscriptItem,
  ToolStep,
} from "./model";

const MIN = 60_000;
const DAY = 24 * 60 * MIN;
const now = () => Date.now();
let seq = 100;
const nextId = (p: string) => `${p}-${++seq}`;

interface State {
  sessions: SessionSummary[];
  transcripts: Record<string, TranscriptItem[]>;
  approvals: Record<string, Approval>;
  questions: Record<string, QuestionSet>;
  plans: Record<string, RunPlan>;
  outputs: Output[];
  running: Set<string>;
  spendToday: number;
}

const t0 = now();

const state: State = {
  sessions: [
    { id: "s-build", title: "Fix the failing build in ~/app", kind: "agent", status: "needs-approval", updatedAt: t0 - 2 * MIN, unread: true },
    { id: "s-health", title: "Weekly route health review", kind: "run", status: "running", updatedAt: t0 - 6 * MIN },
    { id: "s-backup", title: "Set up nightly backups", kind: "agent", status: "needs-answer", updatedAt: t0 - 14 * MIN },
    { id: "s-latency", title: "Why is the api route slow?", kind: "chat", status: "done", updatedAt: t0 - 3 * 60 * MIN, pinned: true },
    { id: "s-tls", title: "Rotate the TLS certificates", kind: "team", status: "done", updatedAt: t0 - 26 * 60 * MIN },
    { id: "s-deps", title: "Dependency audit for web/dashboard", kind: "agent", status: "failed", updatedAt: t0 - 50 * 60 * MIN },
  ],
  transcripts: {},
  approvals: {},
  questions: {},
  plans: {},
  outputs: [
    { id: "o-1", title: "Route health report: week 45", type: "report", at: t0 - 6 * MIN, sessionId: "s-health" },
    { id: "o-2", title: "api route: latency findings", type: "report", at: t0 - 3 * 60 * MIN, sessionId: "s-latency" },
    { id: "o-3", title: "gubern.cue: rate limit for /v1", type: "config", at: t0 - 27 * 60 * MIN },
    { id: "o-4", title: "Forge build #212 (linux/amd64)", type: "build", at: t0 - 30 * 60 * MIN },
  ],
  running: new Set(["s-health"]),
  spendToday: 1.2,
};

state.approvals["a-1"] = {
  id: "a-1",
  sessionId: "s-build",
  tool: "run_terminal",
  risk: "HIGH RISK",
  description: "Install a missing package and rebuild",
  command: "npm install left-pad && npm run build",
  workspace: "~/projects/app",
  requestedBy: "Chat “Fix the failing build in ~/app”",
  expiresAt: t0 + 8 * MIN,
  state: "pending",
};

state.transcripts["s-build"] = [
  { kind: "user", id: "m1", text: "The build in ~/app is failing since this morning. Find out why and fix it.", at: t0 - 4 * MIN },
  {
    kind: "tools",
    id: "m2",
    tool: "read",
    steps: [
      { id: "t1", tool: "read_file", label: "Read `package.json`", status: "ok", durationMs: 40 },
      { id: "t2", tool: "read_file", label: "Read `src/format.ts`", status: "ok", durationMs: 32 },
      { id: "t3", tool: "search_files", label: "Searched for `left-pad` in 214 files", status: "ok", durationMs: 380 },
    ],
  },
  {
    kind: "tools",
    id: "m3",
    tool: "run_terminal",
    steps: [
      {
        id: "t4",
        tool: "run_terminal",
        label: "Ran `npm run build`",
        status: "failed",
        durationMs: 6200,
        detail: "src/format.ts(3,22): error TS2307: Cannot find module 'left-pad' or its corresponding type declarations.\nFound 1 error.",
      },
    ],
  },
  {
    kind: "assistant",
    id: "m4",
    text: "The build fails because `src/format.ts` imports **left-pad**, which was removed from `package.json` in this morning's cleanup commit. The quickest fix is to install it again and rebuild. That runs a terminal command, so I need your approval.",
    at: t0 - 2 * MIN,
  },
  { kind: "approval", id: "m5", approvalId: "a-1" },
];

state.questions["q-1"] = {
  id: "q-1",
  sessionId: "s-backup",
  answers: {},
  questions: [
    {
      key: "what",
      title: "What should the nightly backup include?",
      options: [
        { value: "config", label: "Config and secrets", hint: "gubern.cue, API keys store, encrypted secrets" },
        { value: "data", label: "Config and data", hint: "Also the audit log, agent memory and conversation history" },
        { value: "all", label: "Everything", hint: "Includes plugin registry and TLS certificates" },
      ],
    },
    {
      key: "where",
      title: "Where should backups go?",
      options: [
        { value: "local", label: "A local folder", hint: "~/gubern-backups, kept for 14 days" },
        { value: "s3", label: "S3-compatible bucket", hint: "Needs a bucket and access key" },
      ],
    },
    {
      key: "when",
      title: "When should it run?",
      options: [
        { value: "0200", label: "02:00 every night" },
        { value: "0400", label: "04:00 every night" },
      ],
    },
  ],
};

state.transcripts["s-backup"] = [
  { kind: "user", id: "b1", text: "Set up nightly backups for this server.", at: t0 - 15 * MIN },
  { kind: "assistant", id: "b2", text: "A few quick questions so the backup does what you expect.", at: t0 - 14 * MIN },
  { kind: "status", id: "b3", text: "Asking a question", tone: "warning" },
];

state.plans["s-health"] = {
  sessionId: "s-health",
  steps: [
    { id: "p1", title: "Collect route list and health checks", status: "done" },
    { id: "p2", title: "Pull p50 / p95 latency for 7 days", status: "done" },
    { id: "p3", title: "Compare error rates against last week", status: "done" },
    { id: "p4", title: "Check certificate expiry for TLS routes", status: "current" },
    { id: "p5", title: "Flag routes with failing backends", status: "todo" },
    { id: "p6", title: "Suggest rate-limit changes", status: "todo" },
    { id: "p7", title: "Write the weekly report", status: "todo" },
  ],
  outputs: [{ id: "o-1", title: "Route health report: week 45 (draft)", type: "report", at: t0 - 6 * MIN }],
  used: [
    { label: "Workspace", value: "~/gubern" },
    { label: "Model", value: "claude-sonnet-5-5" },
    { label: "Tools", value: "metrics, read_file, tls" },
    { label: "Memory", value: "Read · project gubern" },
  ],
};

state.transcripts["s-health"] = [
  { kind: "user", id: "h1", text: "Run the weekly route health review and write a report.", at: t0 - 9 * MIN },
  {
    kind: "tools",
    id: "h2",
    tool: "metrics",
    steps: [
      { id: "ht1", tool: "metrics", label: "Queried route latency (7 days)", status: "ok", durationMs: 820 },
      { id: "ht2", tool: "metrics", label: "Queried error rates (14 days)", status: "ok", durationMs: 640 },
      { id: "ht3", tool: "tls", label: "Checked certificate for `api.example.com`", status: "running", startedAt: t0 - 40_000 },
    ],
  },
  {
    kind: "assistant",
    id: "h3",
    text: "Latency is flat week over week. Error rate on **api** rose from 0.2% to 1.4%, all from one backend. Checking certificates next.",
    at: t0 - 6 * MIN,
  },
];

state.transcripts["s-latency"] = [
  { kind: "user", id: "l1", text: "Why is the api route slow today?", at: t0 - 3 * 60 * MIN },
  {
    kind: "tools",
    id: "l2",
    tool: "metrics",
    steps: [
      { id: "lt1", tool: "metrics", label: "Queried p95 latency for `api`", status: "ok", durationMs: 510 },
      { id: "lt2", tool: "health", label: "Checked 4 backends of `api`", status: "ok", durationMs: 220 },
    ],
  },
  {
    kind: "assistant",
    id: "l3",
    text: "p95 latency on **api** went from 140 ms to 610 ms at 09:12. One backend, `10.0.0.7:8080`, is answering slowly (2.1 s average) while the other three are normal.\n\nOptions:\n1. Drain `10.0.0.7:8080` until it recovers.\n2. Lower its weight to 1 so it gets little traffic.\n\nI'd drain it. It's reversible, and the other three backends have headroom.",
    at: t0 - 3 * 60 * MIN + MIN,
  },
];

state.transcripts["s-tls"] = [
  { kind: "user", id: "c1", text: "Rotate the TLS certificates for all https routes.", at: t0 - 26 * 60 * MIN },
  { kind: "assistant", id: "c2", text: "Done. Rotated 3 certificates; the next expiry is in 89 days.", at: t0 - 26 * 60 * MIN + 4 * MIN },
  { kind: "user", id: "c3", text: "Now renew the wildcard certificate too.", at: t0 - 26 * 60 * MIN + 10 * MIN },
  { kind: "interrupted", id: "c4", runId: "r-demo-interrupted" },
  { kind: "user", id: "c4a", text: "Create notes.txt with today's certificate expiries.", at: t0 - 26 * 60 * MIN + 12 * MIN },
  { kind: "assistant", id: "c4b", text: "I created notes.txt with the three expiry dates.\nℹ This chat is read only: nothing on this computer was changed.", at: t0 - 26 * 60 * MIN + 13 * MIN },
  { kind: "readonly", id: "c4c", text: "This chat is read only: nothing on this computer was changed." },
  { kind: "changes", id: "c5", runId: "r-demo-changes" },
  {
    kind: "browser",
    id: "c6",
    url: "https://example.com/",
    title: "Example Domain",
    status: "ok",
    note: "hosts: example.com; blocked requests: 0",
  },
];

state.transcripts["s-deps"] = [
  { kind: "user", id: "d1", text: "Audit the dashboard's npm dependencies.", at: t0 - 50 * 60 * MIN },
  {
    kind: "tools",
    id: "d2",
    tool: "run_terminal",
    steps: [
      {
        id: "dt1",
        tool: "run_terminal",
        label: "Ran `npm audit --json`",
        status: "failed",
        durationMs: 30_000,
        detail: "npm error code ETIMEDOUT\nnpm error network request to https://registry.npmjs.org failed",
      },
    ],
  },
  { kind: "status", id: "d3", text: "Stopped: the npm registry did not respond (timeout after 30 s).", tone: "danger" },
];

// ---------------------------------------------------------------- events
const listeners = new Set<() => void>();
function emit() {
  for (const l of listeners) l();
}

function patchTranscript(id: string, fn: (items: TranscriptItem[]) => TranscriptItem[]) {
  state.transcripts[id] = fn(state.transcripts[id] ?? []);
  emit();
}

function patchSession(id: string, patch: Partial<SessionSummary>) {
  state.sessions = state.sessions.map((s) => (s.id === id ? { ...s, ...patch, updatedAt: now() } : s));
}

// A pending approval expires after 10 minutes, as on the server.
setInterval(() => {
  let changed = false;
  for (const a of Object.values(state.approvals)) {
    if (a.state === "pending" && a.expiresAt <= now()) {
      state.approvals[a.id] = { ...a, state: "expired" };
      patchSession(a.sessionId, { status: "failed" });
      changed = true;
    }
  }
  if (changed) emit();
}, 1000);

// Shows the "decided elsewhere" path: a second approval, created shortly
// after load, is approved in Telegram 25 s later.
setTimeout(() => {
  const id = "a-2";
  state.approvals[id] = {
    id,
    sessionId: "s-health",
    tool: "write_file",
    risk: "MEDIUM RISK",
    description: "Save the weekly report",
    preview: "+ docs/reports/2026-W45-route-health.md (new file, 84 lines)",
    workspace: "~/gubern",
    requestedBy: "Run “Weekly route health review”",
    expiresAt: now() + 10 * MIN,
    state: "pending",
  };
  patchSession("s-health", { status: "needs-approval" });
  patchTranscript("s-health", (items) => [...items, { kind: "approval", id: nextId("m"), approvalId: id }]);
  setTimeout(() => {
    const a = state.approvals[id];
    if (a?.state !== "pending") return;
    state.approvals[id] = { ...a, state: "approved", decidedBy: "@sandy", decidedVia: "telegram", decidedAt: now() };
    patchSession("s-health", { status: "running" });
    emit();
  }, 25_000);
}, 8_000);

// ---------------------------------------------------------------- replies
function streamText(sessionId: string, text: string, done: () => void) {
  const id = nextId("m");
  patchTranscript(sessionId, (items) => [...items, { kind: "assistant", id, text: "", at: now(), streaming: true }]);
  const words = text.split(/(\s+)/);
  let i = 0;
  const timer = setInterval(() => {
    if (!state.running.has(sessionId)) {
      clearInterval(timer);
      patchTranscript(sessionId, (items) =>
        items.map((m) => (m.kind === "assistant" && m.id === id ? { ...m, streaming: false, text: m.text + " …(stopped)" } : m)),
      );
      return;
    }
    const chunk = words.slice(i, i + 3).join("");
    i += 3;
    patchTranscript(sessionId, (items) => items.map((m) => (m.kind === "assistant" && m.id === id ? { ...m, text: m.text + chunk } : m)));
    if (i >= words.length) {
      clearInterval(timer);
      patchTranscript(sessionId, (items) => items.map((m) => (m.kind === "assistant" && m.id === id ? { ...m, streaming: false } : m)));
      done();
    }
  }, 45);
}

function runTools(sessionId: string, tool: string, steps: Omit<ToolStep, "status">[], then: () => void) {
  const id = nextId("m");
  patchTranscript(sessionId, (items) => [...items, { kind: "tools", id, tool, steps: [] }]);
  let i = 0;
  const tick = () => {
    if (!state.running.has(sessionId)) return;
    if (i >= steps.length) return then();
    const step: ToolStep = { ...steps[i], status: "running", startedAt: now() };
    patchTranscript(sessionId, (items) => items.map((m) => (m.kind === "tools" && m.id === id ? { ...m, steps: [...m.steps, step] } : m)));
    setTimeout(
      () => {
        patchTranscript(sessionId, (items) =>
          items.map((m) => (m.kind === "tools" && m.id === id ? { ...m, steps: m.steps.map((s) => (s.id === step.id ? { ...s, status: "ok" } : s)) } : m)),
        );
        i++;
        tick();
      },
      500 + Math.round(Math.random() * 500),
    );
  };
  tick();
}

function finish(sessionId: string, status: SessionSummary["status"] = "done") {
  state.running.delete(sessionId);
  patchSession(sessionId, { status });
  state.spendToday = Math.round((state.spendToday + 0.03) * 100) / 100;
  // Deliver any message queued while the agent was busy.
  const queued = (state.transcripts[sessionId] ?? []).find((m) => m.kind === "user" && m.queued);
  if (queued && queued.kind === "user") {
    patchTranscript(sessionId, (items) => items.map((m) => (m.id === queued.id ? { ...m, queued: false } : m)));
    respond(sessionId, queued.text);
  }
  emit();
}

function respond(sessionId: string, text: string) {
  state.running.add(sessionId);
  patchSession(sessionId, { status: "running" });
  const lower = text.toLowerCase();
  if (lower === "set up backups") {
    runTools(
      sessionId,
      "read",
      [
        { id: nextId("t"), tool: "read_file", label: "Read `gubern.cue`" },
        { id: nextId("t"), tool: "list_directory", label: "Checked `~/gubern-backups` (does not exist yet)" },
      ],
      () =>
        streamText(
          sessionId,
          "Here's the plan: a nightly automation at **04:00** that copies the config, secrets, audit log, agent memory and conversation history into `~/gubern-backups/<date>/`, keeps the last 14 copies, and tells you on Telegram if a run fails.\n\nCreating the automation writes `automations/nightly-backup.cue`, so it needs your approval.",
          () => {
            const id = nextId("a");
            state.approvals[id] = {
              id,
              sessionId,
              tool: "write_file",
              risk: "MEDIUM RISK",
              description: "Create the nightly backup automation",
              preview: "+ automations/nightly-backup.cue (new file, 22 lines)",
              workspace: "~/gubern",
              requestedBy: "Chat “Set up nightly backups”",
              expiresAt: now() + 10 * MIN,
              state: "pending",
            };
            patchTranscript(sessionId, (items) => [...items, { kind: "approval", id: nextId("m"), approvalId: id }]);
            finish(sessionId, "needs-approval");
          },
        ),
    );
    return;
  }
  if (/(install|deploy|restart|delete|rm )/.test(lower)) {
    runTools(
      sessionId,
      "read",
      [
        { id: nextId("t"), tool: "read_file", label: "Read `gubern.cue`" },
        { id: nextId("t"), tool: "git_status", label: "Checked `git status` (clean)" },
      ],
      () =>
        streamText(sessionId, "I can do that. It runs a command on this machine, so it needs your approval first.", () => {
          const id = nextId("a");
          state.approvals[id] = {
            id,
            sessionId,
            tool: "run_terminal",
            risk: "HIGH RISK",
            description: "Run the requested command",
            command: text.replace(/^please\s+/i, ""),
            workspace: "~/gubern",
            requestedBy: "This chat",
            expiresAt: now() + 10 * MIN,
            state: "pending",
          };
          patchTranscript(sessionId, (items) => [...items, { kind: "approval", id: nextId("m"), approvalId: id }]);
          finish(sessionId, "needs-approval");
        }),
    );
    return;
  }
  runTools(
    sessionId,
    "metrics",
    [
      { id: nextId("t"), tool: "status", label: "Read system status (12 routes, 3 nodes)" },
      { id: nextId("t"), tool: "metrics", label: "Queried error rate for the last hour" },
    ],
    () =>
      streamText(
        sessionId,
        "Everything is healthy apart from one thing: the **api** route has one slow backend, `10.0.0.7:8080`, answering in about 2 s while the others answer in under 150 ms.\n\nI'd drain that backend until it recovers. Want me to prepare that change for your review?",
        () => finish(sessionId),
      ),
  );
}

function titleFrom(text: string) {
  const t = text.trim().replace(/\s+/g, " ");
  return t.length > 48 ? t.slice(0, 47) + "…" : t;
}

// ---------------------------------------------------------------- client
const delay = <T>(v: T, ms = 220) => new Promise<T>((r) => setTimeout(() => r(structuredClone(v)), ms));

function attentionItems(): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const a of Object.values(state.approvals)) {
    if (a.state !== "pending") continue;
    items.push({
      id: `att-${a.id}`,
      kind: "approval",
      title: `${a.tool} in ${a.workspace}`,
      detail: a.command ?? a.preview ?? a.description,
      severity: a.risk === "CRITICAL" ? "critical" : a.risk === "HIGH RISK" ? "high" : "medium",
      href: `/chat/${a.sessionId}?approval=${a.id}`,
      at: a.expiresAt - 10 * MIN,
      expiresAt: a.expiresAt,
    });
  }
  for (const q of Object.values(state.questions)) {
    if (Object.keys(q.answers).length >= q.questions.length) continue;
    const s = state.sessions.find((x) => x.id === q.sessionId);
    items.push({
      id: `att-${q.id}`,
      kind: "question",
      title: `Questions from “${s?.title ?? "agent"}”`,
      detail: `${q.questions.length - Object.keys(q.answers).length} unanswered`,
      severity: "medium",
      href: `/chat/${q.sessionId}`,
      at: s?.updatedAt ?? now(),
    });
  }
  items.push({
    id: "att-route-api",
    kind: "route",
    title: "Route api: 1 of 4 backends slow",
    detail: "10.0.0.7:8080 · p95 2.1 s · error rate 1.4%",
    severity: "high",
    href: "/operate/routes?route=api",
    at: now() - 40 * MIN,
  });
  const order = { critical: 0, high: 1, medium: 2, info: 3 };
  return items.sort((a, b) => order[a.severity] - order[b.severity] || b.at - a.at);
}

const mockWorkspaces = ["~/gubern", "~/projects/app", "~/projects/site"];

const declared = (value: unknown, source: string) => ({ value, evidence: "declared" as const, source });
const unknown = { value: null, evidence: "unknown" as const };
const mockModels: ModelRegistry = {
  roles: ["default", "code", "research", "summarize"],
  settings: { roles: { code: ["ollama/qwen2.5-coder"] }, offline: false },
  models: [
    {
      id: "ollama/qwen2.5-coder", provider: "ollama", model: "qwen2.5-coder",
      local: declared(true, "the provider's endpoint"), tools: { value: true, evidence: "probed", at: new Date().toISOString(), source: "ollama /api/show" },
      vision: { value: false, evidence: "probed", at: new Date().toISOString(), source: "ollama /api/show" },
      context_window: { value: 32768, evidence: "probed", at: new Date().toISOString(), source: "ollama /api/show" },
      latency_ms: { value: 840, evidence: "measured", at: new Date().toISOString(), source: "average over 12 calls" },
      calls: { value: 12, evidence: "measured", at: new Date().toISOString() }, failures: { value: 0, evidence: "measured", at: new Date().toISOString() },
    },
    {
      id: "claude/claude-sonnet-5-5", provider: "claude", model: "claude-sonnet-5-5",
      local: declared(false, "the provider's endpoint"), tools: declared(true, "the claude adapter"),
      vision: unknown, context_window: unknown, latency_ms: unknown, calls: unknown, failures: unknown,
    },
  ],
};

const mockConnectors: Connector[] = [
  {
    id: "github",
    name: "GitHub",
    description: "Issues and pull requests for the team's repositories.",
    transport: "http",
    url: "https://mcp.example.com/github",
    bearerSecret: "token",
    enabled: true,
    trust: "untrusted",
    version: 3,
    createdAt: new Date(t0 - 3 * DAY).toISOString(),
    lastConnected: new Date(t0 - 5 * MIN).toISOString(),
    secretsSet: { token: true },
    status: {
      state: "connected",
      server: "github-mcp",
      serverVersion: "2.4.0",
      protocol: "2026-07-28",
      sandbox: "remote",
      guard: { breaker: "open", openUntil: new Date(t0 + 30_000).toISOString(), failures: 5, perMinute: 60, lastMinute: 12 },
      tools: [
        { name: "list_issues", fullName: "mcp__github__list_issues", description: "List open issues in a repository.", policy: "allow", available: true },
        { name: "create_issue", fullName: "mcp__github__create_issue", description: "Open a new issue.", policy: "ask", available: true },
        { name: "delete_repo", fullName: "mcp__github__delete_repo", description: "Delete a repository.", policy: "deny", available: true },
        {
          name: "search_code",
          fullName: "mcp__github__search_code",
          description: "Search code with filters.",
          policy: "ask",
          available: false,
          problem: "input schema: property \"filters\": arrays of \"object\" aren't supported",
        },
      ],
    },
  },
  {
    id: "files",
    name: "Local files",
    transport: "stdio",
    command: "/usr/local/bin/mcp-files",
    args: ["--root", "/srv/shared"],
    network: "off",
    enabled: false,
    trust: "untrusted",
    version: 1,
    createdAt: new Date(t0 - DAY).toISOString(),
    secretsSet: {},
    status: { state: "disabled", tools: [] },
  },
];

// PC files: off, as on a new server; a small pretend disk.
let mockFiles: FilesAccess = { available: true, mode: "off" };
const mockDisk: Record<string, string | null> = {
  "C:\\Users\\demo\\Documents": null,
  "C:\\Users\\demo\\Documents\\plan.md": "# Launch plan\n\n1. Freeze on Jan 1.\n2. Open source on Jan 8.\n",
  "C:\\Users\\demo\\notes.txt": "Remember to rotate the keys.",
};
const mockParent = (p: string) => p.slice(0, p.lastIndexOf("\\"));
const mockRefuse = (write: boolean): Error | null => {
  if (mockFiles.mode === "off") return Object.assign(new Error("PC file access is off"), { status: 409, reason: "files-off" });
  if (write && mockFiles.mode !== "write") return Object.assign(new Error("PC file access is read-only"), { status: 403, reason: "files-read-only" });
  return null;
};

// The auto-approve switch: off, as on a new server.
let mockAuto: AutoApprove = { available: true, enabled: false, decided: 0 };
let mockStop: EmergencyStop = { available: true, stopped: false };

const mockSkills: Skill[] = [
  {
    name: "gubern-dev-checks",
    description: "How to check a change to the Gubern codebase before calling it done: formatting, vet, unit tests, the integration suite, and the dashboard.",
    scope: "project",
    path: ".agents/skills/gubern-dev-checks/SKILL.md",
    hash: "204ed8d9f93f8283d47e53b7bd4e2cefa80467372b89627cee3d490aaafa6aff",
    license: "Apache-2.0",
    allowedTools: ["run_terminal", "read_file"],
    enabled: true,
  },
  {
    name: "gubern-release-check",
    description: "Pre-release checklist: changelog, version bump, signed tags and the release workflow.",
    scope: "project",
    path: ".agents/skills/gubern-release-check/SKILL.md",
    hash: "ef8d729ffae4b1c0d2e3f405162738495a6b7c8d9e0f1a2b3c4d5e6f708192a3",
    allowedTools: [],
    enabled: false,
  },
];

// Demo devices (mock mode only).
const mockDevices: import("./model").DeviceInfo[] = [
  { id: "dev-1", label: "Pixel 8", principalId: "owner", createdAt: Date.now() - 9 * 86_400_000, lastSeenAt: Date.now() - 120_000 },
  { id: "dev-2", label: "Old phone", principalId: "owner", createdAt: Date.now() - 60 * 86_400_000, revokedAt: Date.now() - 20 * 86_400_000 },
];

export const mockClient: GubernClient = {
  whoami: () => delay<Identity>({ name: "admin", role: "admin", local: true }),
  summary: () =>
    delay<SystemSummary>({
      worst: "degraded",
      routes: 12,
      routesFailing: 1,
      nodes: 3,
      spendToday: state.spendToday,
      budgetDaily: 10,
      providersPaused: [],
      updatedAt: now(),
    }),
  sessions: () => delay([...state.sessions].sort((a, b) => b.updatedAt - a.updatedAt)),
  attention: () => delay(attentionItems()),
  outputs: () => delay(state.outputs),
  models: () =>
    delay<ModelInfo[]>([
      { id: "claude-opus-5-5", label: "Opus 5.5", purpose: "Complex work and long agent runs", provider: "Anthropic" },
      { id: "claude-sonnet-5-5", label: "Sonnet 5.5", purpose: "Everyday work, fast and capable", provider: "Anthropic" },
      { id: "claude-haiku-5-5", label: "Haiku 5.5", purpose: "Quick answers and classification", provider: "Anthropic" },
      { id: "llama3.1:8b", label: "Llama 3.1 8B", purpose: "Runs locally through Ollama; no cost", provider: "Ollama" },
    ]),
  workspaces: () => delay([...mockWorkspaces]),
  connectors: () => delay(structuredClone(mockConnectors)),
  addConnector: (c) => {
    const added: Connector = {
      ...c,
      name: c.name || c.id,
      enabled: false,
      trust: "untrusted",
      version: 1,
      createdAt: new Date().toISOString(),
      secretsSet: Object.fromEntries([...Object.values(c.secretEnv ?? {}), ...(c.bearerSecret ? [c.bearerSecret] : [])].map((n) => [n, false])),
      status: { state: "disabled", tools: [] },
    };
    mockConnectors.push(added);
    emit();
    return delay(added);
  },
  enableConnector: () => delay({ approvalId: "ap-mcp-enable" }),
  disableConnector: (id) => {
    const c = mockConnectors.find((x) => x.id === id);
    if (c) Object.assign(c, { enabled: false, status: { state: "disabled", tools: [] } });
    emit();
    return delay(undefined);
  },
  reconnectConnector: (id) => delay(structuredClone(mockConnectors.find((x) => x.id === id)!)),
  removeConnector: (id) => {
    const i = mockConnectors.findIndex((x) => x.id === id);
    if (i >= 0) mockConnectors.splice(i, 1);
    emit();
    return delay(undefined);
  },
  setConnectorToolPolicy: (id, tool, policy) => {
    const t = mockConnectors.find((x) => x.id === id)?.status.tools.find((x) => x.name === tool);
    if (t) t.policy = policy;
    emit();
    return delay(undefined);
  },
  setConnectorSecret: (id, name) => {
    const c = mockConnectors.find((x) => x.id === id);
    if (c) c.secretsSet[name] = true;
    emit();
    return delay(undefined);
  },
  workspaceList: () =>
    delay({
      workspaces: mockWorkspaces.map((name, i) => ({
        name: i === 0 ? "default" : name.split("/").pop()!,
        path: name.replace("~", "/home/sandy"),
        isDefault: i === 0,
        exists: name !== "~/projects/site",
      })),
      sandbox: {
        label: "Isolated (Linux)",
        adapter: "bubblewrap",
        level: "isolated" as const,
        platform: "Linux",
        mode: "auto",
        network: "on",
        enforced: [
          "only the workspace is writable",
          "home folder and server state are not visible (commands get a private home)",
          "system folders are read-only",
          "separate process namespace; the tree dies with the command",
          "at most 256 processes",
        ],
        notEnforced: ["memory cap (needs cgroups)", "system call filter (seccomp)"],
      },
    }),
  removeWorkspace: (name) => {
    const i = mockWorkspaces.findIndex((w, j) => j > 0 && w.split("/").pop() === name);
    if (i > 0) mockWorkspaces.splice(i, 1);
    emit();
    return delay(undefined);
  },
  addWorkspace: (path) => {
    const name = path.replace(/[\\/]+$/, "").split(/[\\/]/).pop()?.toLowerCase().replace(/[^a-z0-9]+/g, "-") || "folder";
    mockWorkspaces.push(name);
    emit();
    return delay(name);
  },
  devices: () => delay(mockDevices.map((d) => ({ ...d }))),
  revokeDevice: (id) => {
    const d = mockDevices.find((x) => x.id === id);
    if (d) d.revokedAt = Date.now();
    emit();
    return delay(undefined);
  },
  createDevicePairing: () =>
    delay({
      link: `gubern://pair?v=1&u=https%3A%2F%2F192.168.1.20%3A9443&c=DEMO1234&fp=${"ab".repeat(32)}`,
      code: "DEMO1234",
      serverUrl: "https://192.168.1.20:9443",
      fingerprint: "ab".repeat(32),
      expiresAt: Date.now() + 10 * 60_000,
    }),
  filesAccess: () => delay({ ...mockFiles }),
  setFilesAccess: (mode) => {
    mockFiles = { available: true, mode, since: Date.now(), changedVia: "dashboard" };
    return delay({ ...mockFiles });
  },
  fileRoots: async () => {
    const no = mockRefuse(false);
    if (no) throw no;
    return delay([{ name: "Home", path: "C:\\Users\\demo", kind: "home" as const }]);
  },
  listFiles: async (path) => {
    const no = mockRefuse(false);
    if (no) throw no;
    const entries = Object.keys(mockDisk)
      .filter((p) => mockParent(p) === path)
      .map((p): FileEntry => ({ name: p.slice(p.lastIndexOf("\\") + 1), path: p, dir: mockDisk[p] === null, size: mockDisk[p]?.length ?? 0, modified: Date.now() - 3_600_000 }))
      .sort((a, b) => Number(b.dir) - Number(a.dir) || a.name.localeCompare(b.name));
    return delay({ path, entries });
  },
  readFile: async (path) => {
    const no = mockRefuse(false);
    if (no) throw no;
    return delay(new Blob([mockDisk[path] ?? ""], { type: "application/octet-stream" }));
  },
  writeFile: async (path, data, overwrite) => {
    const no = mockRefuse(true);
    if (no) throw no;
    if (path in mockDisk && !overwrite) throw Object.assign(new Error("already exists"), { status: 409, reason: "exists" });
    mockDisk[path] = typeof data === "string" ? data : await data.text();
  },
  makeFolder: async (path) => {
    const no = mockRefuse(true);
    if (no) throw no;
    mockDisk[path] = null;
  },
  renameFile: async (from, to) => {
    const no = mockRefuse(true);
    if (no) throw no;
    mockDisk[to] = mockDisk[from];
    delete mockDisk[from];
  },
  deleteFile: async (path) => {
    const no = mockRefuse(true);
    if (no) throw no;
    delete mockDisk[path];
  },
  workHere: async (path) => {
    const no = mockRefuse(true);
    if (no) throw no;
    return delay(path.slice(path.lastIndexOf("\\") + 1) || "folder");
  },
  gitStatus: () =>
    delay({
      branch: "main",
      upstream: "origin/main",
      ahead: 1,
      behind: 0,
      clean: false,
      lastHash: "a1b2c3d",
      lastSubject: "Add the Files page",
      files: [
        { path: "src/App.tsx", status: " M", staged: false },
        { path: "src/features/library/GitPanel.tsx", status: "??", staged: false },
      ],
    }),
  gitDiff: (_w, file) => delay(`diff --git a/${file} b/${file}\n@@ -1,2 +1,2 @@\n-old line\n+new line\n context`),
  gitCommit: () => delay("d4e5f6a"),
  gitPush: () => delay({ approvalId: "ap-push" }),
  modelRegistry: () => delay(mockModels),
  localModels: () => delay({ server: "http://localhost:11434", models: [{ name: "qwen2.5-coder:7b", size_bytes: 4_700_000_000, modified: new Date().toISOString() }] }),
  requestLocalModel: () => delay({ approvalId: "ap-model" }),
  hardware: () =>
    delay({
      os: { value: "windows", evidence: "measured" as const }, arch: { value: "amd64", evidence: "measured" as const },
      cpus: { value: 12, evidence: "measured" as const }, memory_total_bytes: { value: 16_800_000_000, evidence: "measured" as const },
      memory_free_bytes: { value: 6_000_000_000, evidence: "measured" as const }, gpu: { value: null, evidence: "unknown" as const },
      fits: [{ params: "7B", needs_gb: 5.7, fits: true, evidence: "estimate" as const }, { params: "32B", needs_gb: 20.7, fits: false, evidence: "estimate" as const }],
      fits_rule: "a 4-bit quantised model needs about 0.6 GB per billion parameters plus 1.5 GB",
    }),
  probeModels: () => delay(mockModels),
  evaluateModel: () => delay(mockModels),
  setModelRoles: (roles) => delay({ ...mockModels, settings: { ...mockModels.settings, roles } }),
  setModelsOffline: (offline) => delay({ ...mockModels, settings: { ...mockModels.settings, offline } }),
  diagnostics: (_w, file) =>
    delay(file.endsWith(".go") ? { items: [{ line: 3, col: 2, severity: "error", message: "declared and not used: x" }] } : { items: [], note: "unsupported file type" }),
  symbol: (_w, file, line, col, what) =>
    delay(
      what === "hover"
        ? { locations: [], hover: "func Greet(n string) string\nGreet says hello." }
        : { locations: [{ file, line, col }], note: what === "definition" ? undefined : "1 result(s) outside the workspace aren't shown" },
    ),
  searchChats: (q) =>
    delay(
      q.toLowerCase().includes("build")
        ? [{ sessionId: "s-build", title: "Fix the failing build in ~/app", role: "user", snippet: "…can you fix the failing build in ~/app…", at: Date.now() - 600_000 }]
        : [],
    ),
  searchFiles: async (_root, q, content) => {
    const no = mockRefuse(false);
    if (no) throw no;
    const ql = q.toLowerCase();
    const hits = Object.keys(mockDisk)
      .filter((p) => p.slice(p.lastIndexOf("\\") + 1).toLowerCase().includes(ql) || (content && (mockDisk[p] ?? "").toLowerCase().includes(ql)))
      .map((p) => ({ name: p.slice(p.lastIndexOf("\\") + 1), path: p, dir: mockDisk[p] === null, size: mockDisk[p]?.length ?? 0, modified: Date.now() - 3_600_000 }));
    return delay({ hits, partial: false });
  },
  autoApprove: () => delay({ ...mockAuto }),
  setAutoApprove: (enabled) => {
    mockAuto = enabled
      ? { available: true, enabled: true, principalId: "owner", since: Date.now(), changedBy: "owner", changedVia: "dashboard", decided: 0 }
      : { available: true, enabled: false, since: Date.now(), changedBy: "owner", changedVia: "dashboard", decided: 0 };
    return delay({ ...mockAuto });
  },
  emergencyStop: () => delay({ ...mockStop }),
  stopAllAgents: (reason) => {
    mockStop = { available: true, stopped: true, by: "owner", reason: reason || undefined, at: Date.now() };
    return delay({ state: { ...mockStop }, runsCancelled: 0, approvalsRejected: 0 });
  },
  releaseEmergencyStop: () => {
    mockStop = { available: true, stopped: false };
    return delay({ ...mockStop });
  },
  remoteAccess: () =>
    delay({
      machineName: "demo-laptop",
      tls: {
        listen: "0.0.0.0:9443",
        listens: ["0.0.0.0:9443"],
        fingerprint: "ab".repeat(32),
        notAfter: Date.now() + 700 * 86_400_000,
        urls: ["https://192.168.1.20:9443", "https://100.101.102.103:9443"],
      },
    }),
  skills: () => delay({ skills: [...mockSkills], problems: [{ path: ".agents/skills/draft/SKILL.md", error: "frontmatter: name is required" }] }),
  skill: (name) => {
    const s = mockSkills.find((x) => x.name === name);
    return s ? delay({ skill: s, body: `# ${s.name}

${s.description}

1. Read the change.
2. Run the checks.` }) : Promise.reject(new Error("skill not found"));
  },
  installSkill: (source) =>
    delay({
      approvalId: "ap-skill",
      sessionId: "skill-install-demo",
      source,
      treeHash: "f940100bab2873950a3e146ffb8109aa72d1f626400fd5103283aa77cdf2b434",
      skill: { name: "changelog-writer", description: "Draft a CHANGELOG entry from the commits since the last tag.", scope: "project", path: ".agents/skills/changelog-writer/SKILL.md", hash: "469e4962afd228f5", allowedTools: ["run_terminal"], enabled: true },
      files: [
        { path: "SKILL.md", size: 295, sha256: "469e4962afd228f5aa" },
        { path: "scripts/log.sh", size: 29, sha256: "e7ffea1c3ddc7911bb" },
      ],
    }),
  setSkillEnabled: (name, enabled) => {
    const i = mockSkills.findIndex((x) => x.name === name);
    if (i < 0) return Promise.reject(new Error("skill not found"));
    mockSkills[i] = { ...mockSkills[i], enabled };
    emit();
    return delay(mockSkills[i]);
  },

  transcript: (id) => state.transcripts[id] ?? EMPTY,
  approval: (id) => state.approvals[id],
  questions: (sessionId) => Object.values(state.questions).find((q) => q.sessionId === sessionId),
  plan: (sessionId) => state.plans[sessionId],
  isRunning: (sessionId) => state.running.has(sessionId),
  subscribe(listener) {
    listeners.add(listener);
    return () => listeners.delete(listener);
  },

  async send(sessionId, text, opts: SendOptions) {
    let id = sessionId;
    if (!id) {
      id = nextId("s");
      state.sessions = [
        { id, title: titleFrom(text), kind: opts.mode === "team" ? "team" : opts.mode === "chat" ? "chat" : "agent", status: "running", updatedAt: now() },
        ...state.sessions,
      ];
    }
    const busy = state.running.has(id);
    patchTranscript(id, (items) => [...items, { kind: "user", id: nextId("m"), text, at: now(), queued: busy }]);
    if (!busy) respond(id, text);
    return id;
  },
  runChanges: () =>
    delay([
      { step: 0, label: "before the run", at: new Date(t0).toISOString(), files: [] },
      { step: 1, label: "write_file web/dashboard/src/App.tsx", at: new Date(t0 + MIN).toISOString(), files: ["M web/dashboard/src/App.tsx"] },
      { step: 2, label: "write_file web/dashboard/src/ui/Badge.tsx", at: new Date(t0 + 2 * MIN).toISOString(), files: ["A web/dashboard/src/ui/Badge.tsx"] },
    ]),
  runDiff: (_runId, step) =>
    delay(
      step === 1
        ? "--- a/web/dashboard/src/App.tsx\n+++ b/web/dashboard/src/App.tsx\n@@ -1,3 +1,4 @@\n import { lazy } from \"react\";\n+import { Badge } from \"./ui/Badge\";\n"
        : "--- /dev/null\n+++ b/web/dashboard/src/ui/Badge.tsx\n@@ -0,0 +1,3 @@\n+export function Badge() {\n+  return null;\n+}\n",
    ),
  restoreRun: (_run, _step, files) => delay({ approvalId: "ap-restore", files: files?.length ? files : ["web/dashboard/src/App.tsx", "web/dashboard/src/ui/Badge.tsx"] }),
  async resumeRun(sessionId, runId) {
    patchTranscript(sessionId, (items) => [
      ...items.filter((i) => !(i.kind === "interrupted" && i.runId === runId)),
      { kind: "status", id: nextId("s"), text: "Resumed from the last checkpoint.", tone: "ai" },
    ]);
  },
  stop(sessionId) {
    state.running.delete(sessionId);
    patchSession(sessionId, { status: "done" });
    patchTranscript(sessionId, (items) => [...items, { kind: "status", id: nextId("m"), text: "Stopped by you.", tone: "warning" }]);
  },
  async decide(approvalId, approve) {
    await delay(null, 350);
    const a = state.approvals[approvalId];
    if (!a || a.state !== "pending") return;
    state.approvals[approvalId] = { ...a, state: approve ? "approved" : "rejected", decidedBy: "you", decidedVia: "dashboard", decidedAt: now() };
    if (approve) {
      state.running.add(a.sessionId);
      patchSession(a.sessionId, { status: "running" });
      runTools(a.sessionId, "run_terminal", [{ id: nextId("t"), tool: "run_terminal", label: `Ran \`${a.command ?? a.tool}\``, durationMs: 4100 }], () =>
        streamText(a.sessionId, "Done. The command finished without errors.", () => finish(a.sessionId)),
      );
    } else {
      patchSession(a.sessionId, { status: "done" });
      patchTranscript(a.sessionId, (items) => [...items, { kind: "status", id: nextId("m"), text: "Rejected. Nothing was run.", tone: "warning" }]);
    }
    emit();
  },
  answer(setId, key, value) {
    const q = state.questions[setId];
    if (!q) return;
    state.questions[setId] = { ...q, answers: { ...q.answers, [key]: value } };
    const done = Object.keys(state.questions[setId].answers).length >= q.questions.length;
    if (done) {
      const pairs = q.questions.map((qq) => ({
        label: qq.title.replace(/\?$/, ""),
        value: qq.options.find((o) => o.value === state.questions[setId].answers[qq.key])?.label ?? state.questions[setId].answers[qq.key],
      }));
      patchTranscript(q.sessionId, (items) => [...items.filter((m) => m.kind !== "status"), { kind: "answers", id: nextId("m"), pairs }]);
      respond(q.sessionId, "set up backups");
      return;
    }
    emit();
  },
  skipQuestion(setId, key) {
    this.answer(setId, key, "(skipped)");
  },
  rename(sessionId, title) {
    patchSession(sessionId, { title });
    emit();
  },
  setPinned(sessionId, pinned) {
    patchSession(sessionId, { pinned });
    emit();
  },
  remove(sessionId) {
    state.sessions = state.sessions.filter((s) => s.id !== sessionId);
    emit();
  },
};

const EMPTY: TranscriptItem[] = [];
