// coalesce returns a function that runs fn at most once per `ms`: the first
// call schedules it (immediately if the last run was long enough ago), and
// calls in between are folded into that one run. cancel() drops a pending
// run.
//
// The dashboard refetches its lists when the client reports a change. A run
// reports one for every streamed event, so without this a busy run turned
// into a refetch storm (over 100 requests a second) that tripped the
// server's burst protection and locked the owner out for five minutes
// (found by the G-12 browser run).
export function coalesce(fn: () => void, ms: number): { call: () => void; cancel: () => void } {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let last = -Infinity;
  return {
    call: () => {
      if (timer !== undefined) return;
      const wait = Math.max(0, ms - (Date.now() - last));
      timer = setTimeout(() => {
        timer = undefined;
        last = Date.now();
        fn();
      }, wait);
    },
    cancel: () => {
      if (timer !== undefined) clearTimeout(timer);
      timer = undefined;
    },
  };
}
