// Gubern's own configuration, through the maintenance path (decision D18;
// GET/POST /api/maintenance/config). Reading shows the active text and its
// hash; proposing validates the new text on the server and opens a
// high-risk approval that shows the diff. Nothing changes until a person
// approves it, and the server re-checks the file hasn't changed since.
import { apiJSON, HttpError } from "./auth";

export interface ActiveConfig {
  text: string;
  sha256: string;
}

export type ProposeResult = { ok: true; approvalId: string } | { ok: false; message: string };

export async function activeConfig(): Promise<ActiveConfig> {
  return apiJSON<ActiveConfig>("/api/maintenance/config");
}

export async function proposeConfig(text: string): Promise<ProposeResult> {
  try {
    const b = await apiJSON<{ approval_id: string }>("/api/maintenance/config", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ text }),
    });
    return { ok: true, approvalId: b.approval_id };
  } catch (e) {
    if (e instanceof HttpError) {
      if (e.status === 422) return { ok: false, message: e.message || "The server refused this configuration." };
      if (e.status === 403) return { ok: false, message: "Only a person with system access, at this computer, can propose a change." };
    }
    throw e;
  }
}
