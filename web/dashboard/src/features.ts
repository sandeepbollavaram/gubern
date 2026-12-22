// Surfaces that are designed but have no backend yet. Each stays hidden until
// the server API it needs exists; flip a flag only in the change that wires
// that API (src/features.test.ts fails if one is turned on without it).
//
// The rule (Gubern master plan, release discipline): a control or number is
// shown only when an API backs it. Nothing here may show simulated data.
export const FEATURES = {
  /** Scheduled agent tasks: L4 Continuous schedules (GET/DELETE
   * /api/autonomy/grants, POST .../renew, GET /api/autonomy?grant_id= for
   * run history); created in a chat's Autonomy card at the PC. */
  automations: true,
  /** Choosing the model per run. Submit has no `model` field yet (R4). */
  modelPicker: false,
  /** Settings sections that only had preview data: API keys, approvals
   * policy, providers, channels, notification routing, spend (R7). */
  settingsPreviewSections: false,
} as const;

export type Feature = keyof typeof FEATURES;
