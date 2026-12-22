import { describe, expect, it } from "vitest";
import { isTextFile, offsetOfLine, relativeTo, sortDiagnostics, summarize, positionAt } from "./editorHelpers";

describe("relativeTo", () => {
  it("makes workspace-relative paths with forward slashes", () => {
    expect(relativeTo("C:\\code\\app", "C:\\code\\app\\src\\main.go")).toBe("src/main.go");
    expect(relativeTo("c:\\Code\\App\\", "C:\\code\\app\\a.txt")).toBe("a.txt"); // Windows: no case
    expect(relativeTo("/home/u/app", "/home/u/app/x/y.ts")).toBe("x/y.ts");
    expect(relativeTo("/home/u/app", "/home/u/app")).toBe("");
  });
  it("refuses paths outside the workspace", () => {
    expect(relativeTo("/home/u/app", "/home/u/apple/x.ts")).toBeUndefined(); // a prefix isn't a parent
    expect(relativeTo("/home/u/app", "/home/u/other.ts")).toBeUndefined();
    expect(relativeTo("/home/u/app", "/home/u/app/../secret")).toBeUndefined();
    expect(relativeTo("/home/U/app", "/home/u/app/x")).toBeUndefined(); // POSIX: case matters
  });
});

describe("offsetOfLine", () => {
  it("finds where a 1-based line starts, clamped", () => {
    const t = "one\ntwo\nthree";
    expect(offsetOfLine(t, 1)).toBe(0);
    expect(offsetOfLine(t, 2)).toBe(4);
    expect(offsetOfLine(t, 3)).toBe(8);
    expect(offsetOfLine(t, 9)).toBe(t.length);
  });
});

describe("diagnostics", () => {
  const items = [
    { line: 9, col: 1, severity: "warning", message: "w" },
    { line: 5, col: 2, severity: "error", message: "e2" },
    { line: 2, col: 1, severity: "hint", message: "h" },
    { line: 1, col: 1, severity: "error", message: "e1" },
  ];
  it("sorts errors first, then by line", () => {
    expect(sortDiagnostics(items).map((d) => d.message)).toEqual(["e1", "e2", "w", "h"]);
  });
  it("summarizes", () => {
    expect(summarize(items)).toBe("2 errors, 1 warning, 1 note");
    expect(summarize([])).toBe("No problems");
  });
});

describe("isTextFile", () => {
  it("opens code and text, not binaries", () => {
    for (const n of ["main.go", "App.tsx", "README", "Makefile", "go.mod", "x.cue"]) expect(isTextFile(n)).toBe(true);
    for (const n of ["logo.png", "app.exe", "data.db"]) expect(isTextFile(n)).toBe(false);
  });
});

describe("positionAt (E12 navigation)", () => {
  it("counts lines and columns from 1", () => {
    expect(positionAt("ab\ncd\n", 0)).toEqual({ line: 1, col: 1 });
    expect(positionAt("ab\ncd\n", 2)).toEqual({ line: 1, col: 3 });
    expect(positionAt("ab\ncd\n", 3)).toEqual({ line: 2, col: 1 });
    expect(positionAt("ab\ncd\n", 5)).toEqual({ line: 2, col: 3 });
    expect(positionAt("ab", 99)).toEqual({ line: 1, col: 3 });
  });
  it("is the inverse of offsetOfLine at a line start", () => {
    const t = "one\ntwo\nthree";
    expect(positionAt(t, offsetOfLine(t, 3))).toEqual({ line: 3, col: 1 });
  });
});

