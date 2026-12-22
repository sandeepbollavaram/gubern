import { afterEach, describe, expect, it, vi } from "vitest";
import { coalesce } from "./coalesce";

afterEach(() => vi.useRealTimers());

describe("coalesce", () => {
  it("folds a burst of changes into one refetch per interval", () => {
    vi.useFakeTimers();
    const fn = vi.fn();
    const c = coalesce(fn, 1000);
    for (let i = 0; i < 200; i++) c.call(); // a busy run's events
    vi.advanceTimersByTime(0);
    expect(fn).toHaveBeenCalledTimes(1); // the first change shows at once
    for (let i = 0; i < 200; i++) c.call();
    vi.advanceTimersByTime(999);
    expect(fn).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(1);
    expect(fn).toHaveBeenCalledTimes(2); // and the rest within a second, once
    vi.advanceTimersByTime(5000);
    expect(fn).toHaveBeenCalledTimes(2);
  });

  it("drops a pending run on cancel", () => {
    vi.useFakeTimers();
    const fn = vi.fn();
    const c = coalesce(fn, 1000);
    c.call();
    vi.advanceTimersByTime(0);
    c.call();
    c.cancel();
    vi.advanceTimersByTime(2000);
    expect(fn).toHaveBeenCalledTimes(1);
  });
});
