import { describe, expect, it } from "vitest";
import { every, scheduleText } from "./schedule";

describe("every", () => {
  it("names an L4 schedule's interval in plain words", () => {
    expect(every(15)).toBe("every 15 minutes");
    expect(every(60)).toBe("every hour");
    expect(every(180)).toBe("every 3 hours");
    expect(every(1440)).toBe("every day");
    expect(every(10080)).toBe("every 7 days");
    expect(every(90)).toBe("every 90 minutes");
  });
  it("doesn't invent an interval it wasn't given", () => {
    expect(every(undefined)).toBe("on a schedule");
    expect(every(0)).toBe("on a schedule");
  });
});


describe("scheduleText", () => {
  it("says how an automation starts", () => {
    expect(scheduleText({ trigger: "webhook" })).toBe("when its webhook is called");
    expect(scheduleText({ cron: "0 9 * * 1-5" })).toBe("on schedule 0 9 * * 1-5");
    expect(scheduleText({ interval_minutes: 60 })).toBe("every hour");
  });
});

describe("scheduleText (E6 stage 2)", () => {
  it("describes a file automation", () => {
    expect(scheduleText({ trigger: "file", watch: "inbox" })).toBe("when files in inbox change");
  });
});

describe("scheduleText (E6 git)", () => {
  it("describes a git automation", () => {
    expect(scheduleText({ trigger: "git", watch: "git:main" })).toBe("when main gets a new commit");
  });
});
