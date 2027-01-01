// Data model for the new dashboard (docs/design/dashboard-ux-spec.md). Screens
// depend only on these types and on GubernClient; Phase 1 serves them from an
// in-memory mock, and Phase 2 swaps in the HTTP/SSE client without changing any
// screen.

export type Role = "admin" | "operator" | "viewer";
export type Risk = "LOW RISK" | "MEDIUM RISK" | "HIGH RISK" | "CRITICAL";
export type RunStatus = "running" | "needs-approval" | "needs-answer" | "failed" | "done";
export type SessionKind = "chat" | "agent" | "team" | "run";
export type Mode = "chat" | "agent" | "team" | "research";
export type ViewMode = "normal" | "thinking" | "verbose";

export interface Identity {
  name: string;
  role: Role;
  /** Signed in automatically because the browser is on the server itself. */
  local: boolean;
  /** Scopes the principal holds (GET /api/me); absent in the mock. */
  scopes?: string[];
  /** "person" or "service". */
  kind?: string;
}

export interface SystemSummary {
  worst: "ok" | "degraded" | "down";
  routes: number;
  routesFailing: number;
  nodes: number;
  spendToday: number;
  budgetDaily: number;
  /** AI providers whose circuit breaker is open: paused after repeated
   * failures, so requests skip to the next provider until `until`. */
  providersPaused?: { name: string; until?: number; lastError?: string }[];
  updatedAt: number;
}

export interface SessionSummary {
  id: string;
  title: string;
  kind: SessionKind;
  status: RunStatus;
  updatedAt: number;
  pinned?: boolean;
  unread?: boolean;
}

export interface ToolStep {
  id: string;
  /** Tool name as the agent calls it, e.g. "run_terminal". */
  tool: string;
  /** Plain-language line: "Ran `go test ./...`". */
  label: string;
  status: "running" | "ok" | "failed";
  durationMs?: number;
  /** When a running step started, for its elapsed timer. */
  startedAt?: number;
  /** Raw output shown when the step is expanded. */
  detail?: string;
  /** What a running command has printed so far (live terminal, last 8 KB). */
  live?: string;
}

export interface Approval {
  id: string;
  sessionId: string;
  tool: string;
  risk: Risk;
  description: string;
  command?: string;
  preview?: string;
  workspace: string;
  requestedBy: string;
  expiresAt: number;
  state: "pending" | "approved" | "rejected" | "expired";
  decidedBy?: string;
  decidedVia?: "dashboard" | "telegram" | "slack";
  decidedAt?: number;
  /** Only a person may decide it: asked because the run read content from
   *  outside (a web page, an MCP tool); auto-approve never answers it. */
  humanRequired?: boolean;
  /** What the action will do, computed by the server from the tool and its
   *  arguments (R15): shown as chips, never chips of the client's or the
   *  model's own. */
  consequences?: Consequence[];
  /** Why Review must be opened before approving (R15, UX §4.1). */
  reviewRequired?: string[];
  /** The hash the decision binds to, shown in Review (UX §4.2). */
  actionHash?: string;
}

/** One consequence of an approval (server-computed, R15). */
export interface Consequence {
  code: string;
  label: string;
  sentence: string;
}

/** An Agent Skill (SKILL.md) in the workspace; knowledge, never a grant. */
export interface Skill {
  name: string;
  description: string;
  /** Where it was found: "project" or "user". */
  scope: string;
  /** SKILL.md path, relative to the workspace. */
  path: string;
  /** SHA-256 of SKILL.md. */
  hash: string;
  license?: string;
  compatibility?: string;
  /** Tools the skill asks for; policy may narrow them, never widen. */
  allowedTools: string[];
  enabled: boolean;
  /** Installed through an approved install and recorded in skills.lock. */
  pinned?: boolean;
  /** Pinned, but its files changed since approval: not offered to agents. */
  tampered?: boolean;
  source?: string;
  /** From the Gubern sidecar (agents/gubern.yaml). */
  displayName?: string;
  tags?: string[];
  evals?: string;
  sidecarError?: string;
}

/** A fetched skill waiting for someone to approve installing it. */
export interface SkillInstall {
  approvalId: string;
  /** The install's own session; its approval shows there. */
  sessionId: string;
  source: string;
  treeHash: string;
  skill: Skill;
  files: { path: string; size: number; sha256: string }[];
}

export type ToolPolicy = "ask" | "allow" | "deny";

export interface ConnectorTool {
  name: string;
  /** What agents see: mcp__<connector>__<tool>. */
  fullName: string;
  title?: string;
  /** Written by the connector's server: third-party text. */
  description: string;
  policy: ToolPolicy;
  available: boolean;
  problem?: string;
}

export interface ConnectorInput {
  id: string;
  name?: string;
  description?: string;
  transport: "stdio" | "http";
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  network?: "on" | "off";
  secretEnv?: Record<string, string>;
  url?: string;
  local?: boolean;
  bearerSecret?: string;
}

export interface Connector extends ConnectorInput {
  name: string;
  enabled: boolean;
  trust: string;
  version: number;
  createdAt: string;
  lastConnected?: string;
  lastError?: string;
  /** Credential names it uses, and whether each is set (never values). */
  secretsSet: Record<string, boolean>;
  status: {
    state: "disabled" | "connecting" | "connected" | "error";
    server?: string;
    serverVersion?: string;
    protocol?: string;
    sandbox?: string;
    error?: string;
    stderr?: string;
    tools: ConnectorTool[];
    /** Circuit breaker and rate limit (plan §9). */
    guard?: { breaker: "closed" | "open" | "half-open"; openUntil?: string; failures: number; perMinute: number; lastMinute: number };
  };
}

export interface WorkspaceEntry {
  name: string;
  path: string;
  isDefault: boolean;
  exists: boolean;
}

/** The OS boundary terminal commands run in, as the server reports it. */
export interface SandboxInfo {
  /** "Isolated (Linux)", "Contained (Windows)" or "Not sandboxed". */
  label: string;
  adapter: string;
  level: "isolated" | "contained" | "none";
  platform: string;
  mode: string;
  /** "on", "off" or "not enforced". */
  network: string;
  enforced: string[];
  notEnforced: string[];
  reason?: string;
}

/** A paired phone or tablet (GET /api/devices). */
export interface DeviceInfo {
  id: string;
  label: string;
  principalId: string;
  createdAt: number;
  lastSeenAt?: number;
  revokedAt?: number;
}

/** How other devices reach this server (GET /api/status → machine). */
export interface RemoteAccess {
  machineName: string;
  /** The TLS listener phones pair with; absent when it is off. */
  tls?: { listen: string; listens: string[]; fingerprint: string; notAfter: number; urls: string[] };
}

/** The owner's "auto-approve everything" switch (D-AUTO1; /api/approvals/auto).
 *  On only from the PC; off from anywhere. Every client warns while it's on. */
export interface AutoApprove {
  /** False on a server without the switch. */
  available: boolean;
  enabled: boolean;
  /** Who it decides as (the person who turned it on). */
  principalId?: string;
  since?: number;
  changedBy?: string;
  changedVia?: string;
  /** Approvals decided automatically since it was turned on. */
  decided: number;
}

/** The emergency stop (D12, D42; /api/emergency-stop). Stopping cancels every
 *  live run, rejects every pending approval and refuses new agent work; any
 *  person or phone that may decide approvals can stop. Only a person at the
 *  PC can release it. */
export interface EmergencyStop {
  /** False on a server without an agent runtime. */
  available: boolean;
  stopped: boolean;
  by?: string;
  reason?: string;
  at?: number;
}

/** What stopping did: how many runs were cancelled and approvals rejected. */
export interface EmergencyStopResult {
  state: EmergencyStop;
  runsCancelled: number;
  approvalsRejected: number;
}

/** PC files for the owner's devices (D-FILES1; /api/files). Off by default;
 *  on (read only, or read and write) only from the PC; off from anywhere. */
export type FilesMode = "off" | "read" | "write";
export interface FilesAccess {
  available: boolean;
  mode: FilesMode;
  since?: number;
  changedVia?: string;
}
export interface FileRoot {
  name: string;
  path: string;
  kind: "drive" | "home";
}
export interface FileEntry {
  name: string;
  path: string;
  dir: boolean;
  size: number;
  modified: number;
  hidden?: boolean;
  /** Gubern's own state: listed, never opened. */
  protected?: boolean;
}

/** Where a model registry fact comes from (G-MOD-1). */
export type Evidence = "declared" | "probed" | "measured" | "unknown";
export interface ModelFact {
  value: unknown;
  evidence: Evidence;
  /** RFC 3339; absent for declared facts. */
  at?: string;
  source?: string;
}
export interface ModelEntry {
  id: string;
  provider: string;
  model: string;
  local: ModelFact;
  tools: ModelFact;
  vision: ModelFact;
  context_window: ModelFact;
  latency_ms: ModelFact;
  calls: ModelFact;
  failures: ModelFact;
  /** Measured: every tool-calling case passed here (unknown until evaluated). */
  agent_capable?: ModelFact;
  evaluation?: { passed: number; total: number; tool_calls_ok: boolean; cases: { name: string; passed: boolean; reason?: string }[] };
}
export interface ModelSettings {
  roles?: Record<string, string[]>;
  offline?: boolean;
  since?: string;
  by?: string;
}
/** A model on the local model server (Ollama). */
export interface LocalModel {
  name: string;
  size_bytes: number;
  modified: string;
}
export interface LocalModels {
  models: LocalModel[];
  server: string;
  note?: string;
}
export interface HardwareFit {
  params: string;
  needs_gb: number;
  fits: boolean;
  evidence: "estimate";
}
export interface Hardware {
  os: ModelFact;
  arch: ModelFact;
  cpus: ModelFact;
  memory_total_bytes: ModelFact;
  memory_free_bytes: ModelFact;
  gpu: ModelFact;
  fits: HardwareFit[];
  fits_rule: string;
}

export interface ModelRegistry {
  models: ModelEntry[];
  settings: ModelSettings;
  roles: string[];
  probed?: number;
  probe_error?: string;
  /** false: no AI provider is configured on this server (models is empty, settings absent). */
  configured?: boolean;
}

/** Language-server diagnostics for one file (the Studio editor). */
export interface Diagnostic {
  /** 1-based. */
  line: number;
  col: number;
  severity: "error" | "warning" | "info" | "hint" | string;
  message: string;
}
export interface Diagnostics {
  items: Diagnostic[];
  /** Why there are none to show (no language server for this kind of file). */
  note?: string;
}

/** A code-navigation query from the Studio editor. */
export type SymbolQuery = "definition" | "references" | "hover";
export interface SymbolResult {
  /** Places inside the workspace; file is relative to it, line and col from 1. */
  locations: { file: string; line: number; col: number }[];
  hover?: string;
  /** Why there is nothing, or what was left out (outside the workspace). */
  note?: string;
}

/** A workspace's git state (the Git panel). */
export interface GitStatus {
  branch: string;
  upstream?: string;
  ahead: number;
  behind: number;
  files: { path: string; status: string; staged: boolean }[];
  clean: boolean;
  lastHash?: string;
  lastSubject?: string;
}

/** Search everywhere (/api/search, /api/files/search). */
export interface ChatSearchHit {
  sessionId: string;
  title: string;
  role: string;
  snippet: string;
  at: number;
}
export interface FileSearchHit extends FileEntry {
  line?: number;
  snippet?: string;
}

/** A one-time pairing link for a new device (POST /api/pairing). */
export interface DevicePairing {
  link: string;
  code: string;
  serverUrl: string;
  fingerprint?: string;
  /** Why a phone on another device can't use this link, when it can't. */
  warning?: string;
  expiresAt: number;
}

export interface WorkspaceList {
  workspaces: WorkspaceEntry[];
  sandbox?: SandboxInfo;
  /** The server's opt-in Studio terminal is on (the person's own shell). */
  terminal?: boolean;
}

export interface RunCheckpoint {
  step: number;
  label: string;
  at: string;
  /** "M path", "A path" or "D path", changed since the previous checkpoint. */
  files: string[];
}

/** A compiled prompt's structure (context_compiled events). */
export interface ContextInfo {
  tiers: { tier: number; name: string; messages: number; tokens: number; dropped?: number; why: string }[];
  tokens: number;
  /** 0: the model's context window is unknown, so nothing is left out. */
  budget: number;
  pressure: number;
  ledger?: Record<string, number>;
  /** The context window this turn was compiled for (absent: unknown). */
  window?: number;
  /** The "provider/model" that answered the previous turn. */
  model?: string;
  /** What changed since the previous turn (model or window), when something did. */
  switch?: string;
}

export interface SkillList {
  skills: Skill[];
  /** Skills that failed to load, with the reason. */
  problems: { path: string; error: string }[];
}

export type TranscriptItem =
  | { kind: "user"; id: string; text: string; at: number; queued?: boolean }
  | { kind: "assistant"; id: string; text: string; at: number; streaming?: boolean }
  | { kind: "tools"; id: string; tool: string; steps: ToolStep[] }
  | { kind: "approval"; id: string; approvalId: string }
  | { kind: "skill"; id: string; name: string; hash: string }
  /** How the latest model turn's prompt was built (memory engine M1): structure only, never content. */
  | { kind: "context"; id: string; runId?: string; turn: number; info: ContextInfo }
  /** A run changed files in a git workspace; its checkpoints can be shown and undone. */
  | { kind: "changes"; id: string; runId: string }
  /** The agent opened a page in its browser (Phase 5); image is a JPEG data URL. */
  | { kind: "browser"; id: string; url: string; title: string; image?: string; status: string; note?: string }
  /** The server stopped during this run; it can be resumed from its checkpoint. */
  | { kind: "interrupted"; id: string; runId: string }
  /** The server's statement after a read-only run asked or claimed a change: nothing was changed. */
  | { kind: "readonly"; id: string; text: string }
  | { kind: "status"; id: string; text: string; tone: "ai" | "warning" | "danger" }
  | { kind: "answers"; id: string; pairs: { label: string; value: string }[] };

export interface QuestionOption {
  value: string;
  label: string;
  hint?: string;
}

export interface Question {
  key: string;
  title: string;
  options: QuestionOption[];
}

export interface QuestionSet {
  id: string;
  sessionId: string;
  questions: Question[];
  answers: Record<string, string>;
}

export interface PlanStep {
  id: string;
  title: string;
  status: "done" | "current" | "todo" | "failed";
}

export interface Output {
  id: string;
  title: string;
  type: "report" | "build" | "config" | "file";
  at: number;
  sessionId?: string;
}

export interface RunPlan {
  sessionId: string;
  steps: PlanStep[];
  outputs: Output[];
  used: { label: string; value: string }[];
}

export type AttentionKind = "approval" | "question" | "route" | "node" | "budget" | "checkpoint";

export interface AttentionItem {
  id: string;
  kind: AttentionKind;
  title: string;
  detail: string;
  /** Severity used for ordering and the leading icon. */
  severity: "critical" | "high" | "medium" | "info";
  /** Where "Review" / "Open" goes, relative to the app root. */
  href: string;
  at: number;
  /** For approvals: deadline, to show a countdown. */
  expiresAt?: number;
}

export interface SendOptions {
  mode: Mode;
  model: string;
  workspace: string;
  /** Agent mode: a command that must pass before the run counts as done. */
  check?: string;
  /** Agent mode: the run's network when it differs from the server's default. */
  network?: "on" | "off";
  /** The chat's mode (R3): what it may do; the server enforces it. */
  access?: "ask" | "assist" | "operate";
  /** An L3 authorization envelope this message runs under (Q-4); the
   *  message must be exactly its task. */
  grantId?: string;
}

export interface ModelInfo {
  id: string;
  label: string;
  purpose: string;
  provider: string;
}

// GubernClient is the only thing screens talk to.
export interface GubernClient {
  whoami(): Promise<Identity>;
  summary(): Promise<SystemSummary>;
  sessions(): Promise<SessionSummary[]>;
  attention(): Promise<AttentionItem[]>;
  outputs(): Promise<Output[]>;
  models(): Promise<ModelInfo[]>;
  workspaces(): Promise<string[]>;
  /** MCP connectors (Phase 5): external tool providers, never trusted. */
  connectors(): Promise<Connector[]>;
  addConnector(c: ConnectorInput): Promise<Connector>;
  /** Asks to enable a connector; it connects once the approval is granted. */
  enableConnector(id: string): Promise<{ approvalId: string }>;
  disableConnector(id: string): Promise<void>;
  reconnectConnector(id: string): Promise<Connector>;
  removeConnector(id: string): Promise<void>;
  setConnectorToolPolicy(id: string, tool: string, policy: ToolPolicy): Promise<void>;
  /** Write-only: the value is never returned. */
  setConnectorSecret(id: string, name: string, value: string): Promise<void>;
  /** The workspace folders with their paths, and the sandbox commands run in (Phase 4). */
  workspaceList(): Promise<WorkspaceList>;
  /** Stops offering a workspace to runs (the folder itself is untouched). */
  removeWorkspace(name: string): Promise<void>;
  /** Adds a folder as a workspace (workspaces:manage); returns its name. */
  addWorkspace(path: string): Promise<string>;
  /** Paired devices (R2). */
  devices(): Promise<DeviceInfo[]>;
  /** Revokes a device: its credentials stop working on the next request. */
  revokeDevice(id: string): Promise<void>;
  /** A one-time link (and code) that pairs a new device. */
  createDevicePairing(label: string): Promise<DevicePairing>;
  /** This machine's name and TLS listener, as devices see them. */
  remoteAccess(): Promise<RemoteAccess>;
  /** The auto-approve switch, and turning it on (owner, at the PC) or off. */
  autoApprove(): Promise<AutoApprove>;
  setAutoApprove(enabled: boolean): Promise<AutoApprove>;
  /** The emergency stop: its state, stopping all agent work, and releasing it. */
  emergencyStop(): Promise<EmergencyStop>;
  stopAllAgents(reason: string): Promise<EmergencyStopResult>;
  releaseEmergencyStop(): Promise<EmergencyStop>;
  /** PC files: the switch, and the operations it allows. */
  filesAccess(): Promise<FilesAccess>;
  setFilesAccess(mode: FilesMode): Promise<FilesAccess>;
  fileRoots(): Promise<FileRoot[]>;
  listFiles(path: string): Promise<{ path: string; entries: FileEntry[] }>;
  readFile(path: string): Promise<Blob>;
  writeFile(path: string, data: Blob | string, overwrite: boolean): Promise<void>;
  makeFolder(path: string): Promise<void>;
  renameFile(from: string, to: string): Promise<void>;
  deleteFile(path: string): Promise<void>;
  /** "Work here with an agent": the folder as a workspace; returns its name. */
  workHere(path: string): Promise<string>;
  gitStatus(workspace: string): Promise<GitStatus>;
  gitDiff(workspace: string, file: string): Promise<string>;
  /** Commits files (all changes when empty); returns the short hash. */
  gitCommit(workspace: string, message: string, files: string[]): Promise<string>;
  /** Asks to push; the push runs once its approval is decided. */
  gitPush(workspace: string): Promise<{ approvalId: string }>;
  /** The language server's errors and warnings for a file of a workspace (Studio). */
  diagnostics(workspace: string, file: string): Promise<Diagnostics>;
  symbol(workspace: string, file: string, line: number, col: number, what: SymbolQuery): Promise<SymbolResult>;
  /** The model registry and the owner's model policy (E5a). */
  modelRegistry(): Promise<ModelRegistry>;
  probeModels(): Promise<ModelRegistry>;
  /** Runs the tool-calling cases against one local model; nothing is executed. */
  evaluateModel(id: string): Promise<ModelRegistry>;
  setModelRoles(roles: Record<string, string[]>): Promise<ModelRegistry>;
  setModelsOffline(offline: boolean): Promise<ModelRegistry>;
  localModels(): Promise<LocalModels>;
  /** Asks to pull (download) or remove a local model: opens an approval. */
  requestLocalModel(model: string, remove: boolean): Promise<{ approvalId: string }>;
  hardware(): Promise<Hardware>;
  /** Every message in every chat the caller may read. */
  searchChats(q: string): Promise<ChatSearchHit[]>;
  /** PC files under root by name (and contents when asked); partial when a limit cut it short. */
  searchFiles(root: string, q: string, content: boolean): Promise<{ hits: FileSearchHit[]; partial: boolean }>;
  skills(): Promise<SkillList>;
  skill(name: string): Promise<{ skill: Skill; body: string }>;
  setSkillEnabled(name: string, enabled: boolean): Promise<Skill>;
  installSkill(source: string): Promise<SkillInstall>;

  /** Live views: synchronous snapshot plus change subscription. */
  transcript(sessionId: string): TranscriptItem[];
  approval(approvalId: string): Approval | undefined;
  questions(sessionId: string): QuestionSet | undefined;
  plan(sessionId: string): RunPlan | undefined;
  isRunning(sessionId: string): boolean;
  subscribe(listener: () => void): () => void;

  /** Starts a session when sessionId is undefined; returns its id. */
  send(sessionId: string | undefined, text: string, opts: SendOptions): Promise<string>;
  stop(sessionId: string): void;
  /** Continues an interrupted run from its last checkpoint (Phase 3). */
  resumeRun(sessionId: string, runId: string): Promise<void>;
  /** A run's git checkpoints (Phase 4). */
  runChanges(runId: string): Promise<RunCheckpoint[]>;
  runDiff(runId: string, step: number): Promise<string>;
  /** Asks to restore the workspace to a checkpoint; it happens once approved. */
  /** With files, only those go back (undo one file). */
  restoreRun(runId: string, step: number, files?: string[]): Promise<{ approvalId: string; files: string[] }>;
  decide(approvalId: string, approve: boolean): Promise<void>;
  answer(setId: string, key: string, value: string): void;
  skipQuestion(setId: string, key: string): void;
  rename(sessionId: string, title: string): void;
  setPinned(sessionId: string, pinned: boolean): void;
  remove(sessionId: string): void;
}
