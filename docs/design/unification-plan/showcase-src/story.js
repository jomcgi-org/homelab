/* Story: the script of the story piece. It runs after pieces.js and motion.js
   on a page that holds a .story. HOOKS.md "Story" is its contract.

   The reader's scroll selects one step. The script writes the state of that
   step on the marks as attributes and one number, and story.css moves them.
   So there is no queue: the browser takes each mark on from where it is. */
(() => {
  'use strict';
  const root = document.documentElement;
  const $ = (sel, el = document) => el.querySelector(sel);
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];
  const clamp = (lo, v, hi) => Math.max(lo, Math.min(v, hi));
  const NS = 'http://www.w3.org/2000/svg';

  const wide = matchMedia('(min-width: 1000px)');
  /** The figure takes this share of the window at most. */
  const share = () => (wide.matches ? 0.7 : 0.44);
  /** The reading line, as a share of the room under the figure or, beside a
      figure, of the window. */
  const LINE = 0.4, LINE_WIDE = 0.45;
  /** A window lower than this has no room for a figure and a step. */
  const LOWEST = 480;

  /* 1. The marks of a figure */

  /** Each part that a step can change, with what it stands for: its row, its
      series, or its name in data-without. */
  function readMarks(scene) {
    const { chart, rows, names, focal } = scene;
    const svg = $('.chart-svg', chart), type = chart.dataset.type;
    const all = (sel) => $$(sel, svg);
    const parts = [];
    const add = (el, part) => {
      if (!el) return;
      const tag = el.previousElementSibling;
      for (const e of tag?.matches('.label-tag') ? [el, tag] : [el]) {
        if (part.s != null) e.style.setProperty('--s', part.s);
        if (part.i) e.style.setProperty('--i', part.i);
        if (part.reach) e.style.setProperty('--reach', part.reach.toFixed(3));
        parts.push({ el: e, ...part });
      }
    };
    const n = rows.length, count = names.length;
    /** The value of a row that the kit does not print, for a focus on it. */
    const print = (row, k, attrs) => {
      const el = document.createElementNS(NS, 'text');
      for (const [name, v] of Object.entries({ class: 'value', 'data-role': k === focal ? 'focal' : 'comparison', ...attrs })) el.setAttribute(name, v);
      el.textContent = rows[row].texts[k];
      $('.chart-text', svg).append(el);
      // Where a label stands already, the text of the step has the value.
      const a = el.getBBox();
      if (all('.series-label, .leader, .note').every((e) => { const b = e.getBBox(); return a.x > b.x + b.width || b.x > a.x + a.width || a.y > b.y + b.height || b.y > a.y + a.height; })) return el;
      el.remove();
    };

    if (type === 'line') {
      const place = (row) => (row / (n - 1)).toFixed(4);
      const points = all('.point:not(.endpoint-disc)');
      all('.series-line').forEach((el, k) => add(el, { k }));
      points.forEach((el, i) => add(el, { k: Math.floor(i / n), row: i % n, mark: true, s: place(i % n) }));
      all('.endpoint-disc, .endpoint-box').forEach((el) => add(el, { k: focal, s: 1 }));
      add($('.endpoint-label', svg), { k: focal, row: n - 1, label: true, s: 1 });
      add($('.value', svg), { k: focal, row: 0, label: true });
      const at = place(Math.max(0, rows.findIndex((r) => r.name === scene.table.dataset.noteAt)));
      all('.note, .leader').forEach((el) => add(el, { part: 'note', s: at }));
      all('.target, .target-label').forEach((el) => add(el, { part: 'target' }));
      // A value for a row in focus, and for a row where the pen stops.
      for (const row of new Set([...scene.focused, ...scene.ends])) {
        const b = points[focal * n + row]?.getBBox();
        if (!b || row === 0 || row === n - 1) continue;
        // On the side of the point that the line leaves free.
        const falls = points[focal * n + row - 1].getBBox().y < b.y;
        add(print(row, focal, { x: b.x + b.width / 2 + (falls ? 6 : -6), y: b.y - 5, 'text-anchor': falls ? 'start' : 'end' }), { k: focal, row, label: true, extra: true, end: scene.ends.includes(row), s: place(row) });
      }
    } else {
      const bars = all('.bar:not([data-role="both"])'), values = all('.value');
      bars.forEach((el, i) => add(el, { row: Math.floor(i / count), k: i % count, i: Math.floor(i / count), mark: true }));
      // The part that two bars share is there only with both of them.
      all('.bar[data-role="both"]').forEach((el, row) => add(el, { row, k: -1, i: row, mark: true }));
      values.forEach((el, row) => add(el, { row, k: focal, i: row, label: true }));
      if (count > 1) {
        // A series label stands on a leader over one bar, so it goes with it.
        const ticks = all('.tick[data-axis="category"]').map((t) => +t.getAttribute('x'));
        const labels = all('.series-label');
        all('.leader').forEach((el, j) => {
          const far = ticks.map((x) => Math.abs(x - el.getAttribute('x1')));
          const row = far.indexOf(Math.min(...far)), k = el.dataset.role === 'focal' ? focal : 1 - focal;
          const b = bars[row * count + k].getBBox(), from = +el.getAttribute('y1');
          add(el, { row, k, i: row, reach: k === focal && (b.y - 3 - from) / (el.getAttribute('y2') - from) });
          add(labels[j], { row, k, i: row });
        });
        for (const row of scene.focused) {
          const [own, other] = [focal, 1 - focal].map((k) => bars[row * count + k].getBBox());
          // Over its bar, but clear of a taller bar beside it.
          const left = other.x < own.x, covered = own.y < other.y;
          const x = !covered ? other.x + other.width / 2 : left ? own.x - 2 : own.x + own.width + 2;
          add(print(row, 1 - focal, { x, y: other.y - 6, 'text-anchor': !covered ? 'middle' : left ? 'end' : 'start' }), { row, k: 1 - focal, label: true, extra: true });
        }
      }
    }
    scene.svg = svg;
    scene.parts = parts;
  }

  /** Writes the state of one step on the marks. */
  function show(scene, step) {
    const { rows, names, svg } = scene;
    const { upto, series, focus, without = '' } = step.dataset;
    const row = (name) => rows.findIndex((r) => r.name === name);
    const last = row(upto) < 0 ? rows.length - 1 : row(upto), eye = row(focus);
    const gone = without.split(/\s+/), only = names.indexOf(series);
    const line = scene.chart.dataset.type === 'line';
    if (line) svg.style.setProperty('--story-pen', (last / (rows.length - 1)).toFixed(4));
    let partial = last < rows.length - 1;
    for (const p of scene.parts) {
      const other = eye >= 0 && p.row !== eye;
      const absent = gone.includes(p.part) || (only >= 0 && p.k != null && p.k !== only) || (!line && p.row > last);
      p.el.toggleAttribute('data-off', absent);
      if (p.mark) p.el.toggleAttribute('data-dim', other);
      if (p.reach) p.el.toggleAttribute('data-reach', other);
      if (p.label) p.el.toggleAttribute('data-mute', p.extra ? eye !== p.row && !(p.end && p.row === row(upto)) : other);
      partial ||= absent;
    }
    // A reader reads values from the whole figure only.
    scene.chart.toggleAttribute('data-partial', partial);
    scene.step = step;
  }

  /** New marks, or a story that starts: the state is there at once. */
  function bind(scene) {
    readMarks(scene);
    scene.svg.setAttribute('data-cut', '');
    show(scene, scene.step ?? scene.steps[0]);
    scene.svg.getBoundingClientRect();
    scene.svg.removeAttribute('data-cut');
  }
  function free(scene) {
    for (const p of scene.parts ?? []) for (const name of ['data-off', 'data-dim', 'data-mute', 'data-reach']) p.el.removeAttribute(name);
    scene.chart.removeAttribute('data-partial');
    scene.parts = scene.step = null;
  }

  /* 2. One story */

  function start(story) {
    const scenes = $$('.scene', story).map((el) => {
      const figure = $('.scene-figure', el), steps = $$('.scene-steps > li', el);
      const chart = $('.chart', figure), table = chart && $('.chart-table table', chart);
      if (!table || !steps.length) return null;
      // What stays in place on a phone: the claim and the chart.
      const pin = document.createElement('div');
      pin.className = 'scene-pin';
      figure.prepend(pin);
      pin.append(...[$('.claim', figure), chart].filter(Boolean));
      const names = $$('thead th', table).slice(1).map((th) => th.textContent.trim());
      const rows = $$('tbody tr', table).map((tr) => {
        const [name, ...texts] = [...tr.cells].map((c) => c.textContent.trim());
        return { name, texts };
      });
      const named = (key) => [...new Set(steps.map((s) => rows.findIndex((r) => r.name === s.dataset[key])))].filter((i) => i >= 0);
      return { el, figure, pin, chart, table, steps, names, rows, focused: named('focus'), ends: named('upto'), focal: Math.max(0, names.indexOf(table.dataset.focal)) };
    }).filter(Boolean);
    const steps = scenes.flatMap((scene) => scene.steps.map((el) => ({ el, scene })));
    if (!steps.length) return;

    let live = false, height = 0, width = 0, now = null, frame = 0;

    /** The height of the window. A phone hides and shows its bars during a
        scroll: a small change of the height alone is no new window. */
    function measure() {
      const same = innerWidth === width && !wide.matches && Math.abs(innerHeight / height - 1) < 0.2;
      if (!same) height = innerHeight;
      width = innerWidth;
    }

    /** Gives each chart the height that its figure may take, and draws it. */
    function fit() {
      story.style.setProperty('--story-h', `${height}px`);
      for (const scene of scenes) {
        const { el, chart, rows } = scene;
        const svg = $('.chart-svg', chart), box = wide.matches ? scene.figure : scene.pin;
        const rest = box.offsetHeight - svg.getBoundingClientRect().height;
        const room = clamp(120, Math.floor(height * share() - rest), wide.matches ? 400 : 320);
        const set = { '--chart-height': room };
        if (chart.dataset.type === 'hbars') {
          const row = clamp(22, Math.floor((room - 4) / rows.length), 44);
          Object.assign(set, { '--chart-row-size': row, '--chart-bar-size': Math.min(20, Math.round(row * 0.56)) });
        }
        const text = JSON.stringify(set);
        if (scene.size !== text) {
          scene.size = text;
          for (const [name, v] of Object.entries(set)) el.style.setProperty(name, v);
          chart.redraw();
        }
        el.style.setProperty('--story-pin', `${scene.pin.offsetHeight}px`);
      }
    }

    /** The last step whose top passed the reading line. */
    function read() {
      frame = 0;
      if (!live) return;
      const end = scrollY + innerHeight >= root.scrollHeight - 2;
      const passed = ({ el, scene }) => {
        const pin = scene.pin.offsetHeight;
        const line = wide.matches ? height * LINE_WIDE : pin + (innerHeight - pin) * LINE;
        const top = el.getBoundingClientRect().top;
        return top <= line || (end && top < innerHeight);
      };
      const at = steps.findLastIndex(passed);
      for (const scene of scenes) {
        const step = steps.slice(0, at + 1).findLast((s) => s.scene === scene)?.el ?? scene.steps[0];
        if (step === scene.step) continue;
        scene.chart.leaveScrub?.();
        show(scene, step);
      }
      if (at === now) return;
      now = at;
      steps.forEach(({ el }, i) => {
        el.dataset.state = i < at ? 'done' : i === at ? 'now' : 'next';
        if (i === at) el.setAttribute('aria-current', 'step');
        else el.removeAttribute('aria-current');
      });
    }
    const ask = () => { frame ||= requestAnimationFrame(read); };

    function on() {
      live = true;
      story.dataset.live = '';
      fit();
      for (const scene of scenes) if (!scene.parts) bind(scene);
      read();
    }
    function off() {
      live = false;
      now = null;
      delete story.dataset.live;
      story.style.removeProperty('--story-h');
      for (const { el } of steps) {
        delete el.dataset.state;
        el.removeAttribute('aria-current');
      }
      for (const scene of scenes) {
        free(scene);
        scene.size = '';
        for (const name of ['--chart-height', '--chart-row-size', '--chart-bar-size', '--story-pin']) scene.el.style.removeProperty(name);
        scene.chart.redraw();
      }
    }
    /** A tall frame has no window of its own, and a low one has no room. */
    function check() {
      measure();
      const can = !root.hasAttribute('data-embedded') && height >= LOWEST;
      if (can === live) { if (live) { fit(); read(); } } else if (can) on();
      else off();
    }

    story.addEventListener('pieces:draw', (e) => {
      const scene = scenes.find((s) => s.chart === e.target);
      if (live && scene) bind(scene);
    });
    addEventListener('scroll', ask, { passive: true });
    addEventListener('resize', check);
    new MutationObserver(check).observe(root, { attributes: true, attributeFilter: ['data-embedded'] });
    // The claim can wrap in another way when the fonts are ready.
    document.addEventListener('pieces:show', check);
    check();
  }

  $$('.story').forEach(start);
})();
