/* Pieces: behaviour. One classic script, no dependency, no colour value.
   Part 1 is the host seam, part 2 the parts that JS draws (charts, gauges,
   meters, code lines), part 3 the controls, part 4 the live blocks, part 5
   the states of data.
   HOOKS.md lists every class this file adds. */
(() => {
  'use strict';
  const root = document.documentElement;
  const $ = (sel, el = document) => el.querySelector(sel);
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];
  const h = (tag, cls, text) => {
    const el = document.createElement(tag);
    if (cls) el.className = cls;
    if (text != null) el.textContent = text;
    if (tag === 'button') el.type = tag;
    return el;
  };
  const rect = (el) => el.getBoundingClientRect();
  const put = (el, key, value) => { if (value) el.dataset[key] = value; else delete el.dataset[key]; };
  const params = new URLSearchParams(location.search);

  /* ==== 1. The host seam ==============================================
     host.identity                      { id, name, kind, role }
     host.presence.subscribe(fn)        fn(list of participants)
     host.state.get / set / subscribe   shared state by path
     host.actions.list / subscribe      actions with their status
     host.connection.value / subscribe  "live" | "offline"
     host.dispatch({ type, payload })   -> { id, status }
     host.undo(id)                      only while the action is pending
     host.now(), host.connection.since  the clock, the time of a loss, in ms
     host.parts.get(name)               { status, at, cause, tries, write }
                                        "loading" | "ready" | "failed"
     host.parts.subscribe / reload      fn(name), and a new load at once
     A page talks to this interface only, so a real shared host can replace
     the simulated one with no change to the page: window.piecesHost(kit)
     returns it. */

  const UNDO_MS = 4000;

  const emitter = () => {
    const fns = new Set();
    return {
      emit: (value) => fns.forEach((fn) => fn(value)),
      on: (fn) => (fns.add(fn), () => fns.delete(fn)),
    };
  };

  /** The static tier: state in memory, no peers, an action resolves here. */
  class LocalHost {
    tier = 'local';
    identity = { id: 'you', name: 'You', kind: 'person', role: 'owner' };
    #values = new Map();
    #stateBus = emitter();
    #actionBus = emitter();
    #presenceBus = emitter();
    #people = [this.identity];
    #nextId = 1;

    presence = {
      subscribe: (fn) => (fn(this.#people), this.#presenceBus.on(fn)),
    };
    state = {
      get: (path) => this.#values.get(path),
      set: (path, value) => {
        this.#values.set(path, value);
        this.#stateBus.emit({ path, value });
      },
      subscribe: (path, fn) => this.#stateBus.on((e) => e.path === path && fn(e.value)),
    };
    actions = { list: [], subscribe: (fn) => this.#actionBus.on(fn) };
    connection = { value: 'live', subscribe: () => () => {} };
    now = () => Date.now();
    parts = { get: () => ({ status: 'ready' }), subscribe: () => {}, reload: () => {} };

    setPeople(list) {
      this.#people = list;
      this.#presenceBus.emit(list);
    }
    update(action, change) {
      Object.assign(action, change);
      this.#actionBus.emit(action);
    }
    dispatch({ type, payload = {}, words = type }) {
      const action = { id: this.#nextId++, type, payload, words, status: 'pending', wait: 'undo', actor: this.identity, at: new Date(this.now()) };
      this.actions.list.push(action);
      this.#actionBus.emit(action);
      action.timer = setTimeout(() => this.send(action), UNDO_MS);
      return action;
    }
    undo(id) {
      const action = this.actions.list.find((a) => a.id === id);
      if (!action || action.status !== 'pending') return false;
      clearTimeout(action.timer);
      this.update(action, { status: 'undone', wait: null });
      return true;
    }
    send(action) {
      this.apply(action);
      this.update(action, { status: 'acked', wait: null });
    }
    apply({ type, payload }) {
      if (type === 'decision.choose') this.state.set('decision.choice', payload.option);
      if (type === 'work.approve') this.state.set(`work.${payload.item}`, 'approved');
      if (type === 'work.hold') this.state.set(`work.${payload.item}`, 'held');
    }
  }

  /** The live tier, simulated: scripted peers, an ack after about 900 ms and
      a queue that waits while the connection is down. */
  class SimLiveHost extends LocalHost {
    tier = 'live';
    #connectionBus = emitter();
    connection = {
      value: 'live',
      subscribe: (fn) => (fn(this.connection.value), this.#connectionBus.on(fn)),
    };

    constructor(peers, script = []) {
      super();
      this.setPeople([this.identity, ...peers]);
      // Peers move a little, so the reader sees that the region is shared.
      let step = 0;
      if (script.length) {
        setInterval(() => {
          if (this.connection.value !== 'live') return;
          const { id, activity } = script[step++ % script.length];
          peers = peers.map((p) => (p.id === id ? { ...p, activity } : p));
          this.setPeople([this.identity, ...peers]);
        }, 12000);
      }
    }
    setConnection(value) {
      if (value === this.connection.value) return;
      this.connection.value = value;
      this.#connectionBus.emit(value);
      if (value === 'live') this.actions.list.filter((a) => a.wait === 'connection').forEach((a) => this.send(a));
    }
    send(action) {
      if (this.connection.value === 'offline') return this.update(action, { wait: 'connection' });
      this.update(action, { status: 'sent', wait: null });
      setTimeout(() => {
        this.apply(action);
        this.update(action, { status: 'acked', reply: SimLiveHost.reply(action) });
      }, 900);
    }
    static reply({ type, payload }) {
      return {
        'decision.choose': 'Opening the change now.',
        'decision.ask': 'Garage costs disk; the others cost recovery time. I can post the run logs.',
        'work.approve': `${payload.item} joins the merge queue.`,
        'work.hold': `${payload.item} stays where it is.`,
      }[type];
    }
  }

  /* ==== 2. Drawn parts ================================================ */

  const NS = 'http://www.w3.org/2000/svg';
  const S = (parent, tag, attrs = {}, text) => {
    const el = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs)) if (v != null) el.setAttribute(k, typeof v === 'number' ? +v.toFixed(2) : v);
    if (text != null) el.textContent = text;
    parent.append(el);
    return el;
  };
  const cssVar = (el, name, fallback) => getComputedStyle(el).getPropertyValue(name).trim() || fallback;

  function chartSwitches(el) {
    const num = (n, d) => { const v = parseFloat(cssVar(el, n, '')); return Number.isFinite(v) ? v : d; };
    return {
      radius: num('--chart-bar-radius', 0),
      point: cssVar(el, '--chart-point', 'circle'),
      pointSize: num('--chart-point-size', 4),
      grid: cssVar(el, '--chart-grid', 'lines'),
      endpoint: cssVar(el, '--chart-endpoint', 'plain'),
      ground: cssVar(el, '--chart-ground', 'none'),
      step: cssVar(el, '--chart-step', 'none') === 'step',
      overlap: num('--chart-pair-overlap', 0),
      barShare: num('--chart-bar-share', 0.72),
      barSize: num('--chart-bar-size', 20),
      rowSize: num('--chart-row-size', 0),
      height: num('--chart-height', el.clientWidth < 480 ? 230 : 290),
      panel: num('--chart-panel-height', el.clientWidth < 480 ? 72 : 96),
      values: cssVar(el, '--chart-values', ''),
      few: cssVar(el, '--chart-ticks', '') === 'few',
      units: num('--chart-units-height', el.clientWidth < 600 ? 260 : 130),
    };
  }

  function readTable(table) {
    const heads = $$('thead th', table).slice(1).map((th) => ({ name: th.textContent.trim(), label: th.dataset.label }));
    // The two columns of a range are a band, not series.
    const ends = (table.dataset.range ?? '').split(' ').map((name) => heads.findIndex((s) => s.name === name));
    const own = (list) => list.filter((_, k) => !ends.includes(k));
    return {
      type: table.dataset.chart,
      focal: table.dataset.focal,
      focalAt: table.dataset.focalAt,
      range: ends.length === 2 && ends.every((k) => k >= 0),
      unit: table.dataset.unit,
      target: table.dataset.target ? { value: +table.dataset.target, label: table.dataset.targetLabel } : null,
      note: table.dataset.note ? { at: table.dataset.noteAt, text: table.dataset.note } : null,
      series: own(heads),
      rows: $$('tbody tr', table).map((tr) => {
        const [name, ...texts] = [...tr.cells].map((c) => c.textContent.trim()), values = texts.map(parseFloat);
        return { name, values: own(values), texts: own(texts), ends: ends.map((k) => values[k]) };
      }),
    };
  }

  const niceStep = (span, count) => {
    const raw = span / count;
    const mag = 10 ** Math.floor(Math.log10(raw));
    return [1, 2, 2.5, 5, 10].find((m) => m * mag >= raw) * mag;
  };
  const ticksFor = (lo, hi, step) => {
    const out = [];
    for (let v = lo; v <= hi + step / 1e6; v += step) out.push(+v.toFixed(6));
    return out;
  };
  const known = Number.isFinite;
  const touch = (a, b, room = 0) => a.x0 < b.x1 + room && b.x0 < a.x1 + room && a.y0 < b.y1 && b.y0 < a.y1;
  /** "few" keeps every second value line, where that ends on the last one. */
  const linesFor = (lo, hi, step, few) => ticksFor(lo, hi, few && Math.round((hi - lo) / step) % 2 === 0 ? step * 2 : step);

  /** A line has gaps: each run of numbers is one path. */
  const runsOf = (pts) => pts.reduce((runs, p) => {
    if (known(p[1])) runs.at(-1).push(p);
    else runs.push([]);
    return runs;
  }, [[]]).filter((run) => run.length);
  const pathOf = (pts, step) => runsOf(pts).map((run) => trace(run, step)).join('');
  const most = (rows) => Math.max(...rows.flatMap((r) => r.values).filter(known));
  const trace = (run, step) => run.map(([a, b], i) => (i === 0 ? `M${a} ${b}` : step ? `H${a}V${b}` : `L${a} ${b}`)).join('');

  /** The rows whose value a chart prints at "key", the most important first:
      focal, highest, last, first, lowest. A tie takes a row that is in. */
  function keyRows(values, focal = -1) {
    const rows = values.flatMap((v, i) => (known(v) ? [i] : [])), out = new Set(focal < 0 ? [] : [focal]);
    const add = (goal, own) => { if (![...out, ...own].some((i) => values[i] === goal)) out.add(values.indexOf(goal)); };
    const all = rows.map((i) => values[i]);
    add(Math.max(...all), [rows[0], rows.at(-1)]);
    out.add(rows.at(-1)).add(rows[0]);
    add(Math.min(...all), []);
    return [...out];
  }
  const drop = (...labels) => labels.forEach(({ el, tag }) => { el.remove(); tag.remove(); });
  const thin = ({ el, tag }) => { el.dataset.thin = tag.dataset.thin = ''; };

  /** Category names. If they would touch, they thin out to an even step. The
      first and the last always print. */
  function categories(p, rows, x, y) {
    const n = rows.length, all = rows.map((r, i) => S(p.text, 'text', { class: 'tick', 'data-axis': 'category', x: x(i), y, 'text-anchor': 'middle' }, r.name));
    const wide = Math.max(...all.map((el) => el.getComputedTextLength())) + 6;
    const least = Math.ceil(wide / Math.abs(x(1) - x(0)));
    if (n < 3 || least < 2) return;
    // A step that ends on the last name is even. Take one if it is near.
    let step = least;
    while (step <= 2 * least && (n - 1) % step) step += 1;
    if (step > 2 * least) step = least;
    all.forEach((el, i) => { if (i < n - 1 && (i % step || (i && n - 1 - i < least))) el.dataset.thin = ''; });
  }

  /** A bar with its two value-end corners rounded. */
  const barPath = (x, y, w, hgt, r, end) => {
    r = Math.max(0, Math.min(r, w / 2, hgt / 2));
    if (!r) return `M${x} ${y}h${w}v${hgt}h${-w}z`;
    return end === 'top'
      ? `M${x} ${y + hgt}V${y + r}q0 ${-r} ${r} ${-r}h${w - 2 * r}q${r} 0 ${r} ${r}V${y + hgt}z`
      : `M${x} ${y}h${w - r}q${r} 0 ${r} ${r}v${hgt - 2 * r}q0 ${r} ${-r} ${r}h${-(w - r)}z`;
  };

  class Plot {
    constructor(box, width, sw) {
      this.sw = sw;
      this.W = width;
      box.replaceChildren();
      this.svg = S(box, 'svg', { class: 'chart-svg', width, 'aria-hidden': 'true', focusable: 'false' });
      this.ground = S(this.svg, 'g', { class: 'chart-ground' });
      this.grid = S(this.svg, 'g', { class: 'chart-grid' });
      this.marks = S(this.svg, 'g', { class: 'chart-marks' });
      this.front = S(this.svg, 'g', { class: 'chart-front' });
      this.text = S(this.svg, 'g', { class: 'chart-text' });
    }
    /** Text with a tag rect behind it. The tag shows only if a direction asks. */
    label(cls, x, y, text, attrs = {}) {
      const tag = S(this.text, 'rect', { class: 'label-tag', 'data-for': cls });
      const el = S(this.text, 'text', { class: cls, x, y, ...attrs }, text);
      const b = el.getBBox();
      for (const [k, v] of Object.entries({ x: b.x - 4, y: b.y - 1, width: b.width + 8, height: b.height + 2 })) tag.setAttribute(k, v.toFixed(1));
      return { el, tag, x0: b.x, x1: b.x + b.width, y0: b.y, y1: b.y + b.height, w: b.width };
    }
    measure(cls, text, attrs = {}) {
      const el = S(this.text, 'text', { class: cls, x: 0, y: 0, ...attrs }, text);
      const w = el.getComputedTextLength();
      el.remove();
      return w;
    }
    /** The box a label takes around its baseline: width, ascent, descent. */
    size(cls, text, attrs = {}) {
      const el = S(this.text, 'text', { class: cls, x: 0, y: 0, ...attrs }, text);
      const b = el.getBBox();
      el.remove();
      return { w: b.width, up: -b.y, down: b.y + b.height };
    }
    finish(height) {
      this.svg.setAttribute('height', Math.ceil(height));
      this.svg.setAttribute('viewBox', `0 0 ${this.W} ${Math.ceil(height)}`);
      if (this.sw.ground === 'grid') {
        for (let x = 0.5; x <= this.W; x += 24) S(this.ground, 'path', { d: `M${x} 0V${Math.ceil(height)}` });
        for (let y = 0.5; y <= height; y += 24) S(this.ground, 'path', { d: `M0 ${y}H${this.W}` });
      }
    }
    /** Horizontal value axis lines at each tick, in the direction's style. */
    valueGrid(ticks, y, x0, x1, format) {
      for (const t of ticks) {
        const yy = Math.round(y(t)) + 0.5;
        if (this.sw.grid === 'lines' || this.sw.grid === 'dots') S(this.grid, 'line', { class: 'gridline', 'data-style': this.sw.grid, x1: x0, x2: x1, y1: yy, y2: yy });
        if (this.sw.grid === 'ticks') S(this.grid, 'line', { class: 'axis-tick', x1: x0, x2: x0 + 6, y1: yy, y2: yy });
        S(this.text, 'text', { class: 'tick', 'data-axis': 'value', x: x0 - 8, y: yy + 4, 'text-anchor': 'end' }, format(t));
      }
      if (this.sw.grid === 'ticks') S(this.grid, 'line', { class: 'axis-tick', x1: x0, x2: x0, y1: y(ticks.at(-1)), y2: y(ticks[0]) });
    }
  }

  function drawLine(box, d, W, sw) {
    const p = new Plot(box, W, sw);
    const all = d.rows.flatMap((r) => r.values.concat(d.range ? r.ends : [])).concat(d.target ? [d.target.value] : []).filter(known);
    const min = Math.min(...all), max = Math.max(...all);
    const step = niceStep((max - min) * 1.35, 4);
    const under = Math.floor((min - step * 0.35) / step) * step;
    // No line under zero for a number that is never under zero.
    const lo = min >= 0 ? Math.max(0, under) : under, hi = Math.ceil(max / step) * step;
    const ticks = linesFor(lo, hi, step, sw.few);
    const dec = step % 1 ? 1 : 0;
    const fmt = (t) => t.toFixed(dec);
    const left = Math.max(...ticks.map((t) => p.measure('tick', fmt(t)))) + 10;
    const top = 24, H = sw.height, bottom = 30;
    const focalIdx = Math.max(0, d.series.findIndex((s) => s.name === d.focal));
    const n = d.rows.length;
    const fv = d.rows.map((r) => r.values[focalIdx]);
    // The first and the last row that hold a number.
    const start = fv.findIndex(known), end = fv.findLastIndex(known);
    // A series with data-label says its name at its end.
    const lastText = d.series[focalIdx].label ?? d.rows[end].texts[focalIdx];
    const names = d.series.map((s, k) => (k !== focalIdx && s.label) || '');
    const right = Math.max(16, ...names.map((t) => t && p.measure('series-label', t) + 18), p.measure('endpoint-label', lastText) + (sw.endpoint === 'boxed' ? 26 : 18));
    const x0 = left, x1 = W - right;
    const x = (i) => x0 + 14 + ((x1 - x0 - 14) * i) / (n - 1);
    const y = (v) => top + ((hi - v) / (hi - lo)) * (H - top - bottom);
    p.valueGrid(ticks, y, x0, W, fmt);
    // The band: along the high end, and back along the low end.
    if (d.range) for (let run of runsOf(d.rows.map((r, i) => [x(i), known(r.ends[0]) ? y(r.ends[1]) : NaN, y(r.ends[0])]))) {
      // One row between two gaps still has a width.
      if (run.length === 1) run = [-3, 3].map((dx) => run[0].map((v, i) => (i ? v : v + dx)));
      const back = run.toReversed().map(([a, , c], i) => (i && sw.step ? `V${c}H${a}` : `L${a} ${c}`)).join('');
      S(p.grid, 'path', { class: 'range', 'data-role': 'focal', d: `${trace(run, sw.step)}${back}z` });
    }
    S(p.grid, 'line', { class: 'baseline', x1: x0, x2: W, y1: Math.round(y(lo)) + 0.5, y2: Math.round(y(lo)) + 0.5 });
    categories(p, d.rows, x, H - 9);
    d.rows.forEach((r, i) => {
      if (sw.grid === 'ticks') S(p.grid, 'line', { class: 'axis-tick', x1: x(i), x2: x(i), y1: y(lo), y2: y(lo) - 6 });
    });
    let goal, note, tie;
    if (d.target) {
      const ty = Math.round(y(d.target.value)) + 0.5;
      S(p.grid, 'line', { class: 'target', x1: x0, x2: W, y1: ty, y2: ty });
      // The label goes to the end where the data is farther from the target.
      const atLeft = Math.abs(fv[start] - d.target.value) > Math.abs(fv[end] - d.target.value);
      goal = p.label('target-label', atLeft ? x0 + 14 : W - 2, ty - 7, d.target.label, { 'text-anchor': atLeft ? 'start' : 'end' });
    }
    d.series.forEach((s, k) => {
      const role = k === focalIdx ? 'focal' : d.series.length > 1 ? 'comparison' : 'ink';
      const pts = d.rows.map((r, i) => [x(i), y(r.values[k])]);
      S(p.marks, 'path', { class: 'series-line', 'data-role': role, d: pathOf(pts, sw.step) });
      if (sw.point !== 'none') {
        const stop = pts.findLastIndex((q) => known(q[1]));
        pts.forEach(([a, b], i) => {
          // Over 20 rows the points would be a string of beads: only the end has one.
          if (!known(b) || (n > 20 && i !== stop)) return;
          const z = sw.pointSize * (i === stop ? 1.25 : 1);
          if (sw.point === 'square') S(p.marks, 'rect', { class: 'point', 'data-role': role, 'data-last': i === stop ? '' : null, x: a - z, y: b - z, width: 2 * z, height: 2 * z });
          else S(p.marks, 'circle', { class: 'point', 'data-role': role, 'data-last': i === stop ? '' : null, cx: a, cy: b, r: z });
        });
      }
    });
    // The words of a gap stand in it, on the way of the line, if they fit.
    const gaps = [];
    for (let i = start + 1; i < end; i++) {
      if (known(fv[i]) || !known(fv[i - 1])) continue;
      const j = fv.findIndex((v, k) => k > i && known(v));
      const l = p.label('gap', (x(i) + x(j - 1)) / 2, (y(fv[i - 1]) + y(fv[j])) / 2 + 4, d.rows[i].texts[focalIdx], { 'text-anchor': 'middle' });
      if (l.w > x(j) - x(i - 1) - 2 * sw.pointSize - 12) drop(l);
      else gaps.push(l);
    }
    // First value above its point; the endpoint beside or under the last one.
    const value = (i, base) => p.label('value', x(i), base, d.rows[i].texts[focalIdx], { 'text-anchor': 'middle', 'data-role': 'focal' });
    const first = value(start, y(fv[start]) - 12);
    const ex = x(end), ey = y(fv[end]);
    const near = d.target && Math.abs(y(d.target.value) - ey) < 22 ? Math.sign(ey - y(d.target.value)) || 1 : 0;
    if (sw.endpoint === 'disc') S(p.marks, 'circle', { class: 'endpoint-disc point', 'data-role': 'focal', cx: ex, cy: ey, r: sw.pointSize * 1.9 });
    const boxed = sw.endpoint === 'boxed' && S(p.front, 'rect', { class: 'endpoint-box' });
    const lab = p.label('endpoint-label', ex + (boxed ? 16 : 12), ey + 5 + near * (boxed ? 16 : 9), lastText, { 'data-role': 'focal' });
    const said = names.flatMap((t, k) => {
      const i = d.rows.findLastIndex((r) => known(r.values[k])), at = y(d.rows[i].values[k]), off = at - ey;
      // Two ends that meet: the name moves away from the focal one.
      return t ? [p.label('series-label', x(i) + 12, 5 + (Math.abs(off) < 20 ? ey + 20 * (Math.sign(off) || 1) : at), t, { 'data-role': 'comparison' })] : [];
    });
    if (boxed) for (const [k, v] of Object.entries({ x: lab.x0 - 6, y: lab.y0 - 2, width: lab.w + 12, height: lab.y1 - lab.y0 + 4 })) boxed.setAttribute(k, v.toFixed(1));
    if (d.note) {
      const i = d.rows.findIndex((r) => r.name === d.note.at);
      const w = p.measure('note', d.note.text);
      const nx = Math.min(x(i), W - w - 2);
      // The note sits above the line it explains, clear of the points right of it.
      const ny = Math.min(...d.rows.map((r, j) => (x(j) >= nx - 8 && x(j) <= nx + w + 8 ? y(r.values[focalIdx]) : Infinity))) - 40;
      note = p.label('note', nx, Math.max(16, ny), d.note.text);
      tie = S(p.front, 'line', { class: 'leader', x1: x(i), x2: x(i), y1: Math.max(16, ny) + 7, y2: y(fv[i]) - sw.pointSize - 4 });
    }
    // The other values. Unset, a line prints its two ends only.
    if (sw.values) {
      const others = d.series.flatMap((_, k) => (k === focalIdx ? [] : [d.rows.map((r, i) => [x(i), y(r.values[k])])]));
      const crossed = (b) => others.some((pts) => pts.some(([a, v], i) => i && [0, 0.25, 0.5, 0.75, 1].some((s) => { const at = b.x0 + b.w * s, t = (at - pts[i - 1][0]) / (a - pts[i - 1][0]); return t >= 0 && t <= 1 && Math.abs(pts[i - 1][1] * (1 - t) + v * t - (b.y0 + b.y1) / 2) < 10; })));
      const print = (rows) => {
        const done = [first, lab, goal, note, ...said, ...gaps].filter(Boolean), extra = [];
        for (const i of rows) {
          if (i === start || i === end || !known(fv[i])) continue;
          // Over the point, or under it where the line comes down from both sides.
          const dip = fv[i - 1] > fv[i] && fv[i + 1] > fv[i], at = [y(fv[i]) - 12, y(fv[i]) + 21];
          let got;
          for (const base of dip ? at.reverse() : at) {
            const l = value(i, base);
            if (l.y1 < y(lo) && !crossed(l) && !done.some((b) => touch(l, b, 3))) { got = l; break; }
            drop(l);
          }
          if (got) { done.push(got); extra.push(got); }
          else if (sw.values === 'all') return drop(...extra);
          if (got && d.note?.at === d.rows[i].name && got.y1 < y(fv[i])) tie.setAttribute('y2', got.y0 - 1);
        }
        return true;
      };
      if (sw.values !== 'all' || !print(fv.keys())) { sw.values = 'key'; print(keyRows(fv)); }
    }
    p.finish(H);
  }

  function drawBars(box, d, W, sw) {
    const p = new Plot(box, W, sw);
    const focalIdx = Math.max(0, d.series.findIndex((s) => s.name === d.focal));
    const pair = d.series.length > 1;
    const max = most(d.rows);
    const step = niceStep(max, 4);
    const hi = Math.ceil(max / step) * step;
    const ticks = linesFor(0, hi, step, sw.few);
    const left = Math.max(...ticks.map((t) => p.measure('tick', String(t)))) + 10;
    const H = sw.height, bottom = 30;
    const n = d.rows.length;
    const band = (W - left) / n;
    const group = band * sw.barShare;
    const gap = pair && !sw.overlap ? 2 : 0;
    const bw = pair ? (group - gap) / (2 - sw.overlap) : group;
    const bx = (i, k) => left + band * i + (band - group) / 2 + k * (bw * (1 - sw.overlap) + gap);
    const focalRow = pair ? -1 : d.rows.findIndex((r) => r.name === d.focalAt);
    const roleOf = (k, i) => (k !== focalIdx ? 'comparison' : focalRow >= 0 && i !== focalRow ? 'ink' : 'focal');
    const cIdx = 1 - focalIdx;
    // Values first: over the bar, clear of a taller bar on either side.
    const texts = d.rows.map((r, i) => p.size('value', r.texts[focalIdx], { 'data-role': roleOf(focalIdx, i) }));
    const valueSpots = (y) => d.rows.map((r, i) => {
      const { w, up, down } = texts[i];
      let cx = bx(i, focalIdx) + bw / 2, base = y(r.values[focalIdx]) - 6;
      if (pair && y(r.values[cIdx]) < base + down) {
        const lo = bx(i, cIdx) + bw + 2, hi = i < n - 1 ? bx(i + 1, 0) - 2 : W;
        if (cIdx < focalIdx && lo + w <= hi) cx = Math.max(cx, lo + w / 2);
        else base = y(r.values[cIdx]) - 6;
      }
      return { cx, base, x0: cx - w / 2, x1: cx + w / 2, y0: base - up, y1: base + down };
    });
    // Every value, or the key values if two of them would touch. Under the
    // values rule a pair keeps its room for the two names.
    const spread = valueSpots((v) => (1 - v / hi) * (H - 22 - bottom));
    const clash = spread.some((a, i) => spread.some((b, j) => j > i && touch(a, b)));
    const shown = new Set(d.rows.keys());
    if (sw.values === 'key' || clash || (pair && sw.values)) {
      shown.clear();
      for (const i of keyRows(d.rows.map((r) => r.values[focalIdx]), focalRow)) if (![...shown].some((j) => touch(spread[i], spread[j]))) shown.add(i);
    }
    /* Series labels: each stands on a leader over one bar of its series. Take
       the spot with the shortest leader that touches no bar, no value and no
       other label. If there is none, the bars move down and we look again. */
    const PAD = 5;
    const hit = touch;
    const sizes = d.series.map((s, k) => p.size('series-label', s.label ?? s.name, { 'data-role': roleOf(k) }));
    const place = (top) => {
      const y = (v) => top + ((hi - v) / hi) * (H - top - bottom);
      const values = valueSpots(y);
      if (!pair) return { y, values, labels: [] };
      const bars = d.rows.flatMap((r, i) => r.values.map((v, k) => ({ i, k, x0: bx(i, k), x1: bx(i, k) + bw, y0: y(v), y1: y(0) })));
      const spots = (k) => {
        const { w, up, down } = sizes[k], out = [];
        for (let i = 0; i < n; i++) for (const at of [0.5, 0.3, 0.7]) {
          const tie = bx(i, k) + bw * at;
          const end = k === focalIdx && shown.has(i) ? values[i].y0 - 2 : y(d.rows[i].values[k]) - 3;
          for (const from of [tie - 4, tie - w + 4, tie - w / 2, W - w - 1]) {
            const x = Math.max(left + PAD, Math.min(from, W - w - 1));
            if (tie < x + 2 || tie > x + w - 2) continue;
            for (let base = up + 1; base + down + 11 <= end; base += 3) {
              const box = { x0: x - 2 * PAD, x1: x + w + 2 * PAD, y0: base - up - 3, y1: base + down + 3 };
              const line = { x0: tie - PAD, x1: tie + PAD, y0: box.y1, y1: end };
              if (values.some((v, j) => shown.has(j) && (hit(box, v) || ((j !== i || k !== focalIdx) && hit(line, v))))) continue;
              if (bars.some((q) => hit(box, q) || ((q.i !== i || q.k !== k) && hit({ ...line, x0: tie - 1, x1: tie + 1 }, q)))) continue;
              out.push({ k, x, base, tie, box, line, y1: base + down + 1, y2: end, cost: end - box.y1 + (n - 1 - i) * 7 + (at === 0.5 ? 0 : 2) + (sw.values && k === focalIdx && shown.has(i) ? 40 : 0) });
            }
          }
        }
        return out.sort((a, b) => a.cost - b.cost);
      };
      const F = spots(focalIdx), C = spots(cIdx);
      let best = null;
      for (const f of F) {
        if (best && f.cost + C[0].cost >= best.cost) break;
        const c = C.find((q) => !hit(f.box, q.box) && !hit(f.box, q.line) && !hit(f.line, q.box) && !hit(f.line, q.line));
        if (c && (!best || f.cost + c.cost < best.cost)) best = { cost: f.cost + c.cost, labels: [c, f] };
      }
      return { y, values, labels: best?.labels };
    };
    let top = 22, l = place(top);
    while (!l.labels && top < H * 0.45) l = place((top += 6));
    const { y, values } = l;
    p.valueGrid(ticks, y, left, W, String);
    d.rows.forEach((r, i) => {
      r.values.forEach((v, k) => S(p.marks, 'path', { class: 'bar', 'data-role': roleOf(k, i), d: barPath(bx(i, k), y(v || 0), bw, y(0) - y(v || 0), sw.radius, 'top') }));
      // The part of the column that the two bars share. A direction gives it a fill.
      if (pair && sw.overlap) S(p.marks, 'path', { class: 'bar', 'data-role': 'both', d: barPath(bx(i, 1), y(Math.min(...r.values)), bw * sw.overlap, y(0) - y(Math.min(...r.values)), 0, 'top') });
      const label = p.label('value', values[i].cx, values[i].base, r.texts[focalIdx], { 'text-anchor': 'middle', 'data-role': roleOf(focalIdx, i) });
      if (!shown.has(i)) thin(label);
    });
    categories(p, d.rows, (i) => left + band * (i + 0.5), H - 9);
    S(p.front, 'line', { class: 'baseline', x1: left, x2: W, y1: Math.round(y(0)) + 0.5, y2: Math.round(y(0)) + 0.5 });
    for (const s of l.labels ?? []) {
      S(p.front, 'line', { class: 'leader', 'data-role': roleOf(s.k), x1: s.tie, x2: s.tie, y1: s.y1, y2: s.y2 });
      p.label('series-label', s.x, s.base, d.series[s.k].label ?? d.series[s.k].name, { 'data-role': roleOf(s.k) });
    }
    p.finish(H);
  }

  function drawHBars(box, d, W, sw) {
    const p = new Plot(box, W, sw);
    const roleOf = (r) => (r.name === d.focal ? 'focal' : 'ink');
    const textOf = (r) => (r.name === d.focal && d.unit ? `${r.texts[0]} ${d.unit}` : r.texts[0]);
    const labelW = Math.max(...d.rows.map((r) => p.measure('bar-label', r.name, { 'data-role': roleOf(r) })));
    const valueW = Math.max(...d.rows.map((r) => p.measure('value', textOf(r), { 'data-role': roleOf(r) }))) + 10;
    const stacked = labelW > W * 0.45;
    const x0 = stacked ? 0 : Math.ceil(labelW) + 12;
    const max = most(d.rows);
    const full = W - x0 - valueW;
    const barH = sw.barSize;
    const rowH = stacked ? barH + 36 : sw.rowSize || Math.max(barH + 16, 38);
    const H = rowH * d.rows.length + (stacked ? -6 : 4);
    d.rows.forEach((r, i) => {
      const role = roleOf(r);
      const by = stacked ? rowH * i + 22 : rowH * i + (rowH - barH) / 2 + 2;
      const w = Math.max(1.5, (r.values[0] / max) * full);
      S(p.marks, 'path', { class: 'bar', 'data-role': role, d: barPath(x0, by, w, barH, sw.radius, 'right') });
      p.label('bar-label', 0, stacked ? by - 7 : by + barH / 2 + 5, r.name, { 'data-role': role });
      p.label('value', x0 + w + 8, by + barH / 2 + 5, textOf(r), { 'data-role': role });
    });
    // The axis is one line, or a piece at each bar when labels stand on it.
    for (const [y1, y2] of stacked ? d.rows.map((_, i) => [rowH * i + 19, rowH * i + 25 + barH]) : [[2, H]]) {
      S(p.front, 'line', { class: 'baseline', x1: x0 + 0.5, x2: x0 + 0.5, y1, y2 });
    }
    p.finish(H);
  }

  /** Small multiples: one panel for each series, all on one scale from zero. */
  function drawPanels(box, d, W, sw) {
    const n = d.series.length, m = d.rows.length, gap = 20, unit = d.unit ? ` ${d.unit}` : '';
    const max = most(d.rows);
    const step = niceStep(max, 4), hi = Math.ceil(max / step) * step;
    const cols = Math.min(n, Math.max(2, Math.floor((W + gap) / (150 + gap))));
    const w = Math.floor((W - gap * (cols - 1)) / cols), H = sw.panel, z = sw.pointSize * 1.25;
    const panels = h('div', 'panels'), scale = h('p', 'chart-scale', `Each panel: ${d.rows[0].name} to ${d.rows.at(-1).name}, `);
    // The value scale stays in one piece.
    scale.append(h('span', '', `0 to ${hi}${unit}`));
    panels.style.setProperty('--panels', cols);
    box.replaceChildren(panels, scale);
    // Assistive technology reads the table.
    for (const el of box.children) el.ariaHidden = true;
    d.series.forEach((s, k) => {
      const role = s.name === d.focal ? 'focal' : 'ink', last = d.rows.findLastIndex((r) => known(r.values[k]));
      const panel = h('div', 'panel'), head = h('p', 'panel-head'), plot = h('div');
      panel.dataset.role = role;
      head.append(h('span', 'panel-name', s.name), h('b', 'panel-value', d.rows[last].texts[k] + (role === 'focal' ? unit : '')));
      panel.append(head, plot);
      panels.append(panel);
      const p = new Plot(plot, w, { ...sw, ground: 'none' });
      const x = (i) => 1 + ((w - z - 2) * i) / (m - 1), y = (v) => z + 1 + (1 - v / hi) * (H - z - 2);
      const pts = d.rows.map((r, i) => [x(i), y(r.values[k])]);
      S(p.grid, 'line', { class: 'baseline', x1: 0, x2: w, y1: H - 0.5, y2: H - 0.5 });
      // The tint of a range, from the line down to zero.
      for (const run of runsOf(pts)) S(p.grid, 'path', { class: 'range', 'data-role': role, d: `${trace(run, sw.step)}V${y(0)}H${run[0][0]}z` });
      S(p.marks, 'path', { class: 'series-line', 'data-role': role, d: pathOf(pts, sw.step) });
      if (sw.point !== 'none') S(p.marks, 'circle', { class: 'point', 'data-role': role, 'data-last': '', cx: x(last), cy: pts[last][1], r: z });
      // The places of the categories, for Scrub.
      d.rows.forEach((r, i) => { S(p.text, 'text', { class: 'tick', 'data-axis': 'category', 'data-thin': '', x: x(i), y: H }, r.name); });
      p.finish(H);
    });
    // A free place in the last row takes the scale line.
    if (n % cols) panels.append(scale);
  }

  /** Unit plot: a square for each item, as large as the height lets it be. A
      list that is too long scrolls. */
  function drawUnits(box, d, W, sw) {
    const { units } = box.parentNode, { items, states, last } = units;
    let pitch = 12, rows, flow, from;
    do flow = (rows = Math.ceil((last + 1) / Math.floor(W / --pitch))) * pitch - 1 > sw.units; while (flow && pitch > 7);
    if (flow) {
      rows = Math.floor((sw.units + 1) / pitch);
      box.innerHTML = '<div class="unit-view" tabindex="-1"></div><div class="unit-row"><button class="btn">Older</button><span></span><span></span><button class="btn">Newer</button></div>';
    }
    const end = Math.floor(last / rows), low = rows * pitch, view = flow ? box.firstChild : box, p = new Plot(view, flow ? (end + 1) * pitch + 4 : W, { ...sw, ground: 'none' });
    // An edge of 1 px. CSS fills the square or leaves it hollow.
    const square = (i, at = 0.5, side = pitch - 2) => `M${Math.floor(i / rows) * pitch + at} ${(i % rows) * pitch + at}h${side}v${side}h${-side}z`;
    const draw = (to, state, d) => S(to, 'path', { class: 'unit unit-mark', 'data-state': state, d });
    for (const { state } of states) draw(p.marks, state, items.map((it, i) => (it.state === state ? square(i) : '')).join(''));
    units.rows = rows;
    units.keep = null;
    /** The item at a point of the window, or the nearest one. */
    units.at = (cx, cy) => {
      const r = rect(p.svg), v = rect(view), x = (Math.max(v.left, Math.min(cx, v.right - 1)) - r.left) / pitch, y = (cy - r.top) / pitch;
      const hold = (v, top) => Math.max(0, Math.min(top, Math.floor(v))), i = hold(x, end) * rows + hold(y, rows - 1);
      return i <= last ? i : end && x - end < y - 1 - (last % rows) ? i - rows : last;
    };
    units.paint = () => {
      const { now, only = false, held, near } = units;
      states.forEach(({ state, button }, k) => {
        button.setAttribute('aria-pressed', state === only);
        p.marks.children[k].toggleAttribute('data-off', only && state !== only);
      });
      p.marks.toggleAttribute('data-thread', held && near.length > 0);
      p.front.replaceChildren();
      if (now < 0) return;
      const all = [now, ...near], put = (n, d) => S(p.front, 'path', { class: `unit-${n}`, pathLength: 1, d });
      // Rings cover its ends.
      const mid = (i) => [i / rows | 0, i % rows].map((v) => v * pitch + (pitch >> 1) - 0.5);
      for (const i of near) put('line', `M${mid(now)}L${mid(i)}`);
      put('now', square(now, -4, pitch + 7));
      put('ring', (held ? all : near).map((i) => square(i, -1.5, pitch + 2)).join(''));
      for (const i of all) draw(p.front, items[i].state, square(i));
    };
    units.paint();
    if (!flow) {
      for (const [i, x, anchor] of [[0, 0], [last, (end + 1) * pitch - 1, 'end']]) S(p.text, 'text', { class: 'unit-end', x, y: low + 15, 'text-anchor': anchor }, items[i].key);
      p.svg.style = `width: ${W}px; max-width: 100%; height: auto`;
      return p.finish(low + 20);
    }
    // cols show whole. The ring has 5 px at an end.
    const cols = Math.floor((W - 4) / pitch), wide = cols * pitch + 4, room = p.W + 5 - wide, [older, first, final, newer] = box.lastChild.children;
    const go = (left, behavior = 'instant') => view.scrollTo({ left, behavior }), turn = (by) => () => go((from + by) * pitch + 5, 'auto');
    older.onclick = turn(1 - cols);
    newer.onclick = turn(cols - 1);
    view.onscroll = () => {
      const x = view.scrollLeft, to = Math.floor((x + 1) / pitch) + cols;
      from = Math.max(0, Math.ceil((x - 6) / pitch));
      first.textContent = items[from * rows].key;
      final.textContent = items[Math.min(last, to * rows - 1)].key;
      older.disabled = !from;
      newer.disabled = to > end;
      units.toEnd = room - x;
    };
    units.keep = (i, how) => { const x = Math.floor(i / rows) * pitch; go(Math.max(x + pitch + 9 - wide, Math.min(x, view.scrollLeft)), how); };
    p.finish(low - 1);
    view.style.width = `${wide}px`;
    go(room - (units.toEnd ?? 0));
    view.onscroll();
  }
  /** Its key is from the table, its answer from the list. */
  function initUnits(box, table) {
    const items = $$('li', document.getElementById(table.dataset.list)).map((li) => ({ li, state: li.dataset.state, key: $('a', li).textContent, links: new Set() }));
    // Links go both ways.
    const place = new Map(items.map((it, i) => [it.key, i]));
    items.forEach(({ li, links }, i) => li.dataset.links?.split(' ').forEach((name) => { const to = place.get(name) ?? i; if (to !== i) links.add(to) && items[to].links.add(i); }));
    const key = h('div', 'unit-key'), answer = h('div', 'unit-answer'), hint = h('p', '', table.dataset.hint), clear = h('button', 'unit-clear');
    clear.ariaLabel = 'Clear the selection';
    const marked = (tag, state, ...parts) => { const el = h(tag, 'unit-mark'); el.dataset.state = state; el.append(...parts); return el; };
    const states = $$('tbody tr', table).map((tr) => {
      const { state } = tr.dataset, [name, count] = [...tr.cells].map((c) => c.textContent), button = marked('button', state, h('b', '', count), h('span', '', name));
      button.onclick = () => { units.only = units.only !== state && state; units.paint(); };
      key.append(button);
      return { state, name, button };
    });
    const units = box.units = {
      items, states, last: items.length - 1, now: -1, held: false, near: [],
      /** Shows an item, or the hint for -1. It returns the words to say. */
      show(i, held = false) {
        const links = [...items[i]?.links ?? []], n = links.length, near = links.sort((a, b) => Math.abs(a - i) - Math.abs(b - i)).slice(0, 12);
        Object.assign(units, { now: i, held, near }).paint();
        if (i < 0) return answer.replaceChildren(hint);
        const { li, state, key: id } = items[i], { name } = states.find((s) => s.state === state), title = $('span', li)?.textContent ?? '';
        const count = `${n || 'No'} linked issue${n > 1 ? 's' : ''}`, row = h('p', 'unit-links', n ? '' : `${count}.`), self = marked('span', state);
        if (n) row.append(...[i, ...near].sort((a, b) => a - b).map((k) => {
          const { li, state, key } = items[k];
          return k === i ? self : Object.assign(marked('button', state, key), { value: k, ariaLabel: `${key}, ${$('b', li).textContent}` });
        }));
        const open = Object.assign($('a', li).cloneNode(), { className: 'btn', textContent: `Open ${id}` }), days = $$('small', li).map((el) => el.textContent);
        answer.replaceChildren(marked('p', state, h('b', '', name), h('code', '', id), n > 12 ? `12 of ${n} linked` : ''), h('p', 'unit-title', title), h('p', '', days.join('\n')), open, row, held ? clear : '');
        requestAnimationFrame(() => { row.scrollLeft = self.offsetLeft - row.clientWidth / 2; });
        return [name, id, ...days, count, title].join(' · ');
      },
    };
    answer.append(hint);
    box.prepend(key);
    $('.chart-plot', box).after(answer);
  }

  const DRAW = { line: drawLine, bars: drawBars, paired: drawBars, hbars: drawHBars, multiples: drawPanels, units: drawUnits };

  const redraws = [];
  function initChart(table) {
    const data = readTable(table);
    const box = h('div', 'chart');
    box.dataset.type = data.type;
    table.before(box);
    const plot = h('div', 'chart-plot');
    const keep = h('div', 'chart-table vh');
    box.append(plot, keep);
    keep.append(table);
    if (data.type === 'units') initUnits(box, table);
    let last = 0;
    const draw = () => {
      const width = Math.floor(box.clientWidth);
      if (!width) return;
      last = width;
      DRAW[data.type](plot, data, width, chartSwitches(box));
      // The motion layer binds to the new marks.
      box.dispatchEvent(new CustomEvent('pieces:draw', { bubbles: true }));
    };
    new ResizeObserver(() => Math.floor(box.clientWidth) !== last && draw()).observe(box);
    // The story piece sizes its charts from the window, then draws them again.
    box.redraw = draw;
    draw();
    // A second draw only if the first one measured a stand-in font.
    if (document.fonts.status !== 'loaded') redraws.push(draw);
  }

  /** A table with bars: each number of a data-bar column gets a bar beside it,
      in proportion to the largest number of the column. The number stays text. */
  function initBars(table) {
    const heads = $$('thead th', table), body = table.tBodies[0], rows = [...body.rows];
    const text = (tr, k) => tr.cells[k].textContent.trim(), number = (tr, k) => parseFloat(text(tr, k));
    heads.forEach((th, k) => {
      if (!('bar' in th.dataset)) return;
      const max = Math.max(...rows.map((tr) => number(tr, k)).filter(known)), wide = Math.max(...rows.map((tr) => text(tr, k).length));
      for (const tr of rows) {
        const cell = h('span', 'cell'), track = h('span', 'cell-track'), bar = h('i', 'cell-bar');
        cell.style.setProperty('--n', wide);
        bar.style.setProperty('--v', (number(tr, k) || 0) / max);
        track.append(bar);
        cell.append(h('span', 'cell-num', text(tr, k)), track);
        tr.cells[k].replaceChildren(cell);
      }
    });
    if (!('sort' in table.dataset)) return;
    const voice = h('p', 'vh');
    voice.setAttribute('aria-live', 'polite');
    table.after(voice);
    heads.forEach((th, k) => {
      const name = th.textContent.trim(), numeric = rows.some((tr) => known(number(tr, k)));
      const button = h('button', 'sort');
      button.append(h('span', '', name));
      th.replaceChildren(button);
      button.addEventListener('click', () => {
        // The first press: the largest number first, or A to Z.
        const was = th.getAttribute('aria-sort'), up = was ? was !== 'ascending' : !numeric, turn = up ? 1 : -1;
        const by = numeric
          ? (a, b) => (known(number(b, k)) - known(number(a, k))) || turn * (number(a, k) - number(b, k)) || 0
          : (a, b) => turn * text(a, k).localeCompare(text(b, k));
        // The motion layer reads where the rows are, then slides them.
        table.dispatchEvent(new CustomEvent('pieces:sort', { bubbles: true }));
        body.append(...rows.toSorted(by));
        for (const el of heads) el.removeAttribute('aria-sort');
        th.setAttribute('aria-sort', up ? 'ascending' : 'descending');
        voice.textContent = `Sorted by ${name}, ${numeric ? `${up ? 'small' : 'larg'}est first` : up ? 'A to Z' : 'Z to A'}.`;
      });
    });
  }

  /** Keeps data-scroll on a sideways scroller, and draws a cue at each edge
      that has more content. The cues live at the end of the body, so no
      sibling or last-child rule of a direction sees them. */
  const scrollers = new Map();
  const CUE_OF = { tabs: 'tabs', code: 'code', 'table-wrap': 'table' };
  function initScroll(el) {
    const cues = ['start', 'end'].map((edge) => {
      const cue = h('span', 'scroll-cue');
      Object.assign(cue.dataset, { edge, for: Object.entries(CUE_OF).find(([cls]) => el.classList.contains(cls))[1] });
      cue.ariaHidden = true;
      cue.hidden = true;
      document.body.append(cue);
      return cue;
    });
    const sync = () => {
      // Content in a closed details keeps its size but is not on the page.
      const max = el.checkVisibility() ? el.scrollWidth - el.clientWidth : 0;
      const at = Math.abs(el.scrollLeft);
      const state = max < 2 ? 'none' : at < 2 ? 'start' : at > max - 2 ? 'end' : 'middle';
      if (el.dataset.scroll !== state) el.dataset.scroll = state;
      const more = { start: state === 'middle' || state === 'end', end: state === 'middle' || state === 'start' };
      for (const cue of cues) cue.hidden = !more[cue.dataset.edge];
    };
    const place = () => {
      sync();
      if (el.dataset.scroll === 'none') return;
      const r = rect(el), cs = getComputedStyle(el);
      // The ground and ink that the content under the cue has.
      let g = el, ground = 'rgba(0, 0, 0, 0)';
      for (; g && /^(transparent|rgba\(.*, 0\))$/.test(ground); g = g.parentElement) ground = getComputedStyle(g).backgroundColor;
      // The padding box, less a scrollbar, in fractions of a pixel.
      const px = (side) => parseFloat(cs[`border${side}Width`]);
      const w = r.width - px('Left') - px('Right') - (el.offsetWidth - el.clientWidth - Math.round(px('Left')) - Math.round(px('Right')));
      const tall = r.height - px('Top') - px('Bottom') - (el.offsetHeight - el.clientHeight - Math.round(px('Top')) - Math.round(px('Bottom')));
      let x = r.left + scrollX + px('Left'), y = r.top + scrollY + px('Top');
      // A block that rises or slides is measured where it will stand.
      for (let e = el; e; e = e.parentElement) {
        const { transform } = getComputedStyle(e);
        if (transform !== 'none') { const m = new DOMMatrix(transform); x -= m.m41; y -= m.m42; }
      }
      for (const cue of cues) {
        const end = cue.dataset.edge === 'end';
        const [a, b] = end ? [cs.borderTopRightRadius, cs.borderBottomRightRadius] : [cs.borderTopLeftRadius, cs.borderBottomLeftRadius];
        for (const [k, v] of Object.entries({
          '--cue-x': `${x + (end ? w : 0)}px`, '--cue-y': `${y}px`, '--cue-h': `${tall}px`,
          '--cue-auto-ground': ground, '--cue-auto-ink': cs.color,
          '--cue-radius': end ? `0 ${a} ${b} 0` : `${a} 0 0 ${b}`,
        })) cue.style.setProperty(k, v);
      }
    };
    el.addEventListener('scroll', sync, { passive: true });
    place.cues = cues;
    scrollers.set(el, place);
    const watch = new ResizeObserver(place);
    watch.observe(el);
    for (const child of el.children) watch.observe(child);
    place();
  }
  const placeCues = () => scrollers.forEach((place) => place());

  function initGauge(el) {
    const { value, target, max } = el.dataset;
    const word = h('span', 'gauge-word', el.textContent);
    const scale = h('span', 'gauge-scale');
    const fill = h('i', 'gauge-fill'), mark = h('i', 'gauge-target');
    fill.style.setProperty('--v', value / max);
    mark.style.setProperty('--t', target / max);
    scale.append(fill, mark);
    scale.ariaHidden = true;
    el.replaceChildren(scale, word);
  }

  function initSpark(el) {
    const pts = el.dataset.points.trim().split(/\s+/).map(Number);
    const draw = () => {
      const W = el.clientWidth, H = 28;
      if (!W) return;
      const lo = Math.min(...pts), hi = Math.max(...pts);
      const xy = pts.map((v, i) => [3 + ((W - 6) * i) / (pts.length - 1), 3 + ((hi - v) / (hi - lo)) * (H - 6)]);
      el.replaceChildren();
      const svg = S(el, 'svg', { width: W, height: H, viewBox: `0 0 ${W} ${H}`, 'aria-hidden': 'true' });
      S(svg, 'path', { class: 'spark-line', d: 'M' + xy.map((q) => q.map((n) => n.toFixed(1)).join(' ')).join('L') });
      S(svg, 'rect', { class: 'spark-end', x: xy.at(-1)[0] - 3, y: xy.at(-1)[1] - 3, width: 6, height: 6 });
    };
    new ResizeObserver(draw).observe(el);
    draw();
  }

  function initMeter(el) {
    const value = +el.dataset.value, max = +el.dataset.max;
    const cells = max <= 40;
    const box = h('div', cells ? 'meter-cells' : 'meter-bar');
    box.ariaHidden = true;
    if (cells) {
      box.style.setProperty('--cells', max);
      for (let i = 0; i < max; i++) {
        const cell = h('i');
        if (i < value) cell.dataset.on = '';
        box.append(cell);
      }
    } else {
      box.style.setProperty('--v', value / max);
      box.append(h('i'));
    }
    el.append(box);
  }

  function initCode(pre) {
    const code = $('code', pre);
    const box = h('div', 'code-box');
    pre.before(box);
    if (pre.dataset.title) box.append(h('p', 'code-title', pre.dataset.title));
    box.append(pre);
    if (pre.dataset.title) pre.setAttribute('aria-label', pre.dataset.title);
    setLines(code, code.textContent);
  }
  function setLines(code, text) {
    code.replaceChildren(...text.split('\n').flatMap((line, i) => (i ? ['\n'] : []).concat(h('span', 'code-line', line))));
    // The newline between two block spans would add an empty row.
    code.childNodes.forEach((n) => n.nodeType === 3 && n.remove());
  }

  /* ==== 3. Controls =================================================== */

  function initTabs(board) {
    const tabs = $$('[role="tab"]', board);
    const readout = $('.readout', board);
    const filter = { project: '', text: '', needs: false };
    const panelOf = (tab) => document.getElementById(tab.getAttribute('aria-controls'));
    const current = () => tabs.find((t) => t.getAttribute('aria-selected') === 'true');

    function apply() {
      const panel = panelOf(current());
      const rows = $$('.row', panel);
      for (const p of tabs.map(panelOf)) put(p, 'load', $('.why', p) && !$('.row', p) && 'empty');
      const text = filter.text.trim().toLowerCase();
      let shown = 0;
      for (const row of rows) {
        const hay = `${row.dataset.id} ${$('.row-title', row).textContent}`.toLowerCase();
        const ok = (!filter.project || row.dataset.project === filter.project) && (!text || hay.includes(text)) && (!filter.needs || row.dataset.needs === 'you');
        row.hidden = !ok;
        shown += ok;
      }
      $('.empty', panel).hidden = shown > 0 || !rows.length;
      const { name, total } = panel.dataset;
      const filtered = filter.project || text || filter.needs;
      readout.textContent = !rows.length ? `${name}: 0 items.` : filtered ? `${name}: ${shown} of ${rows.length} rows match the filter.` : `${name}: ${rows.length} of ${total} shown.`;
    }
    function select(tab, focus) {
      for (const t of tabs) {
        const on = t === tab;
        t.setAttribute('aria-selected', on);
        t.tabIndex = on ? 0 : -1;
        panelOf(t).hidden = !on;
      }
      if (focus) tab.focus();
      // Bring the tab into its own row without moving the page.
      const list = tab.parentElement;
      list.scrollLeft = tab.offsetLeft - list.offsetLeft - 32;
      apply();
    }
    tabs.forEach((tab, i) => {
      tab.addEventListener('click', () => select(tab));
      tab.addEventListener('keydown', (e) => {
        const to = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
        if (to == null) return;
        e.preventDefault();
        e.stopPropagation();
        select(tabs.at(to % tabs.length), true);
      });
    });
    // Number keys pick a tab while focus is in the board and not in a field.
    board.addEventListener('keydown', (e) => {
      if (e.target.matches('input, select, textarea') || e.ctrlKey || e.metaKey || e.altKey) return;
      const tab = /^[1-9]$/.test(e.key) && tabs[e.key - 1];
      if (tab) { e.stopPropagation(); select(tab, true); }
    });
    const text = $('[data-filter-text]', board), needs = $('[data-filter-needs]', board), keys = $$('[data-filter-project]', board);
    const project = (name) => {
      keys.forEach((o) => o.setAttribute('aria-pressed', o.dataset.filterProject === name));
      filter.project = name;
      apply();
    };
    keys.forEach((b) => b.addEventListener('click', () => project(b.dataset.filterProject)));
    text?.addEventListener('input', (e) => { filter.text = e.target.value; apply(); });
    needs?.addEventListener('change', (e) => { filter.needs = e.target.checked; apply(); });
    for (const el of $$('.empty', board)) {
      const button = h('button', 'btn', 'Clear filter');
      button.onclick = () => {
        if (text) text.value = filter.text = '';
        if (needs) needs.checked = filter.needs = false;
        project('');
        panelOf(current()).focus({ preventScroll: true });
      };
      el.replaceChildren(...el.textContent.split(/(Clear the filter)/).map((part, i) => (i === 1 ? button : part)));
    }
    board.refresh = apply;
    // A page can leave every panel open: then no script shows them all.
    for (const t of tabs) panelOf(t).hidden = t !== current();
    apply();
  }

  /* ==== 4. Live blocks ================================================ */

  /** The page's own clock: it starts at data-clock, so a new action follows
      the actions the page was written with. */
  const clock = (frame) => {
    if (!frame.dataset.clock) return hhmm;
    const [hours, minutes] = frame.dataset.clock.split(':').map(Number);
    const offset = Date.UTC(2026, 11, 22, hours, minutes) - Date.now();
    return (at) => hhmm(+at + offset);
  };
  const hhmm = (at) => new Date(+at).toISOString().slice(11, 16);
  const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

  function who({ id, name, kind, role, activity }) {
    const el = h('li', 'who');
    Object.assign(el.dataset, { who: id, kind, role });
    put(el, 'activity', activity);
    const mark = h('span', 'who-mark', name[0]);
    mark.ariaHidden = true;
    el.append(mark, h('span', 'who-name', name), h('span', 'who-note', activity || role));
    return el;
  }

  function initPresence(frame, host) {
    const list = $('.presence', frame);
    const fold = h('button', 'btn presence-fold');
    fold.setAttribute('aria-expanded', 'false');
    fold.addEventListener('click', () => {
      const open = list.toggleAttribute('data-open');
      fold.setAttribute('aria-expanded', open);
      label();
    });
    const label = () => { fold.textContent = list.hasAttribute('data-open') ? 'Fold' : `${list.children.length} here`; };
    list.after(fold);
    host.presence.subscribe((people) => {
      // A person who stays keeps the same element, so only a newcomer is new.
      const here = new Map([...list.children].map((li) => [li.dataset.who, li]));
      people.forEach((person, i) => {
        const li = here.get(person.id) ?? who(person);
        const { activity, role } = person, note = $('.who-note', li), text = activity || role;
        put(li, 'activity', activity);
        if (note && note.textContent !== text) note.textContent = text;
        if (list.children[i] !== li) list.insertBefore(li, list.children[i] ?? null);
      });
      while (list.children.length > people.length) list.lastElementChild.remove();
      label();
    });
  }

  /** The live sections whose Sync line stands at the top edge now. */
  const pinned = new Set();
  function initSync(frame, host) {
    const word = $('.sync-word', frame), detail = $('.sync-detail', frame);
    let rev = 128, acked = 0, hold = 0;
    const render = () => {
      const open = host.actions.list.filter((a) => a.status === 'sent' || a.wait === 'connection');
      const done = host.actions.list.filter((a) => a.status === 'acked').length;
      rev += done - acked;
      acked = done;
      const { value, since } = host.connection, offline = value === 'offline';
      // Back from offline, the line says so at the top edge for 2 s after its last news.
      if ((frame.dataset.sync === 'offline' && !offline) || hold) { clearTimeout(hold); hold = offline ? 0 : setTimeout(() => { hold = 0; pin(); }, 2000); }
      frame.dataset.sync = offline ? 'offline' : open.length ? 'syncing' : 'live';
      [word.textContent, detail.textContent] = offline
        ? ['Offline', `${since ? `since ${hhmm(since)}, ` : ''}${open.length ? `${plural(open.length, 'change')} wait${open.length === 1 ? 's' : ''}` : 'nothing waits'}`]
        : host.tier === 'local' ? ['This page only', '']
        : open.length ? ['Sending', plural(open.length, 'change')] : ['Live', `rev ${rev}`];
      pin();
    };
    // Offline, the line stays at the top edge while its section is in view.
    // The root says that a line is pinned: its scroll padding keeps a control clear of it.
    const pin = () => {
      const on = !!(frame.dataset.sync === 'offline' || hold) && rect($('.live-head', frame)).top < 0 && rect(frame).bottom > 40;
      frame.toggleAttribute('data-pin', on);
      if (on) pinned.add(frame);
      else pinned.delete(frame);
      root.toggleAttribute('data-pinned', pinned.size > 0);
    };
    addEventListener('scroll', pin, { passive: true });
    host.connection.subscribe(render);
    host.actions.subscribe(render);
    render();
  }

  const STATUS_WORDS = { sent: 'sent', acked: 'acknowledged', failed: 'failed' };

  function initLog(frame, host) {
    const list = $('.actlog', frame);
    const payload = $('.payload code', frame);
    const time = clock(frame);
    const rows = new Map();
    const past = { 'decision.choose': 'Chooses', 'decision.ask': 'Asks Bosun to', 'work.approve': 'Approves', 'work.hold': 'Holds' };
    host.actions.subscribe((a) => {
      let row = rows.get(a.id);
      if (a.status === 'undone') {
        row?.remove();
        return;
      }
      if (!row) {
        row = h('li');
        const by = who(a.actor);
        const span = h('span', 'who');
        span.dataset.kind = a.actor.kind;
        span.append(...[...by.children].slice(0, 2));
        const words = `${past[a.type] ?? a.type} ${a.words.replace(/^\w+ /, '')}`;
        row.append(span, h('code', 'act-type', a.type), h('span', 'act-words', words[0].toUpperCase() + words.slice(1)), h('span', 'act-status'), h('time', '', time(a.at)));
        rows.set(a.id, row);
        list.append(row);
        while (list.children.length > 5) list.firstElementChild.remove();
        setLines(payload, JSON.stringify({ type: a.type, payload: a.payload, actor: a.actor.id }));
      }
      row.dataset.status = a.status;
      put(row, 'wait', a.wait);
      $('.act-status', row).textContent = a.wait === 'connection' ? 'waits for connection' : a.wait === 'undo' ? 'pending, you can undo' : STATUS_WORDS[a.status];
      if (a.reply && !$('.act-reply', row)) row.append(h('p', 'act-reply', `Bosun: ${a.reply}`));
    });
  }

  /** The buttons that send give way to one line that says what goes to whom,
      with Undo, then report what happened. */
  function initDispatch(frame, host) {
    const readout = $('.readout', frame);
    frame.addEventListener('click', (e) => {
      const btn = e.target.closest('button[data-act]');
      if (!btn) return;
      const { act, option, item, say } = btn.dataset;
      if (act === 'view.open') {
        if (readout) readout.textContent = `${say} opens on GitHub in the live tool.`;
        return;
      }
      const slot = btn.closest('.actions');
      slot.parentElement.querySelector('.dispatch')?.remove();
      const payload = act === 'decision.choose' ? { decision: 'snapshot-store', option } : act === 'decision.ask' ? { decision: 'snapshot-store' } : { item };
      showDispatch(slot, host.dispatch({ type: act, payload, words: say }), say, btn);
    });

    function showDispatch(slot, action, say, from) {
      const el = h('div', 'dispatch');
      el.setAttribute('role', 'status');
      el.style.setProperty('--undo', `${UNDO_MS}ms`);
      const what = h('p', 'dispatch-what');
      what.append(h('b', '', 'Send to Bosun:'), ` ${say}`);
      const undo = h('button', 'btn', 'Undo');
      const when = h('p', 'dispatch-when');
      when.ariaHidden = true;
      const bar = h('span', 'dispatch-progress');
      const fill = h('i');
      bar.append(fill);
      const count = h('span', 'dispatch-count');
      when.append(count, bar);
      el.append(what, undo, when);
      slot.before(el);
      slot.hidden = true;
      undo.focus({ preventScroll: true });

      let left = UNDO_MS / 1000;
      const tick = () => {
        count.textContent = `sends in ${left} s`;
        fill.style.setProperty('--p', left / (UNDO_MS / 1000));
        left -= 1;
      };
      tick();
      const timer = setInterval(() => left > 0 && tick(), 1000);
      const close = () => {
        el.remove();
        slot.hidden = false;
      };
      undo.addEventListener('click', () => {
        if (!host.undo(action.id)) return;
        clearInterval(timer);
        off();
        close();
        from.focus({ preventScroll: true });
        if (readout) readout.textContent = 'Undone. Nothing was sent.';
      });
      const off = host.actions.subscribe((a) => {
        if (a.id !== action.id || a.wait === 'undo' || a.status === 'undone') return;
        clearInterval(timer);
        undo.remove();
        when.remove();
        el.dataset.status = a.status;
        put(el, 'wait', a.wait);
        const [head, rest] =
          a.wait === 'connection' ? ['Waits for the connection:', say]
          : a.status === 'sent' ? ['Sent to Bosun:', say]
          : a.reply ? ['Bosun:', a.reply] : ['Done:', say];
        what.replaceChildren(h('b', '', head), ` ${rest}`);
        if (a.status !== 'acked') return;
        off();
        if (readout) readout.textContent = a.reply ?? 'Done.';
        if (action.type === 'decision.ask' || slot.closest('.row')) {
          setTimeout(close, action.type === 'decision.ask' ? 6000 : 2500);
        }
      });
    }
  }

  function initDecision(frame, host) {
    const bar = $('.actionbar', frame);
    if (!bar) return;
    host.state.subscribe('decision.choice', (option) => {
      const state = $('[data-bind="decision-state"]');
      state.textContent = `Decided: ${option}`;
      state.dataset.state = 'shipped';
      for (const o of $$('.option', frame)) {
        $('.votes [data-who="you"]', o)?.remove();
        delete o.dataset.chosen;
        if (o.dataset.option !== option) continue;
        o.dataset.chosen = '';
        const me = who(host.identity);
        me.lastElementChild.remove();
        $('.votes', o).prepend(me);
      }
      const first = $('[data-bind="after-choice"] > li');
      first.dataset.state = 'now';
      $('.step-state', first).textContent = 'now';
      bar.dataset.done = option;
    });
  }

  function initWork(frame, host) {
    for (const row of $$('.row[data-id]', frame)) {
      host.state.subscribe(`work.${row.dataset.id}`, (value) => {
        const state = $('.state', row);
        state.dataset.state = value === 'approved' ? 'queued' : 'blocked';
        state.textContent = value === 'approved' ? 'queued to merge' : 'on hold';
        $('.row-facts', row).textContent = `${value} by you, just now`;
        delete row.dataset.needs;
      });
    }
  }

  const PEERS = {
    decision: [
      [{ id: 'friend', name: 'Friend', kind: 'person', role: 'friend', activity: 'viewing' }, { id: 'bosun', name: 'Bosun', kind: 'agent', role: 'agent', activity: 'recommends A' }],
      [{ id: 'friend', activity: 'reading the risk' }, { id: 'friend', activity: 'viewing' }],
    ],
    floor: [
      [{ id: 'bosun', name: 'Bosun', kind: 'agent', role: 'agent', activity: 'dispatching' }, { id: 'friend', name: 'Friend', kind: 'person', role: 'friend', activity: 'viewing Review' }],
      [{ id: 'friend', activity: 'viewing Queue' }, { id: 'friend', activity: 'viewing Review' }],
    ],
  };

  function initLive(frame) {
    const host = own ?? (params.get('host') === 'local' ? new LocalHost() : new SimLiveHost(...PEERS[frame.dataset.actionsLog]));
    initPresence(frame, host);
    initSync(frame, host);
    initLog(frame, host);
    initDispatch(frame, host);
    initDecision(frame, host);
    initWork(frame, host);
    return host;
  }

  /* ==== 5. Data states: HOOKS.md ====================================== */

  /** A shorter load shows no word. */
  const WAIT_MS = 400, MIN = 60000;
  /** "PT2M", "PT1H" or "P7D" in ms. */
  const span = (text) => { const [, n, unit] = /^PT?(\d+)([DHM])$/.exec(text) ?? []; return n * { D: 1440, H: 60, M: 1 }[unit] * MIN || Infinity; };
  const age = (ms) => {
    const m = Math.floor(ms / MIN);
    return `${m < 1 ? '<1 min' : m < 60 ? `${m} min` : m < 2880 ? `${Math.floor(m / 60)} h` : `${Math.floor(m / 1440)} days`} old`;
  };
  function say(el, state, words = '', more = '') {
    const same = (el.dataset.state ?? '') === state;
    if (same && el.textContent === words + more) return;
    // An age that grows by a minute is no news.
    el.ariaLive = same ? 'off' : 'polite';
    put(el, 'state', state);
    el.replaceChildren(...(words && [words, h('span', 'vh', more)]));
  }

  function initPart(name, boxes, host) {
    const { parts, connection } = host, place = h('span', 'state load'), LINE = '.readout, .meter-label, .source, .log-title, .section-head';
    const home = boxes.find((box) => $(LINE, box)) ?? boxes[0], line = $(LINE, home), label = $('caption, .log-title, h2', home)?.textContent ?? name;
    const fresh = Math.min(...boxes.map((box) => span(box.dataset.fresh)));
    const frame = $('.chart, .stats', home) ?? home.closest('.meter, .stats');
    const note = h('div', 'fail'), why = h('p'), again = h('button', 'btn', 'Try again');
    let was, timer;
    note.append(why, again);
    again.ariaLabel = `Try again: ${label}`;
    again.onclick = () => {
      parts.reload(name);
      if (home.tabIndex < 0) home.tabIndex = -1;
      home.focus({ preventScroll: true });
    };
    place.role = 'status';
    if (line?.matches('.readout, .log-title')) line.before(place);
    else (line ?? home).prepend(place);

    /** With no news from the host, a minute went by. */
    return function render(news) {
      const { status, at, cause, tries, write } = parts.get(name), off = connection.value === 'offline';
      // Offline, a part is late only if it was late before.
      const held = status !== 'ready', old = host.now() - at, late = !held && (off ? connection.since - at : old) >= fresh;
      if (status !== was) {
        for (const box of boxes) box.dispatchEvent(new CustomEvent('pieces:load', { bubbles: true, detail: [was, status] }));
        write?.();
        was = status;
      }
      for (const box of boxes) {
        const none = $('.why', box), empty = none && !box.matches('[data-tabs]') && !$('li, tbody tr', box), cells = $('.meter-cells', box);
        put(box, 'load', held ? status : empty ? 'empty' : late && 'late');
        // An empty chart keeps its frame, and its sentence stands in it.
        if (empty) $('.chart', box)?.append(none);
        box.ariaBusy = status === 'loading' || null;
        if (cells) [...cells.children].forEach((cell, i) => cell.toggleAttribute('data-on', !held && i < cells.parentNode.dataset.value));
        box.refresh?.();
      }
      if (held && !news) return;
      clearTimeout(timer);
      note.remove();
      if (status === 'failed') {
        why.textContent = cause;
        if (frame) frame.append(note);
        else if (line?.matches('.source')) line.before(note);
        else (line ?? place).after(note);
        say(place, status, `Did not load${tries > 1 ? `, ${tries} tries` : ''}`);
      } else if (held) {
        say(place, '');
        if (shown) timer = setTimeout(say, WAIT_MS, place, status, 'Loading');
      } else {
        say(place, late ? 'blocked' : '', ...(at && (late || off) ? [age(old), `, last update ${hhmm(at)}`] : []));
        if (at) timer = setTimeout(render, MIN - (old % MIN) + 1);
      }
    };
  }

  /** From one day on, the age of a page stands after its date. */
  function initAge(time, host) {
    const word = h('span', 'state');
    const tell = () => {
      const old = host.now() - Date.parse(time.dateTime);
      if (old >= 1440 * MIN) say(word, old >= span(time.dataset.fresh) ? 'blocked' : '', age(old));
    };
    time.after(' ', word);
    tell();
    setInterval(tell, MIN);
  }

  /* ==== Start ========================================================= */

  function setTheme(theme) {
    const next = theme === 'light' || theme === 'dark' ? theme : undefined;
    if (root.dataset.theme === next) return;
    const turn = () => put(root, 'theme', next);
    // The motion layer may cross-fade the change.
    if (window.Motion?.change) window.Motion.change(turn);
    else turn();
  }
  if (params.has('theme')) setTheme(params.get('theme'));

  /* The first paint is the final one: the page stays hidden until its fonts
     are ready (they are embedded, so one or two frames; at most one second).
     Text measured in a stand-in font would wrap and draw twice. */
  root.dataset.fonts = 'wait';
  $$('table[data-chart]').forEach(initChart);
  $$('table[data-bars]').forEach(initBars);
  // In a source line a dot stays with the words before it, a range in one piece.
  const [NBSP, DASH, JOIN] = [0xa0, 0x2013, 0x2060].map((c) => String.fromCharCode(c));
  $$('.source').forEach((el) => { el.textContent = el.textContent.replaceAll(' ·', `${NBSP}·`).replaceAll(DASH, JOIN + DASH + JOIN); });
  $$('.gauge').forEach(initGauge);
  $$('.spark').forEach(initSpark);
  $$('.meter').forEach(initMeter);
  $$('pre.code').forEach(initCode);
  $$('[data-tabs]').forEach(initTabs);
  const own = window.piecesHost?.({ LocalHost, SimLiveHost, PEERS });
  let shown = false, post = null;
  const hosts = $$('.live').map(initLive);
  const page = own ?? hosts[0] ?? new LocalHost(), bound = new Map();
  $$('[data-part]').forEach(({ dataset: { part } }) => bound.has(part) || bound.set(part, initPart(part, $$(`[data-part="${part}"]`), page)));
  const tellParts = (news) => bound.forEach((render) => render(news));
  tellParts(true);
  page.parts.subscribe((name) => bound.get(name)?.(true));
  page.connection.subscribe(() => tellParts());
  $$('time[data-fresh]').forEach((time) => initAge(time, page));
  const setConnection = (value) => hosts.forEach((host) => host.setConnection?.(value));
  if (params.get('connection') === 'offline') setConnection('offline');
  $$('.tabs, pre.code, .table-wrap').forEach(initScroll);
  new ResizeObserver(placeCues).observe(document.body);
  document.addEventListener('toggle', placeCues, true);
  new MutationObserver(placeCues).observe(root, { attributes: true, attributeFilter: ['data-theme', 'data-colourway', 'data-direction'] });
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', placeCues);
  const show = () => {
    delete root.dataset.fonts;
    placeCues();
    shown = true;
    tellParts(true);
    post?.();
    document.dispatchEvent(new CustomEvent('pieces:show'));
  };
  document.fonts.ready.then(() => { redraws.forEach((draw) => draw()); show(); });
  setTimeout(() => shown || show(), 1000);

  /* The explorer drives a specimen by message, and reads its height. */
  if (root.hasAttribute('data-embedded')) {
    const id = root.dataset.frame;
    addEventListener('message', (e) => {
      if (e.source !== parent || e.data?.type !== 'specimen:set') return;
      if ('theme' in e.data) setTheme(e.data.theme);
      if ('connection' in e.data) setConnection(e.data.connection);
    });
    // No height before the page shows: the explorer drops the old specimen on it.
    post = () => shown && parent.postMessage({ type: 'specimen:height', id, height: Math.ceil(rect(document.body).height) }, '*');
    new ResizeObserver(post).observe(document.body);
    addEventListener('keydown', (e) => {
      if (e.defaultPrevented || e.target.matches('input, select, textarea') || e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.key.startsWith('Arrow') && e.target.closest('pre, .table-wrap')) return;
      parent.postMessage({ type: 'specimen:key', id, key: e.key }, '*');
    });
  }
  /** The scroll cues of every scroller inside an element. */
  const cuesIn = (el) => [...scrollers].flatMap(([scroller, place]) => (el.contains(scroller) ? place.cues : []));
  window.Pieces = { LocalHost, SimLiveHost, hosts, setTheme, setConnection, placeCues, cuesIn };
  root.dataset.ready = '';
})();
