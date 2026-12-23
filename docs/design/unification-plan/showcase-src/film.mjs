#!/usr/bin/env node
// Films one move of the motion layer as a strip of frames. Motion.seek()
// stops the page at each time, so a strip is the same on every machine.
//   node film.mjs report plotted                  the arrival, at 390 px, light
//   node film.mjs report plotted --at chart       the first chart draws
//   node film.mjs console plotted --at tabs --theme dark --width 1360
//   node film.mjs story plotted --at step --n 4   the change into step 4
//   --at arrive | chart | route | tabs | unfold | dispatch | scrub
//        and on the story page: step | scene | steps
//        scene: the scroll from one scene to the next, --n 2 for the second.
//        steps: each step at rest, in one strip
//   --marks "marker overprint"    sets data-marks on the root
//   --n 2         the second chart or route of the page
//   --direction   another direction; the default is survey
// It writes ../evidence/motion-<page>-<level>-<at>.webp, with the theme, the
// width and --n in the name if they are not the default. Build first.
import { createRequire } from 'node:module';
import { mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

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
const [page = 'report', level = 'plotted'] = words;
const { theme, at, direction } = options, width = +options.width, nth = +options.n - 1;

const browserRoot = process.env.SHOWCASE_BROWSER_ROOT;
if (!browserRoot) throw new Error('set SHOWCASE_BROWSER_ROOT; see HOOKS.md "Build and verify"');
const require = createRequire(path.join(browserRoot, 'package.json'));
const puppeteer = require('puppeteer-core');
const chromium = require('@sparticuz/chromium');
const c = chromium.default ?? chromium;
const browser = await puppeteer.launch({ args: c.args, executablePath: await c.executablePath(), headless: 'shell' });

try {
  const phone = width < 760, height = phone ? 844 : 900;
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
  if (options.marks) await tab.evaluateOnNewDocument((marks) => {
    new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); document.documentElement.dataset.marks = marks; } }).observe(document, { childList: true });
  }, options.marks);
  const query = `?motion=${level}&theme=${theme}${at === 'arrive' ? '&hold=1' : ''}`;
  await tab.goto(`${pathToFileURL(path.join(ROOT, 'dist', `${direction}-${page}.html`))}${query}`, { waitUntil: 'load' });
  await tab.evaluate(() => document.fonts.ready);

  const target = { chart: '.chart', route: 'ol.steps, ol.timeline', tabs: '.tabs', unfold: '[role=tabpanel]:not([hidden]) .row, .payload', dispatch: '.actionbar', scrub: '.chart' }[at];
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
  if (at === 'scrub') {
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
  await sheet.setContent(`<!doctype html><style>body{margin:0;padding:12px;display:inline-grid;grid-template-columns:repeat(${at === 'steps' ? (phone ? 9 : 3) : phone ? 8 : 4},auto);gap:12px;background:#808080;font:600 14px system-ui;color:#fff}figure{margin:0}figcaption{margin-bottom:4px}img{display:block}</style>${cells}`);
  await sheet.evaluate(() => Promise.all([...document.images].map((i) => i.decode())));
  const box = await sheet.evaluate(() => { const r = document.body.getBoundingClientRect(); return { width: Math.ceil(r.width), height: Math.ceil(r.height) }; });
  await sheet.setViewport(box);
  let data, quality;
  for (quality of [90, 80, 70, 58, 46, 36, 28]) {
    data = await sheet.screenshot({ type: 'webp', quality });
    if (data.length <= LIMIT) break;
  }
  const more = [direction !== 'survey' && direction, theme !== 'light' && theme, width !== 390 && width, options.marks && 'marks', nth && options.n].filter(Boolean).map((x) => `-${x}`).join('');
  const file = path.join(EVIDENCE, `motion-${page}-${level}-${at}${more}.webp`);
  await mkdir(EVIDENCE, { recursive: true });
  await writeFile(file, data);
  console.log(`${path.relative(path.join(ROOT, '..'), file)} ${box.width}×${box.height} q${quality} ${(data.length / 1000).toFixed(0)} kB`);
} finally {
  await browser.close();
}
