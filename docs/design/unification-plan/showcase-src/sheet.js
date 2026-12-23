/* Sheet: the script of the sheet piece. It runs after motion.js, and does
   nothing without data-rows="sheet". Contract: HOOKS.md "Sheet".

   A sheet has two poses: its row and its place. A move takes each part from
   where it is to one of them, so an input can turn it round at any time. A
   copy of the row, the ghost, goes up to the head of the sheet and hands
   over there. The text of the sheet stands still, so both ends of a move
   are plain text at rest. */
(() => {
  'use strict';
  const root = document.documentElement;
  const $ = (sel, el = document) => el.querySelector(sel);
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];
  const h = (tag, cls, ...kids) => {
    const el = document.createElement(tag);
    if (cls) el.className = cls;
    el.append(...kids);
    return el;
  };
  const hidden = (el) => (el.setAttribute('aria-hidden', 'true'), el);
  const box = (el) => el.getBoundingClientRect();
  const SUMMARY = '.row > details > summary', PANEL = '[role="tabpanel"][data-name]';
  const print = matchMedia('print');
  /** Drag: px before it starts, then what closes: a share of the window, px per ms. */
  const SLOP = 6, FAR = 0.3, FAST = 0.5;
  /** Keys that scroll the sheet, in shares of its height. */
  const SCROLL = { ArrowUp: -0.1, ArrowDown: 0.1, PageUp: -0.9, PageDown: 0.9, Home: -99, End: 99 };

  /** The open sheet, and the finger on its bar. */
  let s = null, hold = null, on = false;

  /* 1. The parts */

  /** One stop for each panel of the board. data-stop is its name on the
      route. An empty one says that the panel is no stop. */
  function route(panel) {
    let state = 'done';
    const list = h('ol', 'sheet-route', ...$$(`${PANEL}:not([data-stop=""])`, panel.parentElement).map((p) => {
      if (p === panel) state = 'now';
      const stop = h('li', '', h('span', 'sheet-stop', p.dataset.stop ?? p.dataset.name.split(' ')[0]), h('span', 'step-state', state));
      stop.dataset.state = state;
      if (p === panel) { stop.setAttribute('aria-current', 'step'); state = 'next'; }
      return stop;
    }));
    list.setAttribute('aria-label', 'Route');
    return list;
  }

  function open(row) {
    const summary = $('summary', row), body = $('.row-body', row), panel = row.closest(PANEL);
    const back = h('button', 'btn sheet-back', panel ? `Back to ${panel.dataset.name}` : 'Back');
    const id = h('span', 'row-id'), state = h('span', 'state'), title = h('h2', 'sheet-title'), facts = h('p', 'row-facts');
    const bar = h('div', 'sheet-bar', back, id, hidden(h('span', 'sheet-grip')));
    const late = [...(panel && panel.dataset.stop !== '' ? [route(panel)] : []), h('div', 'sheet-body')];
    const view = h('div', 'sheet-view', h('div', 'sheet-head', state, title, facts), ...late);
    const frame = hidden(h('div', 'sheet-frame')), dim = hidden(h('div', 'sheet-dim'));
    const el = h('dialog', 'sheet', bar, view, frame);
    back.type = 'button';
    title.id = 'sheet-title';
    el.setAttribute('aria-labelledby', title.id);
    const pairs = [['.state', state], ['.row-id', id], ['.row-title', title], ['.row-facts', facts]];
    s = { row, summary, body, home: body.parentNode, next: body.nextSibling, el, dim, bar, view, back, late, frame, pairs, eye: new MutationObserver(mirror) };
    document.body.append(dim);
    row.append(el);
    // Words go in last: the motion layer then knows them and washes a change.
    mirror();
    s.eye.observe(summary, { subtree: true, childList: true, characterData: true, attributes: true });
    late.at(-1).append(body);
    const hear = (target, types, fn) => types.split(' ').forEach((type) => target.addEventListener(type, fn, { passive: false }));
    hear(bar, 'pointerdown', grab);
    hear(bar, 'pointermove', pull);
    hear(bar, 'pointerup pointercancel', drop);
    hear(el, 'wheel touchmove', stay);
    // The board and the host of this page have keys of their own.
    hear(el, 'keydown', (e) => e.stopPropagation());
    // The Back gesture of a phone.
    hear(el, 'cancel', (e) => { e.preventDefault(); go(false); });
    hear(el, 'close', () => { if (s?.el === el) cut(); });
    el.showModal();
    back.focus({ preventScroll: true });
    go(true);
  }

  /** The head says what the row says. */
  function mirror() {
    for (const [sel, el] of s.pairs) {
      const from = $(sel, s.summary);
      // The nodes, not the text: a <wbr> in a long path stays.
      if (el.innerHTML !== from.innerHTML) el.replaceChildren(...from.cloneNode(true).childNodes);
      if (from.dataset.state) el.dataset.state = from.dataset.state;
    }
  }

  /** The list under the sheet keeps its place. */
  function stay(e) {
    const { view } = s ?? {}, free = e.ctrlKey || e.touches?.length > 1 || !e.cancelable;
    if (!free && !(view?.contains(e.target) && view.scrollHeight > view.clientHeight)) e.preventDefault();
  }

  /* 2. The move */

  const px = (...n) => n.map((v) => `${v}px`).join(' ');

  /** Lays the ghost over the row and lists what moves: element, property, its
      value in the row and in the sheet, and its share of the time out and
      back. No share is the whole time, null is at once. */
  function stage() {
    const { row, summary, el, dim, bar, frame, late, pairs } = s, r = box(row);
    const { offsetLeft: x, offsetTop: y, offsetWidth: w, offsetHeight: t } = el;
    // Whole pixels, and the line under the row stays in view.
    const end = Math.floor(r.bottom - parseFloat(getComputedStyle(row).borderBottomWidth));
    const up = Math.ceil(r.top) - y, down = y + t - end;
    const ghost = hidden(h('div', 'sheet-ghost', summary.cloneNode(true)));
    ghost.inert = true;
    Object.assign(ghost.style, { left: px(r.left - x), top: px(r.top - y), width: px(r.width), height: px(end - r.top) });
    // A line rides the upper and the lower edge of the sheet while it grows.
    const lines = [up, -down].map((by) => [h('i'), by]);
    const edge = hidden(h('div', 'sheet-edge', ...lines.map(([line]) => line)));
    el.append(ghost, edge);
    s.fly = [ghost, edge];
    // A side sheet stands beside the words of its row: the ghost stays there.
    const far = r.left < x, lift = far ? 0 : box(pairs[0][1]).top - box($('.state', ghost)).top;
    const quick = [0, 0.1], last = [0.85, 1], swap = far ? [0, 0.25] : [0.45, 0.7];
    s.tracks = [
      [el, 'clipPath', `inset(${px(up, Math.max(0, x + w - r.right), down, Math.max(0, r.left - x))})`, 'inset(0px 0px 0px 0px)'],
      [el, 'transform', 'none', 'none'],
      // Last, the ghost dissolves into its row.
      [el, 'opacity', 0, 1, null, last],
      [dim, 'opacity', 0, 1],
      // The row goes up to the head of the sheet. There its words hand over.
      [ghost, 'transform', 'translateY(0px)', `translateY(${lift}px)`],
      [ghost, 'opacity', 1, 0, swap, far ? [0, 0.3] : quick],
      ...pairs.map(([, to]) => [to, 'opacity', 0, 1, swap, quick]),
      [edge, 'opacity', 1, 0, [0.6, 0.9], null],
      ...lines.flatMap(([line, by]) => [[line, 'transform', `translateY(${by}px)`, 'translateY(0px)'], [line, 'opacity', 0, 1, quick, last]]),
      // The rest stands still. It comes while the sheet grows.
      ...[bar, frame, ...late].map((part) => [part, 'opacity', 0, 1, [0.05, 0.35], last]),
    ];
  }

  /** Opens or closes, from where it is now. */
  function go(opening) {
    if (!s || (s.anims && s.opening === opening)) return;
    const { el, dim, row, anims: old } = s, r = box(row), dragged = el.style.transform;
    // The list can move while the sheet is open.
    if (!opening && !old && (r.bottom < 8 || r.top > innerHeight - 8)) row.scrollIntoView({ block: 'center', behavior: 'instant' });
    s.opening = opening;
    if (!/quiet|plotted|lively/.test(window.Motion?.level)) return done();
    const cs = getComputedStyle(root), read = (name) => cs.getPropertyValue(name).trim();
    const time = parseFloat(read(opening ? '--m-sheet' : '--m-sheet-back')) * (parseFloat(read('--m-scale')) || 1);
    if (!old) stage();
    // Read all, then write.
    const from = s.tracks.map(([part, prop, a, b]) => (old || (dragged && (part === dim || (part === el && prop === 'transform'))) ? getComputedStyle(part)[prop] : opening && !dragged ? a : b));
    const anims = s.anims = s.tracks.map(([part, prop, a, b, out, back], i) => {
      const to = opening ? b : a, span = opening ? out : back, [t0, t1] = span ?? [0, 1];
      const easing = prop !== 'opacity' || part === dim ? read('--e-out') : 'linear';
      return part.animate({ [prop]: [span === null ? to : from[i], to] }, { delay: t0 * time, duration: (t1 - t0) * time, easing, fill: 'both' });
    });
    old?.forEach((a) => a.cancel());
    unstyle();
    const end = () => { if (s?.anims === anims) done(); };
    Promise.all(anims.map((a) => a.finished)).then(end, end);
  }
  const unstyle = () => [s.el, s.dim].forEach((e) => e.removeAttribute('style'));

  /** The end of a move, or a cut. */
  function done() {
    const { anims, fly, opening, summary, body, home, next, el, dim, eye } = s;
    s.anims = s.fly = null;
    fly?.forEach((part) => part.remove());
    unstyle();
    if (!opening) {
      s = hold = null;
      eye.disconnect();
      home.insertBefore(body, next);
      el.close();
      el.remove();
      dim.remove();
      summary.focus({ preventScroll: true });
    }
    anims?.forEach((a) => a.cancel());
  }
  const cut = () => { s.opening = false; done(); };

  /* 3. The answers to the reader */

  /** Takes each click before the pieces do. */
  function click(e) {
    const take = () => { e.preventDefault(); e.stopPropagation(); };
    const inside = (el) => { const r = box(el), { clientX: x, clientY: y } = e; return x >= r.left && x <= r.right && y >= r.top && y <= r.bottom; };
    if (!s) {
      const row = on && e.target.closest?.(SUMMARY)?.closest('.row');
      if (row) { e.preventDefault(); open(row); }
    } else if (s.pulled) take(); // The end of a drag.
    else if (s.anims && !s.opening) {
      take();
      // On its way back, the row opens again.
      if (inside(s.row)) go(true);
    } else if (s.back.contains(e.target)) go(false);
    // The second half of a double click does nothing.
    else if (e.target === s.el && !inside(s.el)) { if (e.detail < 2) go(false); }
    else if (s.anims && s.view.contains(e.target)) take();
  }

  function key(e) {
    if (!s) return;
    const { el, view } = s, closing = s.anims && !s.opening;
    if (!el.contains(e.target)) e.stopPropagation();
    if (e.key === 'Escape') {
      e.preventDefault();
      go(false);
    } else if (e.key === 'Enter' || e.key === ' ') {
      // A held key does not close what it opened.
      if (closing || (e.repeat && e.target === s.back)) e.preventDefault();
      if (closing && !e.repeat) go(true);
    } else if (SCROLL[e.key] && !e.target.closest('input, select, textarea')) {
      e.preventDefault();
      view.scrollBy(0, SCROLL[e.key] * view.clientHeight);
    } else if (e.key === 'Tab') {
      const stops = $$(':is(a[href], button, summary, input, select, textarea, [tabindex="0"]):not(:disabled)', el).filter((b) => b.checkVisibility());
      const at = stops.indexOf(document.activeElement);
      if (at >= 0 && stops[at + (e.shiftKey ? -1 : 1)]) return;
      e.preventDefault();
      stops.at(e.shiftKey ? -1 : 0).focus();
    }
  }

  /* 4. The drag of the bar, on a phone */

  function grab(e) {
    if (innerWidth < 760 && !s.anims && e.isPrimary && !e.button) hold = { from: e.clientY, y: 0, at: [] };
  }
  function pull(e) {
    if (!hold || s.anims) return;
    if (!s.pulled) {
      if (e.clientY - hold.from < SLOP) return;
      s.pulled = true;
      hold.from = e.clientY;
      s.bar.setPointerCapture(e.pointerId);
    }
    const y = hold.y = Math.max(0, e.clientY - hold.from);
    hold.at.push({ t: e.timeStamp, y });
    s.el.style.transform = `translateY(${y}px)`;
    s.dim.style.opacity = 1 - y / innerHeight;
  }
  function drop(e) {
    const { y, at } = hold ?? {};
    hold = null;
    if (!s?.pulled) return;
    // The click of this release comes first. Then clicks count again.
    setTimeout(() => { if (s) s.pulled = false; });
    if (s.anims) return;
    // Its speed at the end. A finger that rests has none.
    const end = at.at(-1), p = at.findLast((q) => end.t - q.t > 50) ?? at[0];
    const fast = e.timeStamp - end.t < 80 && y - p.y > FAST * (end.t - p.t);
    go(e.type !== 'pointerup' || (y <= FAR * innerHeight && !fast));
  }

  /* 5. On and off */

  /** A tall frame has no window of its own, and paper has no sheet. */
  function check() {
    const want = root.dataset.rows === 'sheet' && !root.hasAttribute('data-embedded') && !print.matches;
    if (want === on) return;
    on = want;
    if (s) cut();
    for (const summary of $$(SUMMARY)) {
      if (on) { summary.setAttribute('aria-haspopup', 'dialog'); summary.parentElement.open = false; }
      else summary.removeAttribute('aria-haspopup');
    }
  }
  document.addEventListener('click', click, true);
  document.addEventListener('keydown', key, true);
  addEventListener('resize', () => s?.anims?.forEach((a) => a.finish()));
  print.addEventListener('change', check);
  new MutationObserver(check).observe(root, { attributeFilter: ['data-rows', 'data-embedded'] });
  check();
})();
