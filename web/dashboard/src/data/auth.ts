// Signing in to the dashboard. The API key is sent once, to POST
// /api/session, and the server answers with an HttpOnly, SameSite=Strict
// session cookie. The key is never stored in the browser: no script on the
// page can read the cookie, and it is sent only to this origin. Every request
// carries X-Gubern-Request, which the server requires for writes made with
// a session (a cross-site page can't add it).

const GUARD = { "X-Gubern-Request": "1" } as const;

/** "unknown" until the first check of the session, then in or out. */
export type AuthState = "unknown" | "in" | "out";
let state: AuthState = "unknown";

const listeners = new Set<() => void>();
function set(next: AuthState) {
  if (next === state) return;
  state = next;
  listeners.forEach((l) => l());
}

/** Subscribe to sign-in / sign-out. */
export function onAuthChange(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

export function authState(): AuthState {
  return state;
}

// Sessions from before this version kept the key in web storage; drop it.
try {
  sessionStorage.removeItem("gubern.apiKey");
  localStorage.removeItem("gubern.apiKey");
} catch {
  /* storage unavailable */
}

/** Asks the server whether this browser has a live session. */
export async function checkSession(): Promise<AuthState> {
  try {
    const res = await fetch("/api/me", { headers: { ...GUARD, Accept: "application/json" }, credentials: "same-origin" });
    if (res.ok) set("in");
    // Only an explicit "not signed in" signs out; a server error or an
    // unreachable server keeps the last known state.
    else if (res.status === 401 || res.status === 403) set("out");
    else if (state === "unknown") set("out");
  } catch {
    if (state === "unknown") set("out");
  }
  return state;
}

export type SignInResult = { ok: true } | { ok: false; status: number; message: string };

/** Exchanges an API key for a session cookie. The key isn't kept. */
export async function signIn(key: string, remember: boolean): Promise<SignInResult> {
  const res = await fetch("/api/session", {
    method: "POST",
    credentials: "same-origin",
    headers: { ...GUARD, Authorization: `Bearer ${key.trim()}`, "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify({ remember }),
  });
  if (!res.ok) {
    let message = "";
    try {
      message = ((await res.json()) as { error?: string }).error ?? "";
    } catch {
      /* not JSON */
    }
    return { ok: false, status: res.status, message };
  }
  set("in");
  return { ok: true };
}

/** Ends the session on the server and here. */
export async function signOut(): Promise<void> {
  try {
    await fetch("/api/session", { method: "DELETE", credentials: "same-origin", headers: GUARD });
  } finally {
    set("out");
  }
}

/** True when the dashboard runs on the in-memory mock (?mock=1). */
export function mockMode(): boolean {
  if (typeof window === "undefined") return false;
  const q = new URLSearchParams(window.location.search);
  if (q.get("mock") === "1") {
    try {
      sessionStorage.setItem("gubern.mock", "1");
    } catch {
      /* ignore */
    }
    return true;
  }
  if (q.get("mock") === "0") {
    try {
      sessionStorage.removeItem("gubern.mock");
    } catch {
      /* ignore */
    }
    return false;
  }
  try {
    return sessionStorage.getItem("gubern.mock") === "1";
  } catch {
    return false;
  }
}

export class HttpError extends Error {
  readonly status: number;
  readonly reason?: string;
  /** The refusal's JSON body, for refusals that carry more than a reason
   *  (a presence-required refusal carries the confirmation to open). */
  readonly body?: Record<string, unknown>;
  constructor(path: string, status: number, reason?: string, message?: string, body?: Record<string, unknown>) {
    super(message || `${path} returned ${status}`);
    this.name = "HttpError";
    this.status = status;
    this.reason = reason;
    this.body = body;
  }
}

/** fetch with the session cookie and the request guard. A 401 means the
 * session ended (expired, signed out elsewhere, or its key was revoked). */
export async function authFetch(path: string, init: RequestInit = {}, opts: { keepSessionOn401?: boolean } = {}): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set("X-Gubern-Request", "1");
  if (!headers.has("Accept")) headers.set("Accept", "application/json");
  const res = await fetch(path, { ...init, headers, credentials: "same-origin" });
  // A 401 means the session ended, except where the request carries a key
  // the person just typed (a step-up): a typo mustn't sign them out.
  if (res.status === 401 && !opts.keepSessionOn401) set("out");
  return res;
}

/** JSON request; non-2xx becomes an HttpError carrying the server's reason. */
export async function apiJSON<T>(path: string, init: RequestInit = {}): Promise<T> {
  const res = await authFetch(path, init);
  if (!res.ok) {
    let reason: string | undefined;
    let message: string | undefined;
    let body: Record<string, unknown> | undefined;
    try {
      body = (await res.json()) as Record<string, unknown>;
      reason = typeof body.reason === "string" ? body.reason : undefined;
      message = typeof body.error === "string" ? body.error : undefined;
    } catch {
      /* not JSON */
    }
    throw new HttpError(path, res.status, reason, message, body);
  }
  return (await res.json()) as T;
}
