// A clock that a check or a film turns by hand. It runs in the page before any
// other script: timers and animations then follow it, so a picture at 600 ms is
// the page at 600 ms however slow the machine is. The page shows at time 0.
//   await page.evaluateOnNewDocument(clockwork)
//   await page.evaluate((ms) => clockwork.run(ms), 600)
export function clockwork() {
  if (window.top !== window && !window.name.startsWith('clockwork')) return;
  const frame = window.requestAnimationFrame.bind(window), jobs = new Map(), born = new WeakMap(), day = Date.now();
  let now = 0, serial = 1e6;
  const later = (every) => (fn, ms, ...more) => {
    const wait = Math.max(every ? 1 : 0, +ms || 0);
    jobs.set(++serial, { at: now + wait, every: every && wait, run: () => fn(...more) });
    return serial;
  };
  window.setTimeout = later(false);
  window.setInterval = later(true);
  window.clearTimeout = window.clearInterval = (id) => { jobs.delete(id); };
  performance.now = () => now;
  Date.now = () => day + now;

  /** Every animation stands where the clock says. One that the page itself
      holds, because it waits for the reader, stays where it is. */
  function place() {
    for (const a of document.getAnimations()) {
      if (a.timeline !== document.timeline) continue;
      if (a.playState === 'paused' && !born.has(a)) continue;
      if (!born.has(a)) born.set(a, now);
      const at = now - born.get(a), { endTime } = a.effect.getComputedTiming();
      if (at >= endTime) { a.finish(); continue; }
      if (a.playState !== 'paused') a.pause();
      a.currentTime = at;
    }
  }
  const settle = async () => { for (let i = 0; i < 6; i++) await null; };
  window.clockwork = {
    get now() { return now; },
    /** Turns the clock. A frame is drawn at each step of so many ms. */
    async run(ms, step = 10) {
      const end = now + ms;
      await settle();
      place();
      while (now < end) {
        const next = Math.min(end, now + step, ...[...jobs.values()].map((j) => Math.max(now, j.at)));
        now = next;
        for (const [id, job] of [...jobs].sort((a, b) => a[1].at - b[1].at)) {
          if (job.at > now || !jobs.has(id)) continue;
          if (job.every) job.at += job.every;
          else jobs.delete(id);
          job.run();
          await settle();
        }
        place();
        await settle();
        await new Promise((r) => { frame(r); });
        window.clockwork.each?.(now);
      }
    },
  };
}
