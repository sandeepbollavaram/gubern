import { describe, expect, it } from "vitest";
import { commandSuggestions, expandCommand, splitAttachments, withAttachments, SLASH_COMMANDS } from "./commands";

describe("slash commands", () => {
  it("suggests while the command is being typed", () => {
    expect(commandSuggestions("/")).toHaveLength(SLASH_COMMANDS.length);
    expect(commandSuggestions("/te").map((c) => c.name)).toEqual(["test"]);
    expect(commandSuggestions("/fix it")).toEqual([]);
  });

  it("expands to the same Agent-mode tasks as the phone", () => {
    expect(expandCommand("/fix the login crash")).toEqual({
      mode: "agent",
      text: "Find and fix this problem: the login crash. Make the smallest change that fixes it, run the relevant tests, and summarise what you changed and why.",
    });
    expect(expandCommand("/test")?.text.startsWith("Run the tests.")).toBe(true);
    expect(expandCommand("/test ./api")?.text.startsWith("Run the tests for ./api.")).toBe(true);
    expect(expandCommand("/commit")?.text).toContain("Do not push.");
    expect(expandCommand("/fix")).toBeUndefined();
    expect(expandCommand("/agent hi")).toBeUndefined();
  });

  it("carries attachments inline and shows only their names", () => {
    const sent = withAttachments("look", [{ path: "C:\\p\\plan.md", name: "plan.md", content: "# Plan" }]);
    expect(sent).toContain("--- Attached file: C:\\p\\plan.md ---\n```\n# Plan\n```");
    expect(splitAttachments(sent)).toEqual({ body: "look", files: ["plan.md"] });
    expect(splitAttachments("plain")).toEqual({ body: "plain", files: [] });
  });
});
