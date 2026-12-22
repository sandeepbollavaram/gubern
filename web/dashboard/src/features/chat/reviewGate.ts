import type { Approval } from "../../data/model";

/** A target longer than this is truncated on the summary (UX §4.1). */
export const SUMMARY_TARGET_CHARS = 160;

const REASON_TEXT: Record<string, string> = {
  "changes-several-files": "it changes more than one file",
  "asks-for-grant": "it asks for a grant",
  truncated: "the command is longer than the summary shows",
};

/** The Review gate (R15, UX §4.1, decision D-UX1): when the action changes
 *  more than one file, asks for a grant, or its target doesn't fit the
 *  summary, Approve stays disabled until Review has been opened. The reasons
 *  come from the server, except truncation, which only the client knows. */
export function reviewGate(a: Pick<Approval, "reviewRequired" | "command">, reviewOpened: boolean) {
  const reasons = [...(a.reviewRequired ?? [])];
  if ((a.command?.length ?? 0) > SUMMARY_TARGET_CHARS) reasons.push("truncated");
  const needsReview = reasons.length > 0;
  return {
    needsReview,
    reasons,
    why: reasons.map((r) => REASON_TEXT[r] ?? r).join(", "),
    approveEnabled: !needsReview || reviewOpened,
  };
}
