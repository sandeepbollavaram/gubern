import { defineConfig } from "vitest/config";

// Unit tests for the dashboard's data layer and helpers. They run in Node: the
// code under test talks to fetch, which each test replaces with a recorder.
//
// Windows: run `npm test` from a path whose drive letter is upper case
// (S:\...). Started from "s:\..." Vitest sees two spellings of the same files
// and every suite fails with "Cannot read properties of undefined (reading
// 'config')". Linux and macOS are unaffected.
export default defineConfig({
  test: {
    environment: "node",
    include: ["src/**/*.test.ts"],
  },
});
