#!/usr/bin/env node
// Films one move of the motion layer as a strip of frames. Motion.seek()
// stops the page at each time, so a strip is the same on every machine.
//   node film.mjs report plotted                  the arrival, at 390 px, light
//   node film.mjs report plotted --at chart       the first chart draws
//   node film.mjs console plotted --at tabs --theme dark --width 1360
//   node film.mjs story plotted --at step --n 4   the change into step 4
//   node film.mjs --sheet open                    a row grows into its sheet
//        open | close | drag, on the console page at the quiet level
//   node film.mjs real-work --sheet open --row HOME-1244
//        the same on another page with rows: name the row
//   --at arrive | chart | route | tabs | unfold | dispatch | scrub
//        and on the story page: step | scene | steps
//        scene: the scroll from one scene to the next, --n 2 for the second.
//        steps: each step at rest, in one strip
//        and on the chart sheet: table, the bars grow and then a sort runs
//   node film.mjs real-grid --at draw   the unit plot draws. --at drag: a finger
//        reads it, with its answer. --units open gives the marks of state C
//        In the dense form (state D): --at pan, a finger pulls the grid to its
//        oldest end, then Newer. --at nudge, a tap on the first screen of a
//        window of 643 px brings its answer into the window
//        --at thread: a tap holds a square, its lines draw, a button of the row
//        holds the next item, and a tap on its square releases it
//   node film.mjs --state load      the console fills at the quiet level. With
//        states-report plotted, its first chart fills. --state retry: a press
//        on Try again. --state offline: the line at the top edge of the window,
//        then the connection comes back
//   --rows "4 5 6"                with --at scrub: these rows, in this order
//   --density dense               the dense form of the chart sheet
//   --marks "marker overprint"    sets data-marks on the root
//   --n 2         the second chart or route of the page
//   --direction   another direction; the default is survey
// It writes ../evidence/motion-<page>-<level>-<at>.webp, with the theme, the
// width and --n in the name if they are not the default. A sheet strip is
// ../evidence/motion-sheet-<open, close or drag>.webp, or motion-real-sheet-...
// for the page real-work. The unit plot writes motion-real-grid-draw.webp and
// motion-real-grid-scrub.webp, -pan.webp, -nudge.webp and -thread.webp. A film
// of the states writes motion-states-<state>.webp. Build first.
import { createRequire } from 'node:module';
import { mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { clockwork } from './clockwork.mjs';

const ROOT = path.dirname(fileURLToPath(import.meta.url));
const EVIDENCE = path.join(ROOT, '..', 'evidence');
const TIMES = [0, 60, 120, 200, 320, 480, 700, 1000];
const LIMIT = 400_000;

const words = [], options = { theme: 'light', width: '390', at: 'arrive', n: '1', direction: 'survey' };
const args = process.argv.slice(2);
while (args.length) {
  const a = args.shift();
  if (a.startsWith('--')) options[a.slice(2)] = args.shift();
  else words.push(a);
}
const [page = options.state ? 'states-console' : options.sheet ? 'console' : 'report', level = options.sheet || options.state ? 'quiet' : 'plotted'] = words;
if (options.sheet && !['open', 'close', 'drag'].includes(options.sheet)) throw new Error('--sheet takes open, close or drag');
// Two films are of state D, so their names do not say so.
const dense = ['pan', 'nudge'].includes(options.at) ? 'dense' : options.density;
const { theme, at, direction } = options, width = +options.width, nth = +options.n - 1;

const browserRoot = process.env.SHOWCASE_BROWSER_ROOT;
if (!browserRoot) throw new Error('set SHOWCASE_BROWSER_ROOT; see HOOKS.md "Build and verify"');
const require = createRequire(path.join(browserRoot, 'package.json'));
const puppeteer = require('puppeteer-core');
const chromium = require('@sparticuz/chromium');
const c = chromium.default ?? chromium;
const browser = await puppeteer.launch({ args: c.args, executablePath: await c.executablePath(), headless: 'shell' });

try {
  const phone = width < 760, height = at === 'nudge' ? 643 : phone ? 844 : 900;
  const tab = await browser.newPage();
  tab.on('pageerror', (e) => { throw e; });
  await tab.setViewport({ width, height, isMobile: phone, hasTouch: phone, deviceScaleFactor: 1 });
  // The undo time and the acknowledgement are real timers: a film stops them.
  if (at === 'dispatch') await tab.evaluateOnNewDocument(() => {
    for (const name of ['setTimeout', 'setInterval']) {
      const real = window[name].bind(window);
      window[name] = (fn, ms, ...more) => real((...a) => window.filmed || fn(...a), ms, ...more);
    }
  });
  // The chart sheet and the unit plot have the marks and the colours of their round.
  if (page === 'charts' || page === 'real-grid') await tab.evaluateOnNewDocument((all) => {
    new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); for (const [k, v] of Object.entries(all)) document.documentElement.setAttribute(k, v); } }).observe(document, { childList: true });
  }, { 'data-marks': 'marker overprint', 'data-colours': 'project', ...(page === 'real-grid' && { 'data-colourway': 'eosine' }), ...(dense && { 'data-density': dense }), ...(options.units && { 'data-units': options.units }) });
  if (options.marks) await tab.evaluateOnNewDocument((marks) => {
    new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); document.documentElement.dataset.marks = marks; } }).observe(document, { childList: true });
  }, options.marks);
  if (options.sheet) await tab.evaluateOnNewDocument((all) => {
    new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); for (const [k, v] of Object.entries(all)) document.documentElement.setAttribute(k, v); } }).observe(document, { childList: true });
    // A move that starts while the film holds it stands at its first frame.
    const animate = Element.prototype.animate;
    window.held = [];
    Element.prototype.animate = function (...args) { const a = animate.apply(this, args); if (window.hold) { a.pause(); a.currentTime = 0; window.held.push(a); } return a; };
  }, { 'data-rows': 'sheet', 'data-marks': options.marks ?? 'marker overprint', 'data-colours': 'project', ...(page === 'real-work' && { 'data-density': 'dense' }) });
  if (options.state) await tab.evaluateOnNewDocument(clockwork);
  const query = options.state ? `?motion=${level}&theme=${theme}&case=${{ load: 'loads', retry: 'failed', offline: 'offline' }[options.state]}` : `?motion=${level}&theme=${theme}${at === 'arrive' ? '&hold=1' : ''}`;
  await tab.goto(`${pathToFileURL(path.join(ROOT, 'dist', `${direction}-${page}.html`))}${query}`, { waitUntil: 'load' });
  await tab.evaluate(() => document.fonts.ready);

  const target = { chart: '.chart', route: 'ol.steps, ol.timeline', tabs: '.tabs', unfold: '[role=tabpanel]:not([hidden]) .row, .payload', dispatch: '.actionbar', scrub: '.chart', draw: '.chart[data-type=units]', drag: '.chart[data-type=units]', pan: '.chart[data-type=units]', thread: '.chart[data-type=units]', table: '.table[data-bars]' }[at];
  if (target) {
    await tab.evaluate(async (sel, i) => {
      Motion.finish();
      const el = document.querySelectorAll(sel)[i];
      el.scrollIntoView({ block: 'center', behavior: 'instant' });
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      Motion.finish();
    }, target, nth);
  }
  // A press starts its move in the same task, so stop the clock right after.
  const press = { tabs: '#tab-merged', unfold: '[role=tabpanel]:not([hidden]) .row summary, .payload summary', dispatch: '.actionbar .btn.primary' }[at];
  if (press) await tab.evaluate(async (sel, i) => { window.filmed = true; document.querySelectorAll(sel)[i].click(); await null; await null; Motion.seek(0); }, press, nth);

  const shots = [];
  const shoot = async (label) => shots.push({ label, data: await tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64' }) });
  if (options.state) {
    // The clock of the page stands still between two pictures.
    await tab.waitForFunction(() => !document.documentElement.dataset.fonts, { polling: 20 });
    const to = async (ms, label = `${ms} ms`) => { await tab.evaluate((t) => clockwork.run(t - clockwork.now), ms); await shoot(label); };
    const see = (sel, block) => tab.evaluate(async (s, b) => { document.querySelector(s).scrollIntoView({ block: b, behavior: 'instant' }); await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))); }, sel, block);
    if (options.state === 'load' && level === 'plotted') {
      await see('.numbers', 'start');
      for (const ms of [250, 380, 460, 900, 1060, 1200, 1450, 1800]) await to(ms);
    } else if (options.state === 'load') {
      await see('.stats', 'start');
      for (const ms of [100, 300, 460, 1180, 1280, 1420, 2680, 2900]) await to(ms);
    } else if (options.state === 'retry') {
      await see('[data-part="trend"]', 'center');
      await to(1600, 'did not load');
      const spot = await tab.$eval('[data-part="trend"] .fail button', (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
      await (phone ? tab.touchscreen.tap(...spot) : tab.mouse.click(...spot));
      for (const [ms, label] of [[0, 'the press'], [200], [420], [1190], [1240], [1320], [1500]]) await to(1600 + ms, label ? `${label}, 0 ms` : `${ms} ms`);
    } else {
      await to(1000, 'the top of the page');
      await see('[role=tabpanel]:not([hidden]) .row:nth-child(3)', 'center');
      await to(1100, 'scrolled to the rows');
      await tab.evaluate(() => window.Pieces.setConnection('live'));
      // The line says Live at the top edge for 2 s, then goes back to its place.
      for (const ms of [0, 400, 1900, 2100]) await to(1100 + ms, ms ? `${ms} ms` : 'the connection is back, 0 ms');
      await tab.evaluate(() => scrollTo({ top: 0, behavior: 'instant' }));
      await to(3400, 'the top again');
    }
  } else if (options.sheet) {
    const calm = () => tab.waitForFunction(() => !document.querySelector('.sheet-ghost') && document.getAnimations().every((a) => a.playState !== 'running'), { polling: 50 });
    // A real tap or click: a press by script turns the focus rings on.
    const click = async (sel) => {
      const at = await tab.$eval(sel, (e) => { const b = e.getBoundingClientRect(); return [b.left + b.width / 2, b.top + b.height / 2]; });
      await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at));
      await tab.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    };
    /** Films the held moves at these times, then lets them end. */
    const run = async (times, word = '') => {
      for (const ms of times) {
        await tab.evaluate((t) => { for (const a of window.held) a.currentTime = t; }, ms);
        await shoot(`${word}${ms} ms`);
      }
      await tab.evaluate(() => { window.hold = false; for (const a of window.held.splice(0)) if (a.playState !== 'idle') a.finish(); });
      await calm();
    };
    const row = options.row ? `.row[data-id="${options.row}"] summary` : '#panel-running .row:nth-child(4) summary';
    // The row can be in another tab.
    if (options.row) await tab.$eval(row, (e) => document.getElementById(e.closest('[role="tabpanel"]').getAttribute('aria-labelledby')).click());
    await tab.$eval(row, (e) => e.scrollIntoView({ block: 'center', behavior: 'instant' }));
    await calm();
    if (options.sheet === 'open') {
      await shoot('the list');
      await tab.evaluate(() => { window.hold = true; });
      await click(row);
      await run([0, 40, 80, 120, 160, 240]);
      await shoot('at rest');
    } else {
      await click(row);
      await calm();
      await shoot('at rest');
      if (options.sheet === 'close') {
        await tab.evaluate(() => { window.hold = true; });
        await click('.sheet-back');
        await run([0, 30, 60, 100, 150, 190]);
      } else {
        const [x, y] = [240, 30];
        await tab.touchscreen.touchStart(x, y);
        for (let by = 6; by <= 330; by += 6) {
          await tab.touchscreen.touchMove(x, y + by);
          if ([90, 210, 330].includes(by)) await shoot(`finger down ${by} px`);
        }
        await new Promise((done) => setTimeout(done, 150));
        await tab.evaluate(() => { window.hold = true; });
        await tab.touchscreen.touchEnd();
        await tab.waitForFunction(() => window.held.length);
        await run([40, 80, 140], 'let go, ');
      }
      await shoot('the list');
    }
  } else if (at === 'scrub' && options.rows) {
    await tab.evaluate((i) => document.querySelectorAll('.chart-plot')[i].focus(), nth);
    for (const row of options.rows.split(' ').map(Number)) {
      await tab.keyboard.press('Home');
      for (let i = 1; i < row; i++) await tab.keyboard.press('ArrowRight');
      await new Promise((r) => setTimeout(r, 300));
      await shoot(await tab.evaluate(() => [...document.querySelectorAll('body > [aria-live]')].map((e) => e.textContent).join('').slice(0, 34)));
    }
  } else if (at === 'drag') {
    const spots = await tab.evaluate(() => {
      const { left, top } = document.querySelector('.chart[data-type=units] .chart-svg').getBoundingClientRect();
      return [[2, 9], [9, 10], [15, 10], [22, 11], [29, 11], [36, 12], [41, 13]].map(([c, r]) => [left + c * 8 + 4, top + r * 8 + 4]);
    });
    await shoot('before a touch');
    for (const [i, spot] of spots.entries()) {
      await (i ? tab.touchscreen.touchMove(...spot) : tab.touchscreen.touchStart(...spot));
      await new Promise((r) => setTimeout(r, 120));
      if (i && i < 6) await shoot(`finger at ${Math.round(spot[0])}, ${Math.round(spot[1])}`);
    }
    await tab.touchscreen.touchEnd();
    await new Promise((r) => setTimeout(r, 400));
    await shoot('the finger lifts');
    await tab.$eval('.unit-key button', (e) => e.click());
    await shoot('a press on the key');
  } else if (at === 'pan') {
    const spot = (sel) => tab.$eval(sel, (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2, r.left]; });
    const [, y, left] = await spot('.unit-view'), wait = (ms) => new Promise((r) => setTimeout(r, ms));
    await shoot('as it opens');
    await tab.touchscreen.touchStart(left + 40, y);
    for (let by = 5; by <= 280; by += 5) {
      await tab.touchscreen.touchMove(left + 40 + by, y);
      await wait(16);
      if ([70, 140, 210].includes(by)) { await wait(120); await shoot(`finger down, ${by} px`); }
    }
    await wait(150);
    await tab.touchscreen.touchEnd();
    await wait(400);
    await shoot('the oldest end');
    await tab.touchscreen.tap(left + 5 + 9 * 7 + 3, y);
    await wait(500);
    await shoot('a tap there');
    await tab.touchscreen.tap(...(await spot('.unit-row button:last-child')).slice(0, 2));
    await wait(900);
    await shoot('a press on Newer');
  } else if (at === 'thread') {
    // The clock stops in the task of each press, right after the kit.
    await tab.evaluate(() => { window.stop = false; addEventListener('click', () => { if (window.stop) Motion.seek(0); }); });
    const middle = (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; };
    /** A tap, its moves at these times, and the end. */
    const press = async (spot, times, word) => {
      await tab.evaluate(() => { window.stop = true; });
      await tab.touchscreen.tap(...spot);
      for (const ms of times) { await tab.evaluate((t) => { window.stop = false; Motion.seek(t); }, ms); await shoot(`${word}, ${ms} ms`); }
      await tab.evaluate(() => Motion.finish());
      await shoot(`${word}, at rest`);
    };
    /** The one ring of the held square. */
    const ring = () => tab.$eval('.unit-now', middle);
    // An item of the first screen with three links or more on each side.
    const [key, spot] = await tab.evaluate(() => {
      const { units } = document.querySelector('.chart[data-type=units]'), i = units.items.findIndex(({ links }, k) => k > 300 && [...links].filter((j) => j < k).length > 2 && [...links].filter((j) => j > k).length > 2);
      units.show(i);
      const r = document.querySelector('.unit-now').getBoundingClientRect();
      units.show(-1);
      return [units.items[i].key, [r.left + r.width / 2, r.top + r.height / 2]];
    });
    await shoot('before a tap');
    await press(spot, [0, 60, 120, 180], `a tap on ${key}`);
    const next = await tab.$$eval('.unit-links button', (all) => { const e = all.find((b) => { const r = b.getBoundingClientRect(); return r.left > 16 && r.right < innerWidth - 16; }), r = e.getBoundingClientRect(); return [e.textContent, [r.left + r.width / 2, r.top + r.height / 2]]; });
    await press(next[1], [0, 120], `a press on ${next[0]}`);
    await press(await ring(), [0, 60], 'a tap on it');
  } else if (at === 'nudge') {
    // The browser moves the page on its own clock. The film shows the start and
    // the end as they are, and two places of the way between them.
    await tab.evaluate(() => Motion.finish());
    const spot = await tab.$eval('.unit-view', (e) => { const r = e.getBoundingClientRect(); return [r.left + 5 + 30 * 7 + 3, r.top + 5 + 6 * 7 + 3]; }), wait = (ms) => new Promise((r) => setTimeout(r, ms));
    await wait(200);
    await shoot('before a tap');
    await tab.touchscreen.tap(...spot);
    await wait(900);
    const to = await tab.evaluate(() => scrollY);
    for (const part of [1, 2, 3]) {
      const y = Math.round((to * part) / 3);
      await tab.evaluate((top) => scrollTo({ top, behavior: 'instant' }), y);
      await wait(100);
      await shoot(part < 3 ? `the page moves, ${y} px` : `at rest, ${y} px`);
    }
    await tab.touchscreen.tap(spot[0] + 12 * 7, spot[1] - to + 14);
    await wait(700);
    await shoot(`the next tap moves it ${await tab.evaluate(() => scrollY) - to} px`);
  } else if (at === 'draw') {
    for (const ms of [0, 100, 200, 300, 420, 540, 640, 1000]) { await tab.evaluate((t) => Motion.seek(t), ms); await shoot(`${ms} ms`); }
  } else if (at === 'table') {
    for (const ms of [0, 120, 240, 640]) { await tab.evaluate((t) => Motion.seek(t), ms); await shoot(`${ms} ms`); }
    await tab.evaluate(async () => { Motion.finish(); document.querySelectorAll('.table[data-bars] .sort')[1].click(); await null; await null; Motion.seek(0); });
    for (const ms of [0, 60, 120, 200]) { await tab.evaluate((t) => Motion.seek(t), ms); await shoot(`sort, ${ms} ms`); }
  } else if (at === 'scrub') {
    await tab.evaluate((i) => document.querySelectorAll('.chart-plot')[i].focus(), nth);
    for (const key of ['Home', 'ArrowRight', 'ArrowRight', 'End']) {
      await tab.keyboard.press(key);
      await new Promise((r) => setTimeout(r, 300));
      await shoot(key);
    }
  } else if (['step', 'scene', 'steps'].includes(at)) {
    /* A story moves with the scroll. go() finds the scroll at which a step
       becomes the current one, and rest() ends the moves there. */
    await tab.evaluate(async () => {
      const frame = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      const steps = [...document.querySelectorAll('.scene-steps > li')];
      const now = () => steps.findIndex((li) => li.getAttribute('aria-current')) + 1;
      window.rest = async (y) => { scrollTo({ top: y, behavior: 'instant' }); await frame(); await Motion.finish(); await frame(); };
      window.go = async (n) => {
        let lo = 0, hi = document.documentElement.scrollHeight;
        while (hi - lo > 1) { const mid = (lo + hi) >> 1; await rest(mid); if (now() < n) lo = mid; else hi = mid; }
        return hi;
      };
      await Motion.finish();
    });
    if (at === 'steps') {
      for (let n = 1; n <= await tab.$$eval('.scene-steps > li', (all) => all.length); n++) {
        await tab.evaluate(async (i) => rest(await go(i) + 8), n);
        await shoot(`step ${n}`);
      }
    } else if (at === 'scene') {
      const [from, to] = await tab.evaluate(async (i) => {
        const scenes = [...document.querySelectorAll('.scene')], first = scenes.slice(0, i + 1).reduce((sum, s) => sum + s.querySelectorAll('.scene-steps > li').length, 0) + 1;
        const y = await go(first);
        return [await go(first - 1), y + 0.3 * innerHeight];
      }, nth);
      for (let i = 0; i < 8; i++) {
        const y = Math.round(from + ((to - from) * i) / 7);
        await tab.evaluate((top) => rest(top), y);
        await shoot(`scroll ${y - from} px`);
      }
    } else {
      // The change itself: stop its clock in the frame in which it starts.
      await tab.evaluate(async (n) => {
        const y = await go(n);
        await rest(y - 2);
        scrollTo({ top: y + 8, behavior: 'instant' });
        while (now(n) !== n) await new Promise((r) => requestAnimationFrame(r));
        window.held = document.getAnimations();
        for (const a of held) { a.pause(); a.currentTime = 0; }
        function now() { return [...document.querySelectorAll('.scene-steps > li')].findIndex((li) => li.getAttribute('aria-current')) + 1; }
      }, nth + 1);
      for (const ms of [0, 40, 80, 140, 220, 320, 430, 600]) {
        await tab.evaluate((t) => { for (const a of held) a.currentTime = t; }, ms);
        await shoot(`${ms} ms`);
      }
    }
  } else {
    for (const ms of TIMES) {
      await tab.evaluate((t) => Motion.seek(t), ms);
      await shoot(`${ms} ms`);
    }
  }

  const sheet = await browser.newPage();
  const scale = (phone ? 240 : 480) / width;
  const cells = shots.map((s) => `<figure><figcaption>${s.label}</figcaption><img src="data:image/webp;base64,${s.data}" style="width:${Math.round(width * scale)}px"></figure>`).join('');
  await sheet.setContent(`<!doctype html><style>body{margin:0;padding:12px;display:inline-grid;grid-template-columns:repeat(${at === 'steps' ? (phone ? 9 : 3) : at === 'thread' ? 6 : phone ? 8 : 4},auto);gap:12px;background:#808080;font:600 14px system-ui;color:#fff}figure{margin:0}figcaption{margin-bottom:4px}img{display:block}</style>${cells}`);
  await sheet.evaluate(() => Promise.all([...document.images].map((i) => i.decode())));
  const box = await sheet.evaluate(() => { const r = document.body.getBoundingClientRect(); return { width: Math.ceil(r.width), height: Math.ceil(r.height) }; });
  await sheet.setViewport(box);
  let data, quality;
  for (quality of [90, 80, 70, 58, 46, 36, 28]) {
    data = await sheet.screenshot({ type: 'webp', quality });
    if (data.length <= LIMIT) break;
  }
  const more = [direction !== 'survey' && direction, theme !== 'light' && theme, width !== 390 && width, options.marks && 'marks', options.density, options.units && 'ink', nth && options.n].filter(Boolean).map((x) => `-${x}`).join('');
  const file = path.join(EVIDENCE, options.state ? `motion-states-${options.state}${level === 'plotted' ? '-plotted' : ''}${more}.webp` : options.sheet ? `motion-${page === 'real-work' ? 'real-' : ''}sheet-${options.sheet}${more}.webp` : `motion-${page}-${page === 'real-grid' ? { drag: 'scrub' }[at] ?? at : `${level}-${at}`}${more}.webp`);
  await mkdir(EVIDENCE, { recursive: true });
  await writeFile(file, data);
  console.log(`${path.relative(path.join(ROOT, '..'), file)} ${box.width}×${box.height} q${quality} ${(data.length / 1000).toFixed(0)} kB`);
} finally {
  await browser.close();
}
