/* The simulated host of the sample pages that show the states of their data.
   It is a part of the showcase, and no part of the kit. The build gives it
   cases.json in place of the null below, and puts it before pieces.js.
   HOOKS.md "Data states" says how to write a case.

   ?case=   the case, or data-case on the root
   ?now=    another time for the clock
   ?speed=  a faster clock for the loads, for a check */
(() => {
  'use strict';
  const CASES = /*cases*/null;
  const root = document.documentElement, params = new URLSearchParams(location.search);
  const page = CASES?.[root.dataset.page];
  if (!page) return;
  const plan = page.cases[params.get('case') ?? root.dataset.case] ?? {};
  const LIMIT = 10000, AGAIN = 60000, speed = +params.get('speed') || 1;
  const begin = Date.parse(params.get('now') ?? plan.clock ?? page.clock);
  /** A time of the case, such as 09:08, on the day of its clock. */
  const timeOf = (text) => Date.parse(`${new Date(begin).toISOString().slice(0, 10)}T${text}Z`);
  const all = (sel) => [...document.querySelectorAll(sel)];

  // The values of a case stand in the page before the kit reads it.
  for (const [sel, html] of Object.entries(plan.html ?? {})) for (const el of all(sel)) el.innerHTML = html;
  for (const [sel, data] of Object.entries(plan.data ?? {})) for (const el of all(sel)) Object.assign(el.dataset, data);

  /** Takes the items of a part out of the page, or puts them back. */
  const taken = {};
  function items(name, out) {
    if (out) taken[name] ??= all(`[data-part="${name}"] :is(.row, tbody tr, .actlog > li, .flow > li)`).map((el) => [el, el.parentNode]);
    else if (!taken[name]) return;
    for (const [el, parent] of taken[name]) if (out) el.remove(); else parent.append(el);
    if (!out) delete taken[name];
  }

  window.piecesHost = ({ LocalHost, SimLiveHost, PEERS }) => {
    const frame = document.querySelector('.live');
    const fns = new Set(), state = {}, timers = {}, names = [...new Set(all('[data-part]').map((el) => el.dataset.part))];
    let from = performance.now();

    class CaseHost extends (frame ? SimLiveHost : LocalHost) {
      now = () => (begin ? begin + (performance.now() - from) * speed : Date.now());
      parts = {
        get: (name) => state[name],
        subscribe: (fn) => fns.add(fn),
        reload: (name) => load(name, state[name].tries + 1),
      };
      setConnection(value) {
        if (value === this.connection.value) return;
        if (value === 'offline') this.connection.since = this.now();
        else delete this.connection.since;
        super.setConnection(value);
        // The host asks for each part again. A source that is late stays late.
        if (value === 'live') for (const name of names) if (state[name].status === 'ready' && !stepOf(name).late) load(name, Infinity);
      }
    }
    const host = new CaseHost(...(frame ? PEERS[frame.dataset.actionsLog] : []));
    const stepOf = (name, i = 1) => { const steps = plan.parts?.[name] ?? [{}]; return i > steps.length ? {} : steps[i - 1]; };
    const tell = (name, next) => { state[name] = { ...next, write: () => items(name, next.none) }; fns.forEach((fn) => fn(name)); };

    /** One try of one part. */
    function load(name, tries) {
      const step = stepOf(name, tries), { after = 0, fail, none, at } = step;
      clearTimeout(timers[name]);
      const later = (ms, fn) => { timers[name] = setTimeout(fn, ms / speed); };
      const give = () => {
        if (fail) return tell(name, { status: 'failed', cause: fail, tries });
        tell(name, { status: 'ready', at: at ? timeOf(at) : host.now(), none, tries });
        // Fresh data comes again before it ages.
        const again = () => { if (host.connection.value === 'live') tell(name, { ...state[name], at: host.now() }); later(AGAIN, again); };
        if (!at) later(AGAIN, again);
      };
      if (!after) return give();
      tell(name, { status: 'loading', tries });
      if (after < LIMIT) later(after, give);
      else later(LIMIT, () => tell(name, { status: 'failed', cause: 'No answer in 10 s.', tries }));
    }
    function start() {
      from = performance.now();
      if (plan.off) { host.setConnection('offline'); host.connection.since = timeOf(plan.off); }
      for (const name of names) load(name, 1);
    }
    start();
    // An explorer that holds the page says when it shows.
    for (const type of root.hasAttribute('data-motion-hold') ? ['pieces:start'] : ['pieces:show', 'pieces:start']) document.addEventListener(type, start);
    return host;
  };
})();
