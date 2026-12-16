/** Runs fn now, then again every ms after the last run ended, until stopped.
 *  One at a time: an answer slower than ms is waited for, not asked for
 *  again, so a slow daemon never gets a queue of the same question. */
export function poll(fn: () => Promise<unknown>, every: number): () => void {
  let timer: ReturnType<typeof setTimeout>;
  let on = true;
  const run = async () => {
    await fn().catch(() => {});
    if (on) timer = setTimeout(run, every);
  };
  run();
  return () => {
    on = false;
    clearTimeout(timer);
  };
}
