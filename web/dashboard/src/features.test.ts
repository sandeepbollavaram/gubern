import { describe, expect, it } from "vitest";
import { FEATURES } from "./features";

// Release discipline: a surface without a backend stays hidden. A flag may be
// turned on only in the change that adds its API, and that change updates this
// list with the endpoint it relies on.
const BACKED_BY: Partial<Record<keyof typeof FEATURES, string>> = {
  automations: "L4 schedules: GET/DELETE /api/autonomy/grants, POST /api/autonomy/grants/{id}/renew, GET /api/autonomy?grant_id=",
  // modelPicker: "submit `model` field + GET /api/models",
  // settingsPreviewSections: "provider, channel and notification settings APIs",
};

describe("FEATURES", () => {
  it("shows nothing that has no backend", () => {
    for (const [name, on] of Object.entries(FEATURES)) {
      if (on) {
        expect(BACKED_BY[name as keyof typeof FEATURES], `${name} is on without a backing API`).toBeTruthy();
      }
    }
  });
});
