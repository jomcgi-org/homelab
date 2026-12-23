/* Motion: the script of the motion layer. It runs after pieces.js and does
   nothing until the root has data-motion. HOOKS.md "Motion" is its contract.

   Every move is a set of Web Animations with a delay and fill "backwards".
   So a hidden start state exists only with its animation, the end state is
   the plain page, and document.getAnimations() is the whole timeline. */
(() => {
  'use strict';
  const root = document.documentElement;
  const $ = (sel, el = document) => el.querySelector(sel);
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];
  const h = (tag, cls, text) => {
    const el = document.createElement(tag);
    if (cls) el.className = cls;
    if (text != null) el.textContent = text;
    return el;
  };
  const hidden = (el) => (el.setAttribute('aria-hidden', 'true'), el);
  const unstyle = (el, name) => {
    el.style.removeProperty(name);
    if (!el.getAttribute('style')) el.removeAttribute('style');
  };
  const params = new URLSearchParams(location.search);
  const calm = matchMedia('(prefers-reduced-motion: reduce)');
  const LEVELS = ['off', 'still', 'quiet', 'plotted', 'lively'];

  let asked = params.get('motion') ?? root.dataset.motion;
  let level = 'off', rank = 0;
  let speed = +params.get('rate') > 0 ? +params.get('rate') : 1;
  const hold = root.hasAttribute('data-motion-hold') || params.get('hold') === '1';
  let T = {}, bus = null, watch = null, eye = null;
  const draws = () => rank >= 3, lively = () => rank === 4;

  function readTokens() {
    const cs = getComputedStyle(root);
    const text = (name) => cs.getPropertyValue(name).trim();
    for (const k of ['fast', 'base', 'slow', 'draw', 'gap', 'rise']) T[k] = parseFloat(text(`--m-${k}`)) || 0;
    for (const k of ['out', 'spring']) T[k] = text(`--e-${k}`);
    T.phone = innerWidth < 760;
  }

  /* 1. Moves */

  /** Moves that run, and moves that wait at their start for the reader. */
  const running = new Set(), waiting = new Map();
  /** The undo countdown shows a real timer, so rate() leaves it alone. */
  const clocks = new WeakSet();
  let seen = new WeakSet(), sought = false;

  const anim = (el, frames, duration, delay = 0, easing = T.out, fill = 'backwards') => {
    const a = el.animate(frames, { duration: Math.max(1, duration), delay, easing, fill });
    a.playbackRate = speed;
    return a;
  };
  const fade = (el, duration, delay, easing) => anim(el, { opacity: [0, 1] }, duration, delay, easing);

  /** after() takes away what the move added to the page. */
  class Move {
    constructor(anims, after) {
      this.anims = anims;
      this.after = after;
      this.done = new Promise((r) => { this.settle = r; });
      Promise.all(anims.map((a) => a.finished)).then(() => this.end(), () => {});
    }
    wait() {
      for (const a of this.anims) { a.pause(); a.currentTime = 0; }
      return this;
    }
    go() {
      running.add(this);
      for (const a of this.anims) a.play();
      this.guard();
      return this;
    }
    /** The watchdog: a move that does not end by itself is ended. */
    guard() {
      clearTimeout(this.dog);
      const last = Math.max(0, ...this.anims.map((a) => a.effect.getComputedTiming().endTime));
      this.dog = setTimeout(() => this.end(), last / speed + 600);
    }
    end() {
      if (this.over) return;
      this.over = true;
      clearTimeout(this.dog);
      running.delete(this);
      this.after?.();
      for (const a of this.anims) a.cancel();
      this.settle();
    }
  }
  const act = (anims, after) => new Move(anims, after).go();

  function endAll() {
    sought = false;
    for (const { move } of waiting.values()) move.end();
    waiting.clear();
    for (const move of [...opening, ...running]) move.end();
    opening = [];
  }

  /* 2. Data parts: how each one draws */

  /** Phone reading budget: text in, and numbers final, by these times. */
  const BUDGET = { plotted: [350, 1000], lively: [500, 1400] };
  const budget = (i) => (T.phone ? BUDGET[level][i] : Infinity);

  /* The pen: near constant speed with a soft start and end. penAt() gives the
     time at which the pen has drawn a share of the line. */
  const pen = (t) => t - Math.sin(2 * Math.PI * t) * 0.07;
  const PEN = `linear(${Array.from({ length: 21 }, (_, i) => pen(i / 20).toFixed(4)).join(', ')})`;
  const bisect = (fn, goal, lo, hi) => {
    for (let i = 0; i < 14; i++) { const mid = (lo + hi) / 2; if (fn(mid) < goal) lo = mid; else hi = mid; }
    return (lo + hi) / 2;
  };
  const penAt = (share) => bisect(pen, share, 0, 1);

  /** The negative insets keep thick strokes whole. */
  const wipe = (el, duration, delay, easing) => anim(el, { clipPath: ['inset(-12px 100% -12px -12px)', 'inset(-12px -12px -12px -12px)'] }, duration, delay, easing);
  const withTag = (el) => (el.previousElementSibling?.matches('.label-tag') ? [el, el.previousElementSibling] : [el]);

  function drawLine(svg, t0) {
    const out = [];
    const text = (sel, duration, delay) => $$(sel, svg).flatMap(withTag).forEach((el) => out.push(fade(el, duration, delay, 'ease-out')));
    $$('.target', svg).forEach((el) => out.push(wipe(el, 250, t0)));
    text('.target-label', 250, t0);
    text('.value', T.fast, t0);
    for (const line of $$('.series-line', svg)) {
      const length = line.getTotalLength();
      if (getComputedStyle(line).strokeDasharray !== 'none') out.push(wipe(line, T.draw, t0, PEN));
      // 8 px more than the length, so the round cap does not show at the start.
      else out.push(anim(line, { strokeDasharray: [`${length}px ${length + 20}px`, `${length}px ${length + 20}px`], strokeDashoffset: [`${length + 8}px`, '0px'] }, T.draw, t0, PEN));
      const points = $$(`.point[data-role="${line.dataset.role}"]:not(.endpoint-disc)`, svg), boxes = points.map((p) => p.getBBox());
      points.forEach((p, i) => {
        const at = bisect((l) => line.getPointAtLength(l).x, boxes[i].x + boxes[i].width / 2, 0, length) / length;
        out.push(anim(p, { transform: ['scale(0)', 'none'] }, 160, t0 + T.draw * penAt(at), T.spring));
      });
    }
    text('.endpoint-disc, .endpoint-box, .endpoint-label', T.fast, t0 + T.draw);
    text('.note, .leader', T.fast, t0 + T.draw + 60);
    return out;
  }

  function drawBars(svg, t0) {
    const k = lively() ? 1.5 : 1, easing = lively() ? T.spring : T.out;
    const bars = $$('.bar', svg), values = $$('.value', svg);
    const n = $$('.tick[data-axis="category"]', svg).length, series = bars.length / n;
    const out = [];
    let last = 0;
    bars.forEach((bar, i) => {
      const row = Math.floor(i / series), focal = bar.dataset.role !== 'comparison';
      const delay = t0 + k * (row * 30 + (series > 1 && focal ? 50 : 0));
      out.push(anim(bar, { transform: ['scaleY(0)', 'scaleY(1)'], transformOrigin: ['50% 100%', '50% 100%'] }, 420 * k, delay, easing));
      last = Math.max(last, delay + 420 * k);
      if (focal && values[row]) for (const el of withTag(values[row])) out.push(fade(el, 160, delay + 420 * k * 0.8, 'ease-out'));
    });
    for (const el of $$('.series-label, .leader', svg).flatMap(withTag)) out.push(fade(el, 160, last, 'ease-out'));
    return out;
  }

  function drawHBars(svg, t0) {
    const k = lively() ? 1.5 : 1, values = $$('.value', svg);
    return $$('.bar', svg).flatMap((bar, i) => {
      const delay = t0 + i * 55 * k;
      return [
        anim(bar, { transform: ['scaleX(0)', 'scaleX(1)'], transformOrigin: ['0% 50%', '0% 50%'] }, 480 * k, delay, lively() ? T.spring : T.out),
        ...withTag(values[i]).map((el) => fade(el, 160, delay + 480 * k * 0.8, 'ease-out')),
      ];
    });
  }

  function plot(chart, t0) {
    const svg = $('.chart-svg', chart);
    if (!svg) return null;
    const draw = { line: drawLine, bars: drawBars, paired: drawBars, hbars: drawHBars }[chart.dataset.type];
    return Object.assign(new Move(draw(svg, t0)), { chart });
  }

  /** The number becomes columns of digits for the time of the roll. The
      final text stays in the page for assistive technology. */
  function count(el, t0) {
    const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    let node = walk.nextNode();
    while (node && !/\d/.test(node.data)) node = walk.nextNode();
    if (!node) return null;
    const [, head, number, tail] = /^(\D*)(\d[\d.,]*)([^]*)$/.exec(node.data);
    const box = hidden(h('span', 'm-count')), keep = h('span', 'vh', node.data);
    const rolls = [];
    const plain = (text) => { if (text) box.append(h('span', '', text)); };
    let place = 0;
    plain(head);
    for (const c of number) {
      if (!/\d/.test(c)) { plain(c); continue; }
      const steps = +c + 10 * Math.min(2, place++);
      const column = h('span', 'm-digit'), strip = h('span', 'm-strip', c);
      if (steps) strip.append(h('span', 'm-before', Array.from({ length: steps }, (_, i) => i % 10).join('\n')));
      column.append(strip);
      box.append(column);
      if (steps) rolls.push([strip, steps]);
    }
    plain(tail);
    node.replaceWith(keep, box);
    // The lead stat starts first.
    const stats = el.closest('.stats');
    const start = t0 + (stats ? $$('.stat .value', stats).indexOf(el) * T.gap : 0);
    const time = Math.min(T.draw * 0.85, budget(1) - start - 40);
    return new Move([
      ...$$(':scope > :not(.m-digit)', box).map((span) => fade(span, T.base, start, 'ease-out')),
      ...rolls.map(([strip, steps]) => anim(strip, { transform: [`translateY(${steps * 100}%)`, 'none'] }, time, start)),
    ], () => { keep.remove(); if (box.isConnected) box.replaceWith(node); });
  }

  /** A move that a direction writes in CSS. The script marks the element with
      data-draw and each item with its place, --k, then owns the animations. */
  function drawn(el, t0) {
    const items = [...el.children];
    el.dataset.draw = '';
    items.forEach((li, i) => li.style.setProperty('--k', i));
    const after = () => {
      delete el.dataset.draw;
      for (const li of items) unstyle(li, '--k');
    };
    const anims = el.getAnimations({ subtree: true }).filter((a) => a instanceof CSSAnimation && a.animationName.startsWith('draw-'));
    if (!anims.length) return after(), null;
    // Read all, then write: this costs one style pass.
    const delays = anims.map((a) => a.effect.getTiming().delay);
    anims.forEach((a, i) => { a.effect.updateTiming({ delay: delays[i] + t0 }); a.playbackRate = speed; });
    return new Move(anims, after);
  }

  function fill(el, t0) {
    if (!el.matches('.meter-cells')) return new Move([anim(el, { transform: ['scaleX(0)', 'scaleX(1)'], transformOrigin: ['0 50%', '0 50%'] }, 600, t0)]);
    // The cells are there from the first frame; only their colour comes in.
    const off = $('i:not([data-on])', el), step = lively() ? 20 : 12;
    const from = off && getComputedStyle(off);
    return new Move($$('i[data-on]', el).map((cell, i) => anim(cell, {
      ...(off ? { backgroundColor: [from.backgroundColor, getComputedStyle(cell).backgroundColor] } : { opacity: [0, 1] }),
      ...(lively() ? { transform: ['scale(0.6)', 'none'] } : {}),
    }, 120, t0 + i * step, lively() ? T.spring : 'ease-out')));
  }

  const pinned = (el, delay = 0) => [
    anim(el, { transform: ['scale(0.5)', 'none'], transformOrigin: ['50% 100%', '50% 100%'] }, T.slow, delay, T.spring),
    fade(el, T.fast, delay, 'ease-out'),
  ];
  const pins = (list, t0) => {
    const step = Math.min(60, Math.max(0, budget(0) - T.fast - t0) / list.children.length);
    return new Move([...list.children].flatMap((li, i) => pinned(li, t0 + i * step)));
  };

  const PARTS = [
    // A story owns the state of its charts: they do not draw on arrival.
    ['.chart:not(.story *)', plot],
    ['.stat .value, .meter-label', count],
    ['ol.steps, ol.timeline', drawn],
    ['.meter-cells, .meter-bar i, .gauge-fill', fill],
    ['.presence', pins],
  ];

  /* 3. The arrival and the draws below it */

  /** none: not armed. ready: armed, at time 0. gone: started. */
  let stage = 'none', opening = [], late = 0;

  const onPage = (el) => { const r = el.getBoundingClientRect(); return el.checkVisibility() && r.width > 1.5 && r.height > 1.5; };
  const inView = (el, share) => {
    const r = el.getBoundingClientRect();
    const seenPx = Math.min(r.bottom, innerHeight) - Math.max(r.top, 0);
    return seenPx > 0 && seenPx >= share * Math.min(r.height, innerHeight);
  };
  const partsOf = (section) => $$(':scope > :is(.section-head, .live-head, .scene), :scope > .section-body > *', section);

  function firstBlocks() {
    const hero = $('.hero');
    if (!hero || hero.getBoundingClientRect().bottom <= 0) return [];
    const rest = [];
    const walk = (el) => {
      if (el.matches('.section')) rest.push(...partsOf(el));
      else if ($('.section', el)) [...el.children].forEach(walk);
      else rest.push(el);
    };
    for (let el = hero.nextElementSibling; el; el = el.nextElementSibling) walk(el);
    const top = [...hero.children].filter(onPage).sort((a, b) => b.matches('h1') - a.matches('h1'));
    return [...top, ...rest.filter((el) => onPage(el) && el.getBoundingClientRect().top < innerHeight).slice(0, 8)];
  }

  const rise = (el, delay, fadeTime = T.base) => [
    anim(el, { opacity: [0, 1], ...(lively() && el.closest('.hero') ? { filter: ['blur(4px)', 'blur(0)'] } : {}) }, fadeTime, delay),
    anim(el, { transform: [`translateY(${T.rise}px)`, 'none'] }, T.slow, delay),
    // A scroll cue lies on its scroller but lives in the body.
    ...(window.Pieces?.cuesIn(el) ?? []).flatMap((cue) => [fade(cue, fadeTime, delay), anim(cue, { translate: [`0 ${T.rise}px`, 'none'] }, T.slow, delay)]),
  ];

  /** Builds every move at its start. Nothing runs yet. */
  function arm() {
    readTokens();
    stage = 'ready';
    opening = [];
    const blocks = firstBlocks();
    // To keep the budget of a phone, many blocks come closer together.
    const latest = Math.min(400, budget(0) - T.base * 0.63);
    const gap = Math.min(T.gap, latest / Math.max(1, blocks.length - 1));
    const at = blocks.map((_, i) => i * gap);
    // Measure every part, then build: the page is laid out once.
    const found = PARTS.flatMap(([sel, build]) => $$(sel).filter((el) => !seen.has(el) && el.checkVisibility()).map((el) => {
      const i = blocks.findIndex((b) => b.contains(el));
      // A tall frame has no first screen of its own: the observer decides.
      const now = inView(el, 0.35) && (i >= 0 || !root.hasAttribute('data-embedded'));
      return { el, build, share: 0.35, now, t0: (now && at[i]) || 0 };
    }));
    if (lively()) for (const el of $$('.section')) {
      const kids = partsOf(el).filter(onPage).slice(0, 6);
      if (seen.has(el) || !kids.length || kids.some((kid) => blocks.includes(kid))) continue;
      found.push({ el, share: 0.12, now: inView(el, 0.12), build: () => new Move(kids.flatMap((kid, i) => rise(kid, i * T.gap))) });
    }
    if (blocks.length) {
      opening.push(new Move(blocks.flatMap((el, i) => rise(el, at[i], Math.min(T.base, budget(0) - at[i])))).wait());
      const frame = drawn($('.hero'), 0)?.wait();
      if (frame) opening.push(frame);
    }
    for (const { el, build, share, now, t0 } of found) {
      const move = build(el, t0)?.wait();
      if (move && now) { seen.add(el); opening.push(move); }
      else if (move) waiting.set(el, { move, share });
    }
  }

  function start(el) {
    const entry = waiting.get(el);
    if (!entry || sought) return;
    waiting.delete(el);
    eye.unobserve(el);
    clearTimeout(entry.timer);
    seen.add(el);
    entry.move.go();
  }
  function look(entries) {
    for (const e of entries) {
      const entry = waiting.get(e.target);
      if (!entry || !e.isIntersecting) continue;
      if (e.intersectionRatio >= entry.share || e.intersectionRect.height >= entry.share * innerHeight) start(e.target);
      // A part that stays half off the screen draws all the same.
      else entry.timer ??= setTimeout(() => start(e.target), 1500);
    }
  }

  function arrive() {
    clearTimeout(late);
    if (!draws() || stage === 'gone') return Motion.done;
    if (stage === 'none') arm();
    stage = 'gone';
    for (const move of opening) move.go();
    for (const el of waiting.keys()) eye.observe(el);
    return Motion.done;
  }
  function replay() {
    endAll();
    clearTimeout(late);
    eye?.disconnect();
    seen = new WeakSet();
    stage = 'none';
    return arrive();
  }
  /** If a host holds the page and does not call, it shows its end state. */
  function shown() {
    if (!draws() || stage !== 'none') return;
    if (hold) {
      arm();
      late = setTimeout(() => { if (stage === 'ready') { endAll(); seen = new WeakSet(); stage = 'none'; } }, 2400);
    } else if (document.hidden) document.addEventListener('visibilitychange', arrive, { once: true, signal: bus.signal });
    else arrive();
  }

  /* 4. Answers to the reader */

  const slides = new WeakMap();
  /** The box of an element without the scale of a press. */
  const flat = (el) => {
    const r = el.getBoundingClientRect(), w = el.offsetWidth, t = el.offsetHeight;
    return Math.abs(r.width - w) < 1 ? r : { left: r.left + (r.width - w) / 2, top: r.top + (r.height - t) / 2, width: w, height: t };
  };

  /** A clone of the selected look goes from the old item to the new. */
  function slide(from, to) {
    const list = to.parentElement, items = [...list.children], before = slides.get(list);
    // A second choice starts from where the clone is now.
    const F = before?.ghost.isConnected ? before.ghost.getBoundingClientRect() : flat(from), R = flat(to);
    before?.move.end();
    // Read the final look, not the first frame of a colour transition.
    const look = (el) => {
      el.style.transition = 'none';
      const cs = getComputedStyle(el);
      const out = Object.fromEntries(['backgroundColor', 'color', 'borderColor', 'borderWidth', 'borderStyle', 'borderRadius'].map((k) => [k, cs[k]]));
      unstyle(el, 'transition');
      return out;
    };
    const on = look(to), off = look(from);
    const ghost = hidden(h('span', 'm-ghost'));
    Object.assign(ghost.style, on, { width: `${R.width}px`, height: `${R.height}px` });
    list.dataset.slide = '';
    from.dataset.slideFrom = '';
    from.append(ghost);
    const G = ghost.getBoundingClientRect();
    const steady = (v) => [v, v];
    const anims = [
      anim(ghost, { transform: [`translate(${F.left - G.left}px, ${F.top - G.top}px) scale(${F.width / R.width}, ${F.height / R.height})`, `translate(${R.left - G.left}px, ${R.top - G.top}px)`] }, T.base, 0, T.out, 'both'),
      ...items.map((el) => anim(el, { backgroundColor: steady('transparent') }, T.base)),
      anim(list, { backgroundColor: steady(off.backgroundColor) }, T.base),
      anim(to, { borderColor: steady(off.borderColor) }, T.base),
      anim(to, { color: [off.color, on.color] }, T.base * 0.6),
      anim(from, { color: [on.color, off.color] }, T.base * 0.6),
    ];
    const panel = document.getElementById(to.getAttribute('aria-controls'));
    if (panel) {
      const side = Math.sign(items.indexOf(to) - items.indexOf(from)) * [0, 0, 0, 8, 20][rank];
      anims.push(fade(panel, T.fast, 0, 'ease-out'));
      if (side) anims.push(anim(panel, { transform: [`translateX(${side}px)`, 'none'] }, T.base));
    }
    const move = act(anims, () => {
      ghost.remove();
      delete list.dataset.slide;
      delete from.dataset.slideFrom;
    });
    slides.set(list, { move, ghost });
  }

  const folds = new WeakMap();
  /** The element goes from its height now to its new one. */
  function fold(details) {
    const before = folds.get(details);
    const closing = before && !before.move.over ? !before.closing : details.open;
    const from = details.getBoundingClientRect().height;
    before?.move.end();
    details.open = true;
    const summary = $(':scope > summary', details);
    const to = closing ? summary.getBoundingClientRect().height : details.getBoundingClientRect().height;
    const time = closing ? T.base * 0.8 : T.base;
    details.dataset.fold = closing ? 'close' : 'open';
    const body = [...details.children].filter((el) => el !== summary);
    const cues = window.Pieces?.cuesIn(details) ?? [];
    const show = closing ? [1, 0] : [0, 1];
    // "both" keeps the closed height until the element is really closed.
    const anims = [anim(details, { height: [`${from}px`, `${to}px`] }, time, 0, T.out, 'both')];
    for (const el of body) anims.push(anim(el, { opacity: show }, closing ? time * 0.6 : time - 40, closing ? 0 : 40, 'ease-out', 'both'));
    for (const el of cues) anims.push(anim(el, { opacity: show }, closing ? 1 : T.fast, closing ? 0 : time, 'ease-out', 'both'));
    const move = act(anims, () => {
      delete details.dataset.fold;
      if (closing) details.open = false;
      window.Pieces?.placeCues();
    });
    folds.set(details, { move, closing });
  }

  const enter = (el) => act([fade(el, T.base, 0), anim(el, { transform: ['translateY(6px)', 'none'] }, T.base)]);

  function countdown(dispatch) {
    const bar = $('.dispatch-progress i', dispatch), time = parseFloat(dispatch.style.getPropertyValue('--undo'));
    if (!bar || !time) return;
    const a = anim(bar, { transform: ['scaleX(1)', 'scaleX(0)'] }, time, 0, 'linear', 'forwards');
    a.playbackRate = 1;
    clocks.add(a);
  }
  function reply(el) {
    el.dataset.fold = 'open';
    act([anim(el, { height: ['0px', `${el.getBoundingClientRect().height}px`] }, T.base), fade(el, T.base - 40, 40, 'ease-out')], () => delete el.dataset.fold);
  }

  const WASH = '.act-status, .state, .sync-word, .readout, .row-facts';
  const words = new WeakMap(), washes = new WeakMap(), known = new WeakSet();
  const learn = (el = document) => {
    $$(WASH, el).forEach((e) => words.set(e, e.textContent));
    $$('li.who', el).forEach((e) => known.add(e));
  };
  function wash(el) {
    const text = el.textContent, old = words.get(el);
    words.set(el, text);
    if (old === undefined || old === text || !el.checkVisibility()) return;
    washes.get(el)?.end();
    washes.set(el, act([anim(el, { backgroundColor: ['var(--highlight)', 'transparent'] }, rank === 2 ? 600 : 900, 0, 'ease-in-out')]));
  }

  /** Answers a change by pieces.js, in the same frame. */
  function changed(records) {
    const first = new Map(), texts = new Set();
    for (const r of records) {
      const el = r.target.nodeType === 1 ? r.target : r.target.parentElement;
      if (r.type === 'attributes') {
        if (r.attributeName === 'hidden') {
          if (el.matches('.actions') && r.oldValue !== null && !el.hidden) enter(el);
        } else if (!first.has(el)) first.set(el, { name: r.attributeName, old: r.oldValue });
        continue;
      }
      const washed = el?.closest(WASH);
      if (washed) texts.add(washed);
      for (const node of r.addedNodes) {
        if (node.nodeType !== 1 || !node.isConnected) continue;
        if (node.matches('.dispatch')) { enter(node); countdown(node); }
        else if (node.matches('.actlog > li')) { learn(node); enter(node); }
        else if (node.matches('.act-reply')) reply(node);
        else if (node.matches('li.who') && !known.has(node)) { known.add(node); if (draws()) act(pinned(node)); }
      }
    }
    texts.forEach(wash);
    const [off, on] = ['true', 'false'].map((old) => [...first].find(([el, was]) => was.old === old && el.getAttribute(was.name) !== old)?.[0]);
    if (off && on && off.parentElement === on.parentElement) slide(off, on);
  }

  let fading = false;
  /** Turn: a change of the whole page with a cross-fade, where it can. */
  function change(fn) {
    if (rank < 2 || fading || document.hidden || !document.startViewTransition) return Promise.resolve(fn());
    fading = true;
    const turn = document.startViewTransition(fn);
    turn.ready.catch(() => {});
    return turn.finished.catch(() => {}).then(() => { fading = false; });
  }

  /* 5. Scrub */

  const finger = (e) => e.pointerType === 'touch';
  let voice = null;
  const scrubs = new Map();
  const S = (tag, attrs) => {
    const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
    return el;
  };
  const lower = (s) => (/^.[A-Z]/.test(s) ? s : s[0].toLowerCase() + s.slice(1));

  function bindScrub(chart) {
    const plotBox = $('.chart-plot', chart), table = $('.chart-table table', chart);
    if (!['line', 'bars', 'paired'].includes(chart.dataset.type) || !table) return;
    const names = $$('thead th', table).slice(1).map((th) => th.textContent.trim());
    const focal = Math.max(0, names.indexOf(table.dataset.focal));
    const order = names.map((_, k) => k).sort((a, b) => (b === focal) - (a === focal));
    const rows = $$('tbody tr', table).map((tr) => [...tr.cells].map((c) => c.textContent.trim()));
    const role = (k) => (k === focal ? 'focal' : 'comparison');
    const name = (k) => (names.length > 1 ? `${lower(names[k])} ` : '');
    const ticksOf = () => $$('.tick[data-axis="category"]', chart);
    let at = null, hair, box, rings = [], timer = 0, touch = null;
    const unsnap = () => {
      rings.forEach((r) => r.remove());
      rings = [];
      $$('[data-snap]', chart).forEach((el) => delete el.dataset.snap);
    };

    function show(i) {
      clearTimeout(timer);
      if (i === at) return;
      const svg = $('.chart-svg', chart), ticks = ticksOf();
      if (!ticks[i]) return;
      endDraw(chart);
      const x = Math.round(+ticks[i].getAttribute('x') - 0.5) + 0.5;
      const fresh = at === null;
      at = i;
      if (fresh) {
        hair = S('line', { class: 'm-hair', x1: 0, x2: 0, y1: 4, y2: $('.baseline', svg).getAttribute('y1') });
        box = hidden(h('div', 'm-readout'));
        // Under the marks, so the line covers no data.
        $('.chart-grid', svg).append(hair);
        chart.append(box);
      }
      hair.style.transform = `translateX(${x}px)`;
      box.replaceChildren(h('b', '', rows[i][0]), ...order.map((k) => {
        const part = h('span'), dot = h('i');
        dot.dataset.role = role(k);
        part.append(dot, name(k), h('b', '', rows[i][k + 1]));
        return part;
      }));
      const s = svg.getBoundingClientRect(), c = chart.getBoundingClientRect(), w = box.offsetWidth;
      const side = x + 10 + w <= s.width ? x + 10 : x - 10 - w;
      box.style.transform = `translate(${s.left - c.left + Math.max(0, Math.min(side, s.width - w))}px, ${s.top - c.top - 6}px)`;
      // Its first place is not a move.
      if (fresh) for (const a of box.getAnimations()) a.finish();
      voice.textContent = [rows[i][0], ...order.map((k) => name(k) + rows[i][k + 1])].join(' · ');

      chart.dataset.scrub = '';
      unsnap();
      const bars = $$('.bar', svg), each = bars.length / ticks.length;
      const marks = bars.slice(i * each, (i + 1) * each);
      for (const k of order) {
        const point = $$(`.point[data-role="${role(k)}"]:not(.endpoint-disc)`, svg)[i];
        if (!point) continue;
        const b = point.getBBox();
        const ring = S('circle', { class: 'm-ring', 'data-role': role(k), cx: b.x + b.width / 2, cy: b.y + b.height / 2, r: b.width / 2 + 4 });
        point.before(ring);
        rings.push(ring);
        marks.push(point);
      }
      if (i === ticks.length - 1) marks.push(...$$('.endpoint-disc', svg));
      marks.forEach((el) => { el.dataset.snap = ''; });
    }
    function leave() {
      clearTimeout(timer);
      touch = null;
      if (at === null) return;
      at = null;
      unsnap();
      hair.remove();
      box.remove();
      delete chart.dataset.scrub;
      voice.textContent = '';
    }
    const nearest = (e) => {
      const x = e.clientX - $('.chart-svg', chart).getBoundingClientRect().left;
      const far = ticksOf().map((t) => Math.abs(+t.getAttribute('x') - x));
      show(far.indexOf(Math.min(...far)));
    };
    const letGo = () => { touch = null; clearTimeout(timer); timer = setTimeout(leave, 2500); };

    const on = (type, fn) => plotBox.addEventListener(type, fn, { signal: bus.signal });
    on('pointerdown', (e) => { if (finger(e)) touch = { x: e.clientX, y: e.clientY, drag: false }; });
    on('pointermove', (e) => {
      if (!finger(e)) return nearest(e);
      if (!touch) return;
      const dx = Math.abs(e.clientX - touch.x);
      if (dx > 6 && dx > Math.abs(e.clientY - touch.y)) touch.drag = true;
      if (touch.drag) nearest(e);
    });
    on('pointerup', (e) => { if (finger(e) && touch) { nearest(e); letGo(); } });
    // The browser took the finger for a vertical scroll.
    on('pointercancel', () => { if (at !== null) letGo(); touch = null; });
    on('pointerleave', (e) => { if (!finger(e)) leave(); });
    on('blur', leave);
    on('keydown', (e) => {
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      const last = rows.length - 1;
      const to = { ArrowRight: at === null ? 0 : Math.min(last, at + 1), ArrowLeft: at === null ? last : Math.max(0, at - 1), Home: 0, End: last }[e.key];
      if (e.key === 'Escape' && at !== null) { e.preventDefault(); leave(); }
      if (to === undefined) return;
      e.preventDefault();
      show(to);
    });
    plotBox.tabIndex = 0;
    plotBox.setAttribute('role', 'group');
    const claim = $('.claim', chart.closest('.figure') ?? chart);
    if (claim) plotBox.setAttribute('aria-label', claim.textContent);
    scrubs.set(chart, () => {
      leave();
      for (const name of ['tabindex', 'role', 'aria-label']) plotBox.removeAttribute(name);
    });
    chart.leaveScrub = leave;
  }

  /** The draw is over: the reader took the chart, or it drew again. */
  const endDraw = (chart) => { for (const move of [...running]) if (move.chart === chart) move.end(); };
  function redrawn(e) {
    const chart = e.target, entry = waiting.get(chart);
    chart.leaveScrub?.();
    endDraw(chart);
    if (!entry) return;
    // It still waits: arm the new marks.
    entry.move.end();
    entry.move = plot(chart, 0).wait();
  }

  /* 6. The reading route */

  function route() {
    const line = hidden(h('div', 'm-route'));
    document.body.append(line);
    let frame = 0;
    const draw = () => {
      frame = 0;
      const room = root.scrollHeight - innerHeight;
      line.hidden = root.scrollHeight < innerHeight * 1.5;
      // A clip, not scaleX: a scale would stretch the dashes.
      line.style.clipPath = `inset(0 ${(100 - (100 * Math.min(1, Math.max(0, scrollY / room || 0)))).toFixed(2)}% 0 0)`;
    };
    const ask = () => { frame ||= requestAnimationFrame(draw); };
    for (const type of ['scroll', 'resize']) addEventListener(type, ask, { passive: true, signal: bus.signal });
    draw();
  }

  /* 7. On, off and the clock */

  function enable() {
    const active = LEVELS.indexOf(asked) > 0;
    level = !active ? 'off' : calm.matches ? 'still' : asked;
    rank = LEVELS.indexOf(level);
    if (!active) return void delete root.dataset.motion;
    root.dataset.motion = level;
    if (speed !== 1) root.style.setProperty('--m-scale', 1 / speed);
    readTokens();
    bus = new AbortController();
    const on = (target, type, fn, more) => target.addEventListener(type, fn, { signal: bus.signal, ...more });

    voice = h('div', 'vh');
    voice.setAttribute('aria-live', 'polite');
    voice.style.top = 0;
    document.body.append(voice);
    $$('.chart').forEach(bindScrub);
    on(document, 'pieces:draw', redrawn);
    // A tap outside a chart ends its scrub.
    on(document, 'pointerdown', (e) => { for (const chart of scrubs.keys()) if (!chart.contains(e.target)) chart.leaveScrub(); }, { passive: true });
    on(window, 'beforeprint', finish);
    if (rank < 2) return;

    // iOS applies :active only when the page listens for touches.
    on(document, 'touchstart', () => {}, { passive: true });
    on(document, 'click', (e) => {
      const summary = e.target.closest?.('summary');
      if (e.defaultPrevented || !summary?.parentElement.matches('.row details, details.payload')) return;
      e.preventDefault();
      fold(summary.parentElement);
    });
    learn();
    watch = new MutationObserver(changed);
    watch.observe(document.body, { subtree: true, childList: true, characterData: true, attributeOldValue: true, attributeFilter: ['aria-selected', 'aria-pressed', 'hidden'] });
    if (!draws()) return;
    eye = new IntersectionObserver(look, { threshold: [0, 0.12, 0.35] });
    if (lively() && !root.hasAttribute('data-embedded')) route();
  }
  function disable() {
    if (!bus) return;
    finish();
    bus.abort();
    watch?.disconnect();
    eye?.disconnect();
    scrubs.forEach((free) => free());
    scrubs.clear();
    voice.remove();
    $('.m-route')?.remove();
    unstyle(root, '--m-scale');
    bus = watch = eye = null;
  }
  function set(next) {
    disable();
    asked = next;
    enable();
    stage = 'none';
  }

  /** All animations but the undo countdown. */
  const timeline = () => document.getAnimations().filter((a) => a.timeline === document.timeline && !clocks.has(a));

  function finish() {
    clearTimeout(late);
    if (stage !== 'none') stage = 'gone';
    for (const el of waiting.keys()) seen.add(el);
    endAll();
    for (const a of timeline()) if (a.effect.getComputedTiming().endTime !== Infinity) a.finish();
    return Promise.resolve();
  }
  function seek(ms) {
    if (draws() && !running.size && !sought) replay();
    for (const [el, { share }] of [...waiting]) if (inView(el, share)) { sought = false; start(el); }
    sought = true;
    for (const move of running) clearTimeout(move.dog);
    const still = new Set([...waiting.values()].flatMap(({ move }) => move.anims));
    for (const a of document.getAnimations()) {
      if (still.has(a) || a.timeline !== document.timeline) continue;
      a.pause();
      a.currentTime = ms;
    }
  }
  function rate(x) {
    if (!(x > 0) || x === speed) return;
    const times = x / speed;
    speed = x;
    if (rank < 2) return;
    // A CSS animation outside a move follows --m-scale by itself.
    for (const a of timeline()) if (!(a instanceof CSSAnimation) || a.animationName.startsWith('draw-')) a.updatePlaybackRate(a.playbackRate * times);
    root.style.setProperty('--m-scale', 1 / x);
    if (x === 1) unstyle(root, '--m-scale');
    if (!sought) for (const move of running) move.guard();
  }

  const Motion = {
    get level() { return level; },
    get done() { return (async () => { while (running.size) await Promise.all([...running].map((m) => m.done)); })(); },
    set, rate, arrive, replay, finish, seek, change,
  };
  window.Motion = Motion;

  enable();
  calm.addEventListener('change', () => { if (asked && asked !== 'off') set(asked); });
  // The fonts can be ready before this script runs: then the page shows now.
  if (root.dataset.fonts === 'wait') document.addEventListener('pieces:show', shown, { once: true });
  else shown();
})();
