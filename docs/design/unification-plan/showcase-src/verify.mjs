#!/usr/bin/env node
// Checks SPEC.md section 11 in headless Chromium and writes contact sheets.
//   node verify.mjs                 every direction and the explorer
//   node verify.mjs ink manual      these directions only
//   node verify.mjs --explorer      the explorer only
//   --no-sheets                     skip the contact sheets
//   node verify.mjs survey --motion the motion layer of these directions only
//   node verify.mjs survey --story  the story page of these directions only
//   node verify.mjs survey --sheet  the sheet piece of these directions only
//   node verify.mjs survey --prove  breaks the sheet piece, one break at a time,
//                                   and asks that the right check sees it
//   node verify.mjs survey --charts the chart sheet of these directions only
//   node verify.mjs survey --prove-charts  the same proof for the chart sheet
//   node verify.mjs survey --real   the three real pages of round six
//   node verify.mjs survey --prove-real  the same proof for them
//   node verify.mjs survey --states the states between, of round eight: loads,
//                                   empty, late, offline, failed and no host
//   node verify.mjs survey --prove-states  the same proof for them
//   --only <pattern>                with --real or --states: only the states
//                                   whose line has it
//   --before <dir>                  with --motion: also compare the page without
//                                   data-motion with <page>-<width>-<theme>.png.
//                                   With --real: also compare the unit plot that
//                                   fits with grid-<size>-<theme>.png
// The browser packages come from SHOWCASE_BROWSER_ROOT; see HOOKS.md.
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { clockwork } from './clockwork.mjs';

const ROOT = path.dirname(fileURLToPath(import.meta.url));
const EVIDENCE = path.join(ROOT, '..', 'evidence');
const REPORT = path.join(ROOT, 'verify-report.json');
const PAGES = ['report', 'explainer', 'decision', 'console'];
const STATES = ['states-console', 'states-report', 'states-static'];
const REAL = ['real-runbook', 'real-story', 'real-work', 'real-grid'];
const THEMES = ['light', 'dark'];
/** The marks that a direction can switch on, for a second pass. */
const MARKS = { survey: 'marker overprint' };
/** Puts attributes on the root before the first script of the page runs. */
const withRoot = (tab, attrs) => tab.evaluateOnNewDocument((all) => new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); for (const [k, v] of Object.entries(all)) document.documentElement.setAttribute(k, v); } }).observe(document, { childList: true }), attrs);
const withMarks = (tab, marks) => withRoot(tab, { 'data-marks': marks });
const VIEWPORTS = { 390: { width: 390, height: 844, isMobile: true, hasTouch: true }, 1360: { width: 1360, height: 900 } };
const DEAD_ROWS = 211;
const SHEET_LIMIT = 400_000;

const args = process.argv.slice(2);
const beforeAt = args.indexOf('--before');
const BEFORE = beforeAt < 0 ? null : args.splice(beforeAt, 2)[1];
const onlyAt = args.indexOf('--only');
const ONLY = onlyAt < 0 ? null : new RegExp(args.splice(onlyAt, 2)[1]);
const flags = new Set(args.filter((a) => a.startsWith('--')));
const all = JSON.parse(await readFile(path.join(ROOT, 'directions.json'), 'utf8')).map((d) => d.id);
const named = args.filter((a) => !a.startsWith('--'));
const unknown = named.filter((id) => !all.includes(id));
if (unknown.length) throw new Error(`unknown direction: ${unknown.join(', ')}`);
const ids = named.length ? named : flags.has('--explorer') ? [] : all;
const withMotion = flags.has('--motion');
const withStory = flags.has('--story');
const withProof = flags.has('--prove');
const withSheet = flags.has('--sheet') || withProof;
const withChartProof = flags.has('--prove-charts');
const withCharts = flags.has('--charts') || withChartProof;
const withRealProof = flags.has('--prove-real');
const withReal = flags.has('--real') || withRealProof;
const withStatesProof = flags.has('--prove-states');
const withStates = flags.has('--states') || withStatesProof;
const withExplorer = !withMotion && !withStory && !withSheet && !withCharts && !withReal && !withStates && (flags.has('--explorer') || !named.length);

const browserRoot = process.env.SHOWCASE_BROWSER_ROOT;
if (!browserRoot) throw new Error('set SHOWCASE_BROWSER_ROOT; see HOOKS.md "Build and verify"');
const require = createRequire(path.join(browserRoot, 'package.json'));
const puppeteer = require('puppeteer-core');
const chromium = require('@sparticuz/chromium');
const c = chromium.default ?? chromium;
const browser = await puppeteer.launch({ args: c.args, executablePath: await c.executablePath(), headless: 'shell' });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const failures = [];
const fail = (where, check, detail) => failures.push({ ...where, check, detail });
let states = 0;

/* ---- Checks that run in the page ------------------------------------ */

function audit({ phone, explorer }) {
  const out = [];
  const add = (check, detail) => out.push({ check, detail });
  const name = (el) => {
    const cls = typeof el.className === 'string' ? el.className : el.className?.baseVal;
    return `${el.tagName.toLowerCase()}${cls ? `.${cls.trim().split(/\s+/).join('.')}` : ''} "${(el.textContent ?? '').trim().slice(0, 32)}"`;
  };
  const root = document.documentElement;
  const visible = (el) => el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) && !el.closest('.vh, .section-head.quiet:not(:has(*:not(h2):not(span)))');
  // An element clipped to one pixel is for assistive technology only.
  const clipped = (el) => { for (let e = el; e && e !== root; e = e.parentElement) { const r = e.getBoundingClientRect(); if (r.width <= 1.5 && r.height <= 1.5 && getComputedStyle(e).overflow !== 'visible') return true; } return false; };

  // 1. Overflow of the root, and of any element outside a scroll box.
  if (root.scrollWidth > root.clientWidth) add('overflow', `root is ${root.scrollWidth} px wide in ${root.clientWidth}`);
  const scrolls = (el) => { for (let e = el.parentElement; e && e !== document.body; e = e.parentElement) if (/auto|scroll|hidden|clip/.test(getComputedStyle(e).overflowX)) return true; return false; };
  const elements = [...document.body.querySelectorAll('*')].filter((e) => !['SCRIPT', 'STYLE'].includes(e.tagName) && visible(e) && !clipped(e));
  for (const el of elements) {
    const r = el.getBoundingClientRect();
    if (r.width && (r.right > root.clientWidth + 1 || r.left < -1) && !scrolls(el)) add('overflow', `${name(el)} spans ${Math.round(r.left)} to ${Math.round(r.right)}`);
  }

  // 2. Touch targets. 3. Input text size.
  if (phone) {
    for (const el of document.querySelectorAll('a, button, input, select, summary, [role=tab], label.toggle')) {
      if (!visible(el) || clipped(el) || el.closest('label.toggle') && el.tagName === 'INPUT') continue;
      if (el.tagName === 'A' && el.closest('p, li, dd, td')) continue;
      const r = el.getBoundingClientRect();
      if (r.width < 43.9 || r.height < 43.9) add('touch', `${name(el)} is ${r.width.toFixed(0)} by ${r.height.toFixed(0)}`);
    }
  }
  for (const el of document.querySelectorAll('input:not([type=checkbox]), select')) if (parseFloat(getComputedStyle(el).fontSize) < 16) add('input-size', name(el));

  // 4. Type floor. 5. Contrast.
  const ctx = Object.assign(document.createElement('canvas'), { width: 1, height: 1 }).getContext('2d', { willReadFrequently: true });
  const cache = new Map();
  const rgba = (css) => {
    if (!cache.has(css)) {
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = css;
      ctx.fillRect(0, 0, 1, 1);
      const [r, g, b, a] = ctx.getImageData(0, 0, 1, 1).data;
      cache.set(css, [r, g, b, a / 255]);
    }
    return cache.get(css);
  };
  const lum = ([r, g, b]) => [r, g, b].map((v) => (v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4).reduce((s, v, i) => s + v * [0.2126, 0.7152, 0.0722][i], 0);
  const ratio = (a, b) => { const [x, y] = [lum(a), lum(b)].sort((m, n) => n - m); return (x + 0.05) / (y + 0.05); };
  const ground = (el) => { for (let e = el; e; e = e.parentElement) { const bg = rgba(getComputedStyle(e).backgroundColor); if (bg[3] > 0.99) return bg; } return [255, 255, 255, 1]; };
  const seen = new Set();
  const once = (check, el, detail) => { const key = `${check}|${el.tagName}|${el.className?.baseVal ?? el.className}|${detail}`; if (!seen.has(key)) { seen.add(key); add(check, `${name(el)} ${detail}`); } };
  const judge = (el, cs, bg, what) => {
    const size = parseFloat(cs.fontSize);
    const tick = el.classList.contains('tick');
    if (size < 12 || (size < 14 && !tick && !(el.namespaceURI.endsWith('svg') && !explorer))) once('type-floor', el, `${what} is ${size} px`);
    const svg = el.namespaceURI.endsWith('svg');
    const fg = rgba(svg ? cs.fill : cs.color);
    const big = size >= 24 || (size >= 18.66 && +cs.fontWeight >= 700);
    const r = ratio(fg, bg);
    if (r < (big ? 3 : 4.5) - 0.005) once('contrast', el, `${what} ${r.toFixed(2)}:1`);
  };
  for (const el of elements) {
    if ([...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim())) judge(el, getComputedStyle(el), ground(el), 'text');
    for (const pseudo of ['::before', '::after']) {
      const cs = getComputedStyle(el, pseudo);
      const text = /^"(.*)"/.exec(cs.content)?.[1];
      if (!text || !/[\p{L}\p{N}]/u.test(text) && !/counter|attr/.test(cs.content) || cs.display === 'none') continue;
      if (cs.maskImage !== 'none') continue;
      const own = rgba(cs.backgroundColor);
      judge(el, cs, own[3] > 0.99 ? own : ground(el), `${pseudo} ${text.slice(0, 12)}`);
    }
  }
  return out;
}

async function fontCheck(families) {
  const out = [];
  for (const f of families) {
    const faces = await document.fonts.load(`16px "${f}"`, 'Hamburg 123');
    if (!faces.length || !document.fonts.check(`16px "${f}"`)) out.push({ check: 'fonts', detail: `${f} did not load` });
  }
  return out;
}

function motionCheck() {
  const out = [];
  const secs = (v) => Math.max(...v.split(',').map((t) => parseFloat(t) * (t.trim().endsWith('ms') ? 0.001 : 1)));
  for (const el of document.querySelectorAll('*')) for (const p of [undefined, '::before', '::after']) {
    const cs = getComputedStyle(el, p);
    if (secs(cs.transitionDuration) > 0.01 || (cs.animationName !== 'none' && secs(cs.animationDuration) > 0.01)) out.push({ check: 'reduced-motion', detail: `${el.tagName}.${el.className}${p ?? ''}` });
  }
  if (document.getAnimations().length) out.push({ check: 'reduced-motion', detail: 'an animation runs' });
  return out;
}

/* ---- Images ---------------------------------------------------------- */

const lab = await browser.newPage();
await lab.setContent('<!doctype html><body style="margin:0"></body>');

/** 6. The tallest run of rows that are one flat colour, in CSS px. */
const deadRows = (png) => lab.evaluate(async (src) => {
  const img = new Image();
  img.src = src;
  await img.decode();
  const canvas = Object.assign(document.createElement('canvas'), { width: img.width, height: img.height });
  const ctx = canvas.getContext('2d', { willReadFrequently: true });
  ctx.drawImage(img, 0, 0);
  const px = new Uint32Array(ctx.getImageData(0, 0, img.width, img.height).data.buffer);
  let best = 0, at = 0, run = 0, colour = null;
  for (let y = 0; y < img.height; y++) {
    const first = px[y * img.width];
    let flat = true;
    for (let x = 1; x < img.width; x++) if (px[y * img.width + x] !== first) { flat = false; break; }
    run = flat ? (first === colour ? run + 1 : 1) : 0;
    colour = flat ? first : null;
    if (run > best) { best = run; at = y - run + 1; }
  }
  return { best, at };
}, `data:image/png;base64,${png}`);

/** One WebP sheet of labelled shots, at the best quality under the limit. */
async function sheet(file, shots, scale, limit = SHEET_LIMIT) {
  const page = await browser.newPage();
  const cells = shots.map((s) => `<figure><figcaption>${s.label}</figcaption><img src="data:image/webp;base64,${s.data}" style="width:${Math.round(s.width * scale)}px"></figure>`).join('');
  await page.setContent(`<!doctype html><style>body{margin:0;padding:16px;display:inline-flex;gap:16px;align-items:flex-start;background:#808080;font:600 14px system-ui;color:#fff}figure{margin:0}figcaption{margin-bottom:6px}img{display:block}</style>${cells}`);
  await page.evaluate(() => Promise.all([...document.images].map((i) => i.decode())));
  const box = await page.evaluate(() => { const r = document.body.getBoundingClientRect(); return { width: Math.ceil(r.width), height: Math.ceil(r.height) }; });
  await page.setViewport(box);
  let data, quality;
  for (quality of [82, 70, 58, 46, 36, 28, 20, 12]) {
    data = await page.screenshot({ type: 'webp', quality });
    if (data.length <= limit) break;
  }
  await writeFile(file, data);
  await page.close();
  console.log(`${path.relative(path.join(ROOT, '..'), file)} ${box.width}×${box.height} q${quality} ${(data.length / 1000).toFixed(0)} kB`);
}

/* ---- Directions ------------------------------------------------------ */

const settle = (page) => page.evaluate(async () => {
  await document.fonts.ready;
  await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
});
async function open(url, width, theme, errors, prepare, marks) {
  const page = await browser.newPage();
  if (prepare) await page.evaluateOnNewDocument(prepare);
  if (marks) await withMarks(page, marks);
  page.on('pageerror', (e) => errors.push(String(e)));
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  await page.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[width] });
  if (theme) await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
  await page.goto(url, { waitUntil: 'load' });
  await settle(page);
  return page;
}
const specimen = (id, page, query = '') => `${pathToFileURL(path.join(ROOT, 'dist', `${id}-${page}.html`))}${query}`;

const sha = (s) => createHash('sha256').update(s).digest('hex').slice(0, 16);
const hashes = {};

async function smoke(id, page, more = '') {
  const where = { direction: id, page, width: 390, ...(more && { level: more }) };
  const motion = more && `motion=${more}`;
  const errors = [];
  const text = (tab, sel) => tab.$eval(sel, (e) => e.textContent.trim()).catch(() => null);
  const need = async (tab, what, fn, arg, timeout = 7000) => {
    try { await tab.waitForFunction(fn, { timeout, polling: 100 }, arg); } catch { fail(where, 'interaction', what); }
  };
  const press = async (tab) => {
    // The rows that need Joe are in the Queue tab; the page opens on Running.
    if (page === 'console') {
      await tab.$eval('#tab-queue', (e) => e.click());
      await tab.$eval('#panel-queue:not([hidden]) .row:not([hidden]) summary', (e) => e.click());
    }
    await tab.$eval(page === 'console' ? '.row details[open] .btn.primary' : '.actionbar .btn.primary', (e) => e.click());
    await need(tab, 'no Dispatch after the primary action', () => { const b = document.querySelector('.dispatch[role=status] .btn'); return b?.textContent === 'Undo' && b.checkVisibility(); });
  };
  const last = (status, wait) => [(s, w) => { const li = document.querySelector('.actlog > li:last-child'); return li.dataset.status === s && (!w || li.dataset.wait === w); }, status, wait];

  const tab = await open(specimen(id, page, motion && `?${motion}`), 390, 'light', errors);
  await press(tab);
  await tab.$eval('.dispatch .btn', (e) => e.click());
  await need(tab, 'Undo did not take the action back', () => !document.querySelector('.dispatch') && ![...document.querySelectorAll('.actlog .act-status')].some((e) => /pending/.test(e.textContent)));
  if (page === 'console') await tab.$eval('.row details[open] summary', (e) => e.click());
  await press(tab);
  const [fn] = last();
  const waitFor = (what, s, w) => tab.waitForFunction(fn, { timeout: 7000, polling: 50 }, s, w ?? null).catch(() => fail(where, 'interaction', what));
  await waitFor('the log row is not pending', 'pending');
  await waitFor('the log row was not sent', 'sent');
  await waitFor('the log row was not acknowledged', 'acked');
  if (page === 'decision') await need(tab, 'the hero state is not "Decided: A"', () => document.querySelector('[data-bind="decision-state"]').textContent === 'Decided: A');
  if (page === 'console') {
    await tab.$eval('#tab-review', (e) => e.click());
    if ((await text(tab, '.readout')) !== 'Review: 5 of 9 shown.') fail(where, 'interaction', 'the Review tab did not open');
    await tab.type('[data-filter-text]', 'lock');
    if ((await text(tab, '.readout')) !== 'Review: 1 of 5 rows match the filter.') fail(where, 'interaction', `the filter says ${await text(tab, '.readout')}`);
    await tab.type('[data-filter-text]', 'zzz');
    if (!(await tab.$('#panel-review .empty:not([hidden])'))) fail(where, 'interaction', 'no empty state');
    await tab.focus('#tab-review');
    await tab.keyboard.press('ArrowRight');
    if (await tab.$eval('#tab-merged', (e) => e.getAttribute('aria-selected') !== 'true')) fail(where, 'interaction', 'arrow keys do not move between tabs');
  }
  await tab.close();

  const off = await open(specimen(id, page, `?connection=offline${motion && `&${motion}`}`), 390, 'light', errors);
  await press(off);
  await off.waitForFunction(fn, { timeout: 7000, polling: 50 }, 'pending', 'connection').catch(() => fail(where, 'interaction', 'offline: the action does not wait'));
  if (!/^Offline\s*1 change waits$/.test(await off.$eval('.sync', (e) => e.innerText.replace(/\s+/g, ' ').trim()).catch(() => '')) && !(await off.$('[data-sync="offline"]'))) fail(where, 'interaction', 'offline: the sync words are wrong');
  await off.evaluate(() => window.Pieces.setConnection('live'));
  await off.waitForFunction(fn, { timeout: 7000, polling: 50 }, 'acked', null).catch(() => fail(where, 'interaction', 'the queued action was not sent after the reconnect'));
  await off.close();
  errors.forEach((e) => fail(where, 'script', e));
}

async function checkDirection(id) {
  const css = await readFile(path.join(ROOT, 'directions', `${id}.css`), 'utf8');
  const { families: known } = JSON.parse(await readFile(path.join(ROOT, 'fonts.json'), 'utf8'));
  const families = Object.keys(known).filter((f) => css.includes(`"${f}"`));
  const shots = { 390: [], 1360: [] };
  for (const page of PAGES) {
    // 10. The content is the same bytes in every direction.
    const html = await readFile(path.join(ROOT, 'dist', `${id}-${page}.html`), 'utf8');
    const part = html.split('<!--content-->')[1].split('<!--/content-->')[0];
    hashes[page] ??= sha(await readFile(path.join(ROOT, 'content', `${page}.html`), 'utf8'));
    if (sha(part) !== hashes[page]) fail({ direction: id, page }, 'content', 'the content differs from content/; run build.mjs');

    for (const width of [390, 1360]) for (const theme of THEMES) {
      states++;
      const where = { direction: id, page, theme, width };
      const errors = [];
      // The theme comes from the system setting here, as it does for a reader.
      const tab = await open(specimen(id, page), width, theme, errors);
      const found = [...(await tab.evaluate(audit, { phone: width === 390 })), ...(await tab.evaluate(fontCheck, families))];

      const height = await tab.evaluate(() => { document.documentElement.dataset.embedded = ''; return Math.ceil(document.body.getBoundingClientRect().height); });
      await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[width], height });
      await settle(tab);
      if (width === 390) {
        const dead = await deadRows(await tab.screenshot({ type: 'png', encoding: 'base64' }));
        if (dead.best > DEAD_ROWS) found.push({ check: 'dead-space', detail: `${dead.best} px blank at ${dead.at}` });
      }
      if (!flags.has('--no-sheets')) shots[width].push({ label: `${page}, ${theme}`, width, data: await tab.screenshot({ type: 'webp', quality: 90, encoding: 'base64' }) });

      // Again with every details element and tab panel open.
      await tab.evaluate(() => {
        delete document.documentElement.dataset.embedded;
        document.querySelectorAll('details').forEach((d) => { d.open = true; });
        document.querySelectorAll('[role=tabpanel], .empty').forEach((p) => { p.hidden = false; });
        document.querySelectorAll('.presence').forEach((p) => p.setAttribute('data-open', ''));
      });
      await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[width] });
      found.push(...(await tab.evaluate(audit, { phone: width === 390 })).map((f) => ({ ...f, detail: `opened: ${f.detail}` })));

      // 9. Reduced motion.
      await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }, { name: 'prefers-reduced-motion', value: 'reduce' }]);
      found.push(...(await tab.evaluate(motionCheck)));
      const unique = new Map(found.map((f) => [f.check + f.detail.replace('opened: ', ''), f]));
      for (const f of unique.values()) fail(where, f.check, f.detail);
      errors.forEach((e) => fail(where, 'script', e));
      await tab.close();
    }
  }
  for (const page of ['decision', 'console']) {
    // A step that cannot run is a failure of this page, not of the whole run.
    try { await smoke(id, page); } catch (e) { fail({ direction: id, page, width: 390 }, 'interaction', `the test stopped: ${String(e).slice(0, 160)}`); }
  }
  if (!flags.has('--no-sheets')) {
    await sheet(path.join(EVIDENCE, `showcase-${id}.webp`), shots[390], 0.75);
    await sheet(path.join(EVIDENCE, `showcase-${id}-desktop.webp`), shots[1360], 0.4);
  }
}

/* ---- Explorer -------------------------------------------------------- */

const CHROME_MAX = 112;

async function checkExplorer() {
  const file = path.join(ROOT, '..', 'showcase.html');
  const body = await readFile(file);
  if (body.length > 2_500_000) fail({ page: 'explorer' }, 'size', `${(body.length / 1e6).toFixed(2)} MB is over 2.5 MB`);

  // A host that shows HTML inline rejects a page with a viewport-height unit.
  // The fonts are base64, so leave them out of the search.
  const source = body.toString('utf8').replace(/"data":"[A-Za-z0-9+/=]+"/g, '""');
  const [head, rest] = source.split('</style>', 1).concat(source.slice(source.indexOf('</style>')));
  const unit = /(?<![\w#.-])\d*\.?\d+[dsl]?vh\b/g;
  const own = (await readFile(path.join(ROOT, 'explorer', 'explorer.js'), 'utf8')) + head;
  for (const hit of new Set(own.match(unit))) fail({ page: 'explorer' }, 'viewport-unit', `the explorer uses ${hit}`);
  for (const hit of new Set(rest.match(unit))) fail({ page: 'explorer' }, 'viewport-unit', `a specimen part uses ${hit}`);
  for (const [rule] of head.matchAll(/(?:^|[},\s])(?:html|body)\s*\{[^}]*\}/g)) if (/[;{\s]height:\s*100%/.test(rule)) fail({ page: 'explorer' }, 'viewport-unit', 'html or body has height: 100%');

  const HOST = (width, sandbox) => `<!doctype html><meta charset="utf-8"><style>body{margin:0}iframe{display:block;border:0;width:${width}px;height:300px}</style><iframe id="host" src="/"${sandbox ? ' sandbox="allow-scripts"' : ''}></iframe>`;
  const server = createServer((req, res) => {
    const host = /^\/host\/(\d+)(\/sandbox)?$/.exec(req.url);
    if (req.url !== '/' && !host) { res.statusCode = 404; return res.end(); }
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(host ? HOST(+host[1], host[2]) : body);
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const http = `http://127.0.0.1:${server.address().port}`;
  const bases = { file: String(pathToFileURL(file)), http: `${http}/` };
  const ready = (tab, n = 1) => tab.waitForFunction((k) => document.querySelectorAll('iframe[data-state="ready"]').length >= k && !document.querySelector('.set[data-pending]'), { timeout: 20000, polling: 50 }, n);
  const specimenOf = async (tab, at = 0) => (await tab.$$('.frame iframe'))[at].contentFrame();
  VIEWPORTS[360] = { ...VIEWPORTS[390], width: 360, height: 780 };
  const start = async (width, hash, base = bases.file, theme = 'light') => {
    const tab = await browser.newPage();
    await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
    await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[width] });
    await tab.goto(`${base}${hash ? `#${hash}` : ''}`, { waitUntil: 'load' });
    await ready(tab);
    return tab;
  };
  const go = async (tab, hash, n) => { await tab.evaluate((h) => { location.hash = h; }, hash); await sleep(50); await ready(tab, n); };

  /** The action bar is at the bottom of the specimen's viewport after a scroll, and the last text of the page ends above it. */
  const stuck = async (tab, at) => (await specimenOf(tab, at)).evaluate(async () => {
    const bar = () => document.querySelector('.actionbar').getBoundingClientRect();
    scrollTo({ top: document.documentElement.scrollHeight, behavior: 'instant' });
    await new Promise((r) => setTimeout(r, 200));
    const under = Math.round(document.querySelector('.foot').getBoundingClientRect().bottom - bar().top);
    scrollTo(0, 500);
    await new Promise((r) => setTimeout(r, 200));
    return { y: scrollY, gap: Math.round(innerHeight - bar().bottom), under, height: innerHeight, width: innerWidth };
  });

  for (const [via, base] of Object.entries(bases)) for (const width of [360, 390, 1360]) for (const theme of THEMES) {
    if (via === 'http' && width !== 390) continue;
    states++;
    const where = { page: 'explorer', via, theme, width };
    const phone = width < 760;
    const errors = [], network = [], found = [];
    const bad = (check, detail) => found.push({ check, detail });
    const tab = await browser.newPage();
    tab.on('pageerror', (e) => errors.push(String(e)));
    tab.on('request', (r) => { if (!/^(data|about|blob):/.test(r.url()) && !r.url().startsWith(base)) network.push(r.url()); });
    await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }]);
    await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[width] });
    // One browser profile serves every run: start with no shortlist.
    await tab.goto(base, { waitUntil: 'load' });
    await tab.evaluate(() => localStorage.clear());
    await tab.goto('about:blank');
    await tab.goto(`${base}#d=manual&a=decision&t=${phone ? theme : 'both'}&f=phone&v=one&c=live`, { waitUntil: 'load' });
    await ready(tab);
    await sleep(200);
    found.push(...(await tab.evaluate(audit, { phone, explorer: true })));

    const frames = await tab.$$('.frame iframe');
    if (frames.length !== (phone ? 1 : 2)) bad('explorer', `One shows ${frames.length} frames`);
    const inner = await specimenOf(tab);
    const loaded = await inner.evaluate(async () => { await document.fonts.ready; return [...document.fonts].filter((f) => f.status === 'loaded').map((f) => f.family.replace(/"/g, '')); });
    if (!loaded.includes('Schibsted Grotesk') || !loaded.includes('JetBrains Mono')) bad('fonts', `the frame loaded ${loaded}`);

    // The specimen is a real screen, and the action bar sticks to its bottom.
    const bar = await stuck(tab, 0);
    if (bar.gap !== 0 || bar.y !== 500) bad('action-bar', `${bar.gap} px above the bottom at scroll ${bar.y}`);
    if (bar.under > 0) bad('action-bar', `at the end of the page the bar covers ${bar.under} px of the foot`);
    if (phone) {
      const box = await tab.evaluate(() => ({ chrome: document.querySelector('.bar').offsetHeight, page: document.documentElement.scrollHeight, bottom: Math.round(document.querySelector('.frame').getBoundingClientRect().bottom), window: innerHeight }));
      if (box.chrome > CHROME_MAX) bad('chrome', `the bar is ${box.chrome} px tall`);
      if (box.page !== box.window || box.bottom !== box.window) bad('chrome', `the page is ${box.page} px and the frame ends at ${box.bottom} in a window of ${box.window}`);
    } else {
      if (bar.width !== 390 || bar.height !== 844) bad('device', `the device is ${bar.width} by ${bar.height}`);
      const other = await (await specimenOf(tab, 1)).evaluate(() => ({ y: scrollY, theme: document.documentElement.dataset.theme }));
      if (Math.abs(other.y - 500) > 1 || other.theme !== 'dark') bad('explorer', `the second device is ${other.theme} at scroll ${other.y}`);
    }

    // The dialog: open, mark, count, choose, Escape.
    const press = (sel) => tab.$eval(sel, (e) => e.click());
    const count = () => tab.$eval('#list .count', (e) => e.textContent);
    await tab.click('#pick');
    if (!(await tab.$eval('#list', (e) => e.open && e.querySelectorAll('#list-items > li').length === 10))) bad('dialog', 'the dialog does not list ten');
    if ((await tab.$eval('#list li[aria-current]', (e) => e.dataset.d)) !== 'manual') bad('dialog', 'the current direction is not marked');
    found.push(...(await tab.evaluate(audit, { phone, explorer: true })).map((f) => ({ ...f, detail: `dialog: ${f.detail}` })));
    await press('#list li[data-d="manual"] [data-mark="keep"]');
    await press('#list li[data-d="survey"] [data-mark="drop"]');
    if ((await count()) !== '1 kept, 1 dropped') bad('dialog', `the count says ${await count()}`);
    for (let i = 0; i < 40; i++) {
      await tab.keyboard.press('Tab');
      if (await tab.evaluate(() => document.activeElement !== document.body && !document.activeElement.closest('#list'))) { bad('dialog', 'focus leaves the dialog'); break; }
    }
    await press('#about');
    if (!(await tab.$eval('#list-about', (e) => e.checkVisibility() && /Lineage/.test(e.textContent)))) bad('dialog', 'About shows no facts');
    found.push(...(await tab.evaluate(audit, { phone, explorer: true })).map((f) => ({ ...f, detail: `about: ${f.detail}` })));
    await tab.keyboard.press('Escape');
    if (await tab.$eval('#list', (e) => e.open)) bad('dialog', 'Escape does not close it');
    await tab.click('#pick');
    await press('#list li[data-d="survey"] .choose');
    await ready(tab);
    if (await tab.evaluate(() => document.getElementById('list').open || !location.hash.includes('d=survey'))) bad('dialog', 'a row does not switch and close');
    if (phone) {
      await tab.click('#more');
      await sleep(60);
      found.push(...(await tab.evaluate(audit, { phone, explorer: true })).map((f) => ({ ...f, detail: `panel: ${f.detail}` })));
      await press('#more');
    }

    if (via === 'file' && theme === 'light' && width !== 360) {
      const at = () => tab.evaluate(() => Object.fromEntries(new URLSearchParams(location.hash.slice(1))));
      const expect = async (what, key, value) => { const now = await at(); if (now[key] !== value) bad('explorer', `${what}: ${key} is ${now[key]}`); };
      await tab.evaluate(() => { location.hash = '#d=manual&a=decision&t=light&f=phone&v=one&c=live'; });
      await sleep(50);
      await tab.keyboard.press('ArrowRight'); await expect('right arrow', 'd', 'survey');
      await tab.keyboard.press('ArrowLeft'); await expect('left arrow', 'd', 'manual');
      await tab.keyboard.press('4'); await expect('key 4', 'a', 'console');
      await tab.keyboard.press('t'); await expect('key T', 't', 'dark');
      await tab.keyboard.press('t'); await expect('key T', 't', phone ? 'light' : 'both');
      await tab.keyboard.press('f'); await expect('key F', 'f', 'desktop');
      await tab.keyboard.press('v'); await expect('key V', 'v', 'four');
      await tab.keyboard.press('v'); await expect('key V', 'v', 'ten');
      await tab.evaluate(() => history.back()); await sleep(100); await expect('Back', 'v', 'four');
      await go(tab, 'd=manual&a=decision&t=light&f=phone&v=one&c=live');
      await tab.keyboard.press('k'); // was kept: K takes the mark off
      await tab.keyboard.press('k');
      if (await tab.$eval('#keep', (e) => e.ariaPressed !== 'true')) bad('explorer', 'key K does not keep');

      const line = 'Keep: 04 Manual. Drop: 05 Survey. Undecided: 8.';
      const said = (sel) => tab.waitForFunction((q) => { const s = document.querySelector(q); return s.textContent && (s.querySelector('textarea')?.value ?? s.textContent); }, { timeout: 3000 }, sel).then((h) => h.jsonValue()).catch(() => '');
      if (phone) await tab.click('#pick');
      const box = phone ? '#list-said' : '#sheet-said';
      await press(`[data-copy="${box.slice(1)}"]`);
      if (!(await said(box)).endsWith(line)) bad('explorer', `picks: ${await said(box)}`);
      if (phone) await press('#list-close');

      // A scroll place survives a change of direction, and a theme change
      // keeps the document.
      await (await specimenOf(tab)).evaluate(() => scrollTo(0, 700));
      await sleep(150);
      await tab.keyboard.press('ArrowRight');
      await ready(tab);
      const y = await (await specimenOf(tab)).evaluate(() => scrollY);
      if (y < 300) bad('explorer', `the place is lost: scroll ${y} after a new direction`);
      await go(tab, 'd=ink&a=decision&t=light&f=phone&v=one&c=live');
      await go(tab, 'd=ink&a=decision&t=dark&f=phone&v=one&c=offline');
      await sleep(400);
      const now = await (await specimenOf(tab)).evaluate(() => [document.documentElement.dataset.theme, document.querySelector('.live').dataset.sync].join());
      if (now !== 'dark,offline') bad('explorer', `the frame is ${now} after Dark and Offline`);

      for (const v of ['four', 'ten']) for (const f of ['phone', 'desktop']) {
        await go(tab, `d=ink&a=report&t=light&f=${f}&v=${v}&c=live`, 2);
        await sleep(400);
        found.push(...(await tab.evaluate(audit, { phone, explorer: true })).map((x) => ({ ...x, detail: `${v}, ${f}: ${x.detail}` })));
      }
      await go(tab, 'd=ink&a=report&t=light&f=phone&v=ten&c=live', 2);
      const wide = await tab.evaluate(() => { scrollTo(500, 0); return Math.max(scrollX, document.documentElement.scrollWidth - document.documentElement.clientWidth); });
      if (wide > 0) bad('overflow', `Ten scrolls sideways by ${wide} px`);
      if (phone) {
        await tab.tap('.cell[data-d="unigrid"] .open');
        await ready(tab);
        await expect('a tap on 02', 'd', 'unigrid');
        await expect('a tap on 02', 'v', 'one');
      }
    }
    const unique = new Map(found.map((f) => [f.check + f.detail.replace(/^(dialog|about|panel|(four|ten), \w+): /, ''), f]));
    for (const f of unique.values()) fail(where, f.check, f.detail);
    errors.forEach((e) => fail(where, 'script', e));
    if (network.length) fail(where, 'network', network.join(', '));
    await tab.close();
  }

  // Nothing in a specimen moves after the explorer shows it.
  for (const [d, a, width, f] of [['ink', 'report', 390, 'phone'], ['ink', 'report', 1360, 'phone'], ['ink', 'report', 1360, 'desktop'], ['unigrid', 'console', 390, 'phone']]) {
    const tab = await start(width, `d=${d}&a=${a}&t=light&f=${f}&v=one&c=live`);
    const boxes = async () => (await specimenOf(tab)).evaluate(() => [...document.querySelectorAll('.hero > *, .stat, .stat > *, .section, .figure, .chart-svg text')].map((e) => { const r = e.getBoundingClientRect(); return [e.className?.baseVal ?? e.className, Math.round(r.left), Math.round(r.top), Math.round(r.width)].join(' '); }));
    const first = await boxes();
    await sleep(2500);
    const later = await boxes();
    const moved = first.filter((b, i) => b !== later[i]);
    if (moved.length) fail({ page: 'explorer', width }, 'relayout', `${d} ${a} ${f}: ${moved.length} boxes moved after first paint, first: ${moved[0]}`);
    await tab.close();
  }

  // Ten live frames stay responsive: a tap is handled soon while they load.
  for (const width of [390, 1360]) {
    const tab = await start(width, 'd=ink&a=console&t=light&f=phone&v=ten&c=live');
    const gap = await tab.evaluate(async () => {
      let worst = 0, last = performance.now();
      const end = last + 4000;
      while (last < end) { await new Promise((r) => setTimeout(r, 10)); const now = performance.now(); worst = Math.max(worst, now - last - 10); last = now; }
      return Math.round(worst);
    });
    console.log(`explorer ${width}: Ten, longest block ${gap} ms`);
    if (gap > 1000) fail({ page: 'explorer', width }, 'responsive', `Ten blocks for ${gap} ms`);
    await tab.close();
  }

  // An inline host: its frame grows to the height of the page, again and again.
  for (const width of [360, 728, 1240]) for (const sandbox of width === 1240 ? [false] : [false, true]) for (const v of ['one', 'ten']) {
    states++;
    const where = { page: 'explorer', via: `host${sandbox ? ' sandbox' : ''}`, width };
    const tab = await browser.newPage();
    const errors = [];
    tab.on('pageerror', (e) => errors.push(String(e)));
    await tab.setViewport({ width: width + 40, height: 800, deviceScaleFactor: 1 });
    await tab.goto(`${http}/host/${width}${sandbox ? '/sandbox' : ''}`, { waitUntil: 'load' });
    const frame = await (await tab.$('#host')).contentFrame();
    await frame.waitForFunction(() => document.querySelector('iframe[data-state="ready"]'), { timeout: 20000, polling: 100 });
    if (v === 'ten') await frame.evaluate(() => document.querySelector('.seg[data-key="v"] button[value="ten"]').click());
    const heights = [];
    for (let i = 0; i < 6; i++) {
      await sleep(400);
      const h = await frame.evaluate(() => document.documentElement.scrollHeight);
      heights.push(h);
      await tab.$eval('#host', (e, px) => { e.style.height = `${px}px`; }, h);
    }
    if (new Set(heights.slice(2)).size !== 1) fail(where, 'host-frame', `${v}: the height does not settle: ${heights}`);
    await tab.$eval('#host', (e) => { e.style.height = `${e.offsetHeight + 600}px`; });
    await sleep(300);
    const natural = await frame.evaluate(() => Math.ceil(document.body.getBoundingClientRect().height));
    if (Math.abs(natural - heights.at(-1)) > 1) fail(where, 'host-frame', `${v}: a taller frame changes the page from ${heights.at(-1)} to ${natural} px`);
    if (v === 'one' && width < 760) {
      const screen = await frame.$eval('.frame iframe', (e) => e.offsetHeight);
      if (screen !== 760) fail(where, 'host-frame', `the specimen is ${screen} px tall`);
      await frame.evaluate(() => document.getElementById('pick').click());
      const box = await frame.evaluate(() => { const r = document.getElementById('list').getBoundingClientRect(); return { top: r.top, bottom: r.bottom, page: document.body.getBoundingClientRect().height }; });
      if (box.top > 20 || box.bottom > box.page) fail(where, 'host-frame', `the dialog spans ${Math.round(box.top)} to ${Math.round(box.bottom)} in ${Math.round(box.page)}`);
      if (sandbox) {
        await frame.evaluate(() => document.querySelector('[data-copy="list-said"]').click());
        await sleep(300);
        const text = await frame.evaluate(() => { const t = document.querySelector('#list-said textarea'); return t && t.value.slice(t.selectionStart, t.selectionEnd); });
        if (!/^Keep: none\. Drop: none\. Undecided: 10\.$/.test(text)) fail(where, 'host-frame', `the blocked clipboard shows "${text}"`);
      }
    }
    console.log(`explorer host ${width}${sandbox ? ' sandbox' : ''} ${v}: ${heights.join(' ')}`);
    errors.forEach((e) => fail(where, 'script', e));
    await tab.close();
  }

  if (!flags.has('--no-sheets')) {
    const shot = async (label, width, hash, act, height) => {
      const tab = await start(width, hash);
      if (height) await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[width], height });
      await sleep(hash.includes('v=ten') ? 3500 : 800);
      await act?.(tab);
      await sleep(300);
      const data = await tab.screenshot({ type: 'webp', quality: 90, encoding: 'base64' });
      await tab.close();
      return { label, width, data };
    };
    const mark = async (tab) => {
      await tab.evaluate(() => localStorage.clear());
      await tab.reload();
      await ready(tab);
      await tab.click('#pick');
      for (const [d, m] of [['unigrid', 'keep'], ['manual', 'keep'], ['plate', 'keep'], ['blotter', 'drop'], ['riso', 'drop']]) await tab.$eval(`#list li[data-d="${d}"] [data-mark="${m}"]`, (e) => e.click());
    };
    const scrolled = async (tab) => { await (await specimenOf(tab)).evaluate(() => scrollTo(0, 420)); };
    await sheet(path.join(EVIDENCE, 'showcase-explorer-390.webp'), [
      await shot('One: decision page, scrolled, bar stuck', 390, 'd=manual&a=decision&t=light&f=phone&v=one&c=live', scrolled),
      await shot('The picker dialog, five marked', 390, 'd=manual&a=decision&t=light&f=phone&v=one&c=live', mark),
      await shot('About', 390, 'd=manual&a=decision&t=dark&f=phone&v=one&c=live', async (t) => { await t.click('#pick'); await t.click('#about'); }),
      await shot('The View panel', 390, 'd=ink&a=report&t=light&f=phone&v=one&c=live', (t) => t.click('#more')),
      await shot('Ten directions', 390, 'd=ink&a=report&t=light&f=phone&v=ten&c=live', null, 1700),
    ], 1);
    await sheet(path.join(EVIDENCE, 'showcase-explorer-1360.webp'), [
      await shot('One, both themes', 1360, 'd=manual&a=decision&t=both&f=phone&v=one&c=live', scrolled, 1000),
      await shot('Ten directions', 1360, 'd=ink&a=report&t=light&f=phone&v=ten&c=live', null, 1300),
      await shot('One, desktop frame', 1360, 'd=ink&a=report&t=dark&f=desktop&v=one&c=live', null, 1000),
      await shot('Four pages', 1360, 'd=unigrid&a=report&t=light&f=phone&v=four&c=live', null, 1000),
    ], 0.75);
  }
  server.close();
}

/* ---- Motion ---------------------------------------------------------- */

/** Pixels that differ between two shots, and those that differ in earnest. */
const pixels = (a, b) => lab.evaluate(async (...srcs) => {
  const [x, y] = await Promise.all(srcs.map(async (src) => {
    const img = new Image();
    img.src = `data:image/png;base64,${src}`;
    await img.decode();
    const ctx = Object.assign(document.createElement('canvas'), { width: img.width, height: img.height }).getContext('2d', { willReadFrequently: true });
    ctx.drawImage(img, 0, 0);
    return ctx.getImageData(0, 0, img.width, img.height);
  }));
  if (x.width !== y.width || x.height !== y.height) return { share: 1, count: Infinity, size: `${x.width}×${x.height} and ${y.width}×${y.height}` };
  let count = 0;
  // A step of 2 levels is the noise of the rasterizer.
  for (let i = 0; i < x.data.length; i += 4) if ([0, 1, 2].some((k) => Math.abs(x.data[i + k] - y.data[i + k]) > 2)) count++;
  return { count, share: count / (x.width * x.height) };
}, a, b);
const full = (tab) => tab.screenshot({ type: 'png', encoding: 'base64', fullPage: true });

/** The box and the look of every element, without the reading route. */
function snapshot() {
  return [...document.body.querySelectorAll('*')].filter((e) => !['SCRIPT', 'STYLE'].includes(e.tagName) && !e.matches('.m-route')).map((el) => {
    const r = el.getBoundingClientRect();
    const look = [undefined, '::before', '::after'].map((p) => { const cs = getComputedStyle(el, p); return [cs.transform, cs.opacity, cs.clipPath, cs.filter].join(' '); });
    const attrs = el.getAttributeNames().filter((n) => n !== 'style').map((n) => `${n}=${el.getAttribute(n)}`).join(' ');
    return { name: `${el.tagName.toLowerCase()}.${el.className?.baseVal ?? el.className}`, box: [r.left + scrollX, r.top + scrollY, r.width, r.height], look: look.join('|'), style: el.getAttribute('style') ?? '', attrs, text: el.childElementCount ? '' : el.textContent };
  });
}
async function scrollThrough() {
  const frame = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
  for (let y = 0; y < document.documentElement.scrollHeight; y += innerHeight * 0.4) {
    scrollTo({ top: y, behavior: 'instant' });
    await frame();
    await new Promise((r) => setTimeout(r, 40));
  }
  await Motion.done;
  scrollTo({ top: 0, behavior: 'instant' });
  await frame();
  await Motion.done;
}

const LEVELS = ['quiet', 'plotted', 'lively'];
const BUDGETS = { quiet: [0, 0], plotted: [350, 1000], lively: [500, 1400] };

/** The simulated peer changes its note every 12 s. A slow machine can cross
    that moment between two pages that are compared, so the peer stands still. */
function stillPeer() {
  const every = window.setInterval;
  window.setInterval = (fn, ms, ...more) => (ms >= 10000 ? 0 : every(fn, ms, ...more));
}

async function checkMotion(id) {
  const from = failures.length;
  const worst = { box: 0, pixels: 0, inert: 0 };
  for (const page of PAGES) for (const width of [390, 1360]) for (const theme of THEMES) {
    const at = { direction: id, page, theme, width };
    const errors = [];
    const still = await open(specimen(id, page, `?motion=still&theme=${theme}`), width, theme, errors, stillPeer);
    for (const f of await still.evaluate(audit, { phone: width === 390 })) fail({ ...at, level: 'still' }, f.check, f.detail);
    const wanted = await still.evaluate(snapshot), picture = await full(still);
    await still.close();

    for (const level of LEVELS) {
      states++;
      const where = { ...at, level };
      const tab = await open(specimen(id, page, `?motion=${level}&theme=${theme}`), width, theme, errors, stillPeer);
      await tab.evaluate(scrollThrough);
      for (const f of await tab.evaluate(audit, { phone: width === 390 })) fail(where, f.check, f.detail);
      const left = await tab.evaluate(() => document.getAnimations().length + document.querySelectorAll('[data-draw], [data-slide], [data-fold], .m-count, .m-ghost').length);
      if (left) fail(where, 'end-state', `${left} animations or helper parts are left`);
      const now = await tab.evaluate(snapshot);
      if (now.length !== wanted.length) fail(where, 'end-state', `${now.length} elements, Still has ${wanted.length}`);
      else now.forEach((e, i) => {
        const w = wanted[i], off = Math.max(...e.box.map((v, k) => Math.abs(v - w.box[k])));
        worst.box = Math.max(worst.box, off);
        if (off > 0.5) fail(where, 'end-state', `${e.name} is ${off.toFixed(2)} px off`);
        for (const key of ['look', 'style', 'attrs', 'text']) if (e[key] !== w[key]) fail(where, 'end-state', `${e.name} ${key}: ${e[key]} is not ${w[key]}`);
      });
      const diff = await pixels(await full(tab), picture);
      worst.pixels = Math.max(worst.pixels, diff.share);
      if (diff.share > 0.001) fail(where, 'end-state', `${(diff.share * 100).toFixed(3)}% of the pixels differ ${diff.size ?? ''}`);
      await tab.close();
    }

    // Inert: the page without data-motion is the page without the layer.
    const inert = { ...at, level: 'off' };
    const bare = path.join(tmpdir(), `showcase-bare-${process.pid}.html`);
    const [css, js, html] = await Promise.all([path.join(ROOT, 'motion.css'), path.join(ROOT, 'motion.js'), path.join(ROOT, 'dist', `${id}-${page}.html`)].map((f) => readFile(f, 'utf8')));
    const without = html.split(css).join('').split(`<script>${js}</script>`).join('');
    if (without.length !== html.length - css.length - js.length - 17) fail(inert, 'inert', 'the page does not hold the layer once; run build.mjs');
    await writeFile(bare, without);
    const plain = await open(String(pathToFileURL(bare)), width, theme, errors, stillPeer);
    const tab = await open(specimen(id, page), width, theme, errors, stillPeer);
    const [was, is] = [await plain.evaluate(snapshot), await tab.evaluate(snapshot)];
    if (JSON.stringify(was) !== JSON.stringify(is)) fail(inert, 'inert', 'an element differs from the page without the layer');
    if (await tab.evaluate(() => document.getAnimations().length)) fail(inert, 'inert', 'an animation runs');
    const shot = await full(tab);
    const pairs = [['the page without the layer', await full(plain)]];
    if (BEFORE) pairs.push(['the before set', await readFile(path.join(BEFORE, `${page}-${width}-${theme}.png`), 'base64')]);
    for (const [name, other] of pairs) {
      const diff = await pixels(shot, other);
      worst.inert = Math.max(worst.inert, diff.count);
      // Two runs of one page can differ in one or two pixels of a diagonal.
      if (diff.count > 8) fail(inert, 'inert', `${diff.count} pixels differ from ${name} ${diff.size ?? ''}`);
    }
    await plain.close();
    await tab.close();
    await rm(bare, { force: true });
    errors.forEach((e) => fail(at, 'script', e));
    console.log(`${id} ${page} ${width} ${theme}: ${failures.length - from} failures so far`);
  }
  console.log(`${id} end state: ${worst.box.toFixed(3)} px and ${(worst.pixels * 100).toFixed(4)}% of the pixels at most; inert: ${worst.inert} pixels at most`);

  for (const level of LEVELS) for (const page of ['decision', 'console']) {
    try { await smoke(id, page, level); } catch (e) { fail({ direction: id, page, width: 390, level }, 'interaction', `the test stopped: ${String(e).slice(0, 160)}`); }
  }

  // The marks of a direction. The report holds the paired chart: its shared
  // parts come to the same end state, and Scrub takes them with their column.
  if (MARKS[id]) for (const theme of THEMES) for (const level of ['plotted', 'lively']) {
    states++;
    const where = { direction: id, page: 'report, marked', theme, width: 390, level }, errors = [];
    const still = await open(specimen(id, 'report', `?motion=still&theme=${theme}`), 390, theme, errors, stillPeer, MARKS[id]);
    const picture = await full(still);
    await still.close();
    const tab = await open(specimen(id, 'report', `?motion=${level}&theme=${theme}`), 390, theme, errors, stillPeer, MARKS[id]);
    await tab.evaluate(scrollThrough);
    for (const f of await tab.evaluate(audit, { phone: true })) fail(where, f.check, f.detail);
    const left = await tab.evaluate(() => document.getAnimations().length + document.querySelectorAll('[data-draw], [data-slide], [data-fold], .m-count, .m-ghost').length);
    if (left) fail(where, 'end-state', `${left} animations or helper parts are left`);
    const both = await tab.$$eval('.chart[data-type="paired"] .bar[data-role="both"]', (all) => all.filter((e) => getComputedStyle(e).fill !== 'none' && e.getBoundingClientRect().height > 2).length);
    if (both !== 7) fail(where, 'end-state', `${both} shared parts have a fill, not 7`);
    const diff = await pixels(await full(tab), picture);
    if (diff.share > 0.001) fail(where, 'end-state', `${(diff.share * 100).toFixed(3)}% of the pixels differ ${diff.size ?? ''}`);
    const spot = await tab.$eval('.chart[data-type="paired"] .chart-svg', (e) => { e.scrollIntoView({ block: 'center' }); const r = e.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; });
    await tab.touchscreen.tap(spot.x, spot.y);
    await sleep(250);
    const snap = await tab.$$eval('.chart[data-type="paired"][data-scrub] .bar', (all) => ({ on: all.filter((e) => 'snap' in e.dataset).map((e) => e.dataset.role).sort().join(' '), dim: all.filter((e) => !('snap' in e.dataset) && +getComputedStyle(e).opacity < 0.5).length, bars: all.length }));
    if (snap.on !== 'both comparison focal' || snap.dim !== snap.bars - 3) fail(where, 'scrub', `the column in view holds ${snap.on || 'nothing'}; ${snap.dim} of ${snap.bars} bars are dim`);
    errors.forEach((e) => fail(where, 'script', e));
    await tab.close();
    console.log(`${id} report, marked ${theme} ${level}: ${failures.length - from} failures so far`);
  }

  // Reduced motion wins over the level.
  for (const page of PAGES) {
    const where = { direction: id, page, width: 390, level: 'lively, reduced motion' };
    const tab = await browser.newPage();
    await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[390] });
    await tab.emulateMediaFeatures([{ name: 'prefers-reduced-motion', value: 'reduce' }]);
    await tab.evaluateOnNewDocument(() => { window.samples = []; setInterval(() => window.samples.push(document.getAnimations().length), 50); });
    await tab.goto(specimen(id, page, '?motion=lively'), { waitUntil: 'load' });
    await sleep(1500);
    if (page === 'console') {
      await tab.$eval('#tab-queue', (e) => e.click());
      await sleep(400);
      await tab.$eval('#panel-queue .row summary', (e) => e.click());
      await sleep(400);
      if (!(await tab.$('#panel-queue .row details[open]'))) fail(where, 'reduced-motion', 'the row does not open');
    }
    const got = await tab.evaluate(() => ({ level: Motion.level, samples: window.samples }));
    if (got.level !== 'still') fail(where, 'reduced-motion', `the level is ${got.level}`);
    if (got.samples.length < 10 || got.samples.some(Boolean)) fail(where, 'reduced-motion', `${got.samples.length} samples, ${Math.max(...got.samples)} animations at most`);
    for (const f of await tab.evaluate(motionCheck)) fail(where, f.check, f.detail);
    await tab.close();
  }

  // The reading budget of the first phone screen.
  for (const level of LEVELS) for (const page of PAGES) {
    const where = { direction: id, page, width: 390, level };
    const tab = await open(specimen(id, page, `?motion=${level}&hold=1`), 390, 'light', []);
    const [text, numbers] = BUDGETS[level];
    const late = await tab.evaluate(lateText, text);
    if (late.length) fail(where, 'reading-budget', `at ${text} ms: ${late.join('; ')}`);
    const rolling = await tab.evaluate((ms) => {
      Motion.seek(ms);
      return [...document.querySelectorAll('.m-count')].filter((e) => e.getBoundingClientRect().top < innerHeight && [...e.querySelectorAll('*')].some((s) => !/^(none|matrix\(1, 0, 0, 1, 0, 0\))$/.test(getComputedStyle(s).transform) || +getComputedStyle(s).opacity < 0.999)).map((e) => e.previousSibling.textContent);
    }, numbers);
    if (rolling.length) fail(where, 'reading-budget', `at ${numbers} ms these numbers roll: ${rolling.join(', ')}`);
    await tab.close();
  }

  // The cost of an arrival on a slow phone. replay() builds and starts it.
  for (const level of ['plotted', 'lively']) {
    const tab = await open(specimen(id, 'report', `?motion=${level}`), 390, 'light', []);
    await tab.evaluate(() => Motion.done);
    await tab.emulateCPUThrottling(4);
    const tasks = await tab.evaluate(async () => {
      const long = [];
      new PerformanceObserver((list) => long.push(...list.getEntries().map((e) => Math.round(e.duration)))).observe({ type: 'longtask' });
      await new Promise((r) => setTimeout(r, 300));
      long.length = 0;
      setTimeout(() => Motion.replay());
      await new Promise((r) => setTimeout(r, 2500));
      return long;
    });
    console.log(`${id} ${level}: report arrival at 390 px, CPU 4 times slower: ${tasks.length} tasks over 50 ms, the longest ${Math.max(0, ...tasks) || 'under 50'} ms`);
    await tab.close();
  }
  console.log(`${id} motion: ${failures.length - from} failures`);
}

/* ---- Story ----------------------------------------------------------- */

const STORY_SIZES = { '390x844': { ...VIEWPORTS[390] }, '390x620': { ...VIEWPORTS[390], height: 620 }, '1360x900': { ...VIEWPORTS[1360] } };
/** What the figure of each step shows, from the brief of the sample page. */
const STORY = [
  { points: 1, pen: 0, target: 0, note: 0, end: 0, values: '2.6' },
  { points: 2, pen: 0.25, target: 0, note: 0, end: 0, values: '2.6 2.1' },
  { points: 3, pen: 0.5, target: 0, note: 1, end: 0, values: '2.6 1.9' },
  { points: 5, pen: 1, target: 1, note: 1, end: 1, values: '2.6' },
  { focal: 0, other: 7, dim: 0, values: '', labels: 'last week 125', shared: '' },
  { focal: 7, other: 7, dim: 0, values: '24 27 31 27 18 12 9', labels: 'last week 125 this week 148', shared: '' },
  { focal: 7, other: 7, dim: 12, values: '31 20', labels: 'last week 125 this week 148', shared: '' },
  { focal: 1, other: 4, dim: 4, values: '14 min', labels: '' },
  { focal: 1, other: 4, dim: 0, values: '1 8 7 14 min 1', labels: '' },
];
/** The steps that show the whole figure. */
const WHOLE = [4, 6, 9];

/** Reads what the reader sees: the current step, and the marks as drawn. */
function readStory() {
  const steps = [...document.querySelectorAll('.scene-steps > li')];
  const at = steps.filter((li) => li.getAttribute('aria-current') === 'step').map((li) => steps.indexOf(li) + 1);
  if (at.length !== 1) return { at };
  const li = steps[at[0] - 1], scene = li.closest('.scene');
  const wide = innerWidth >= 1000;
  const pin = scene.querySelector(wide ? '.scene-figure' : '.scene-pin').getBoundingClientRect(), text = li.querySelector('p').getBoundingClientRect();
  const chart = scene.querySelector('.chart'), all = (sel) => [...chart.querySelectorAll(sel)];
  const seen = (e) => +getComputedStyle(e).opacity > 0.99;
  const drawn = (e) => { const r = e.getBoundingClientRect(); return r.width > 2 && r.height > 2; };
  const shown = (sel) => +all(sel).some(seen);
  const words = (sel) => all(sel).filter(seen).map((e) => e.textContent).join(' ');
  const state = chart.dataset.type === 'line' ? {
    points: all('.point').filter(drawn).length,
    pen: 1 - parseFloat(/calc\(([-\d.]+)%|\s([-\d.]+)%/.exec(getComputedStyle(all('.series-line')[0]).clipPath)?.slice(1).find(Boolean) ?? 0) / 100,
    target: shown('.target-label'), note: shown('.note'), end: shown('.endpoint-label'),
    // The value where the pen stops shows at that step only.
    values: words('.value'),
  } : {
    focal: all('.bar[data-role="focal"]').filter(drawn).length,
    other: all('.bar:not([data-role="focal"], [data-role="both"])').filter(drawn).length,
    dim: all('.bar:not([data-role="both"])').filter((e) => drawn(e) && !seen(e)).length,
    // The shared part of a pair is there with both bars, and dim with them.
    shared: all('.bar[data-role="both"]').map((e, row) => { const [f, c] = ['focal', 'comparison'].map((r) => all(`.bar[data-role="${r}"]`)[row]); return drawn(e) === (drawn(f) && drawn(c)) && seen(e) === seen(f) ? '' : `row-${row}`; }).filter(Boolean).join(' '),
    values: words('.value'), labels: words('.series-label'),
  };
  const order = steps.map((e) => e.dataset.state).join(' ');
  return { at, state, order, y: scrollY, pin: { top: pin.top, bottom: pin.bottom, height: pin.height }, text: { top: text.top, bottom: text.bottom, left: text.left, right: text.right }, wide, sideways: document.documentElement.scrollWidth - innerWidth };
}
/** Scrolls down in small steps and notes where each step becomes current. */
async function walkStory() {
  const frame = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
  const steps = [...document.querySelectorAll('.scene-steps > li')], found = {}, order = [];
  scrollTo({ top: 0, behavior: 'instant' });
  await frame();
  for (let y = 0; y < document.documentElement.scrollHeight - innerHeight + 16; y += 16) {
    scrollTo({ top: y, behavior: 'instant' });
    await frame();
    const now = steps.findIndex((li) => li.hasAttribute('aria-current')) + 1;
    if (now && !(now in found)) { found[now] = scrollY; order.push(now); }
  }
  return { found, order };
}
const jump = (tab, y) => tab.evaluate(async (top) => {
  const frame = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
  scrollTo({ top, behavior: 'instant' });
  await frame();
  for (let i = 0; i < 40 && document.getAnimations().length; i++) await new Promise((r) => setTimeout(r, 50));
  await frame();
}, y);
/** The whole story as attributes and inline styles: what a move may not leave. */
const storyMarks = (tab) => tab.evaluate(() => [...document.querySelectorAll('.story, .story *')].map((e) => [...e.attributes].map((a) => `${a.name}=${a.value}`).sort().join(' ')).join('\n'));

async function openStory(id, size, query, { theme = 'light', features = [], html, script = true, height, marks } = {}) {
  const tab = await browser.newPage(), errors = [];
  tab.on('pageerror', (e) => errors.push(String(e)));
  tab.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  tab.on('request', (r) => { if (/^https?:/.test(r.url())) errors.push(`a request to ${r.url()}`); });
  await tab.setJavaScriptEnabled(script);
  await tab.setViewport({ deviceScaleFactor: 1, ...STORY_SIZES[size], ...(height ? { height } : {}) });
  await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }, ...features]);
  if (marks) await withMarks(tab, marks);
  await tab.goto(`${html ?? specimen(id, 'story')}?theme=${theme}${query}`, { waitUntil: 'load' });
  if (script) await settle(tab);
  return { tab, errors };
}

/** The plain document: no pin, no tall gap, every word there. */
async function plainStory(tab, where, script) {
  if (script) await tab.evaluate(async () => { await Motion.finish(); await new Promise((r) => setTimeout(r, 300)); });
  const found = await tab.evaluate((drawn) => {
    const out = [], pins = [...document.querySelectorAll('.scene, .scene *')].filter((e) => ['sticky', 'fixed'].includes(getComputedStyle(e).position));
    if (pins.length) out.push(`${pins.length} parts are pinned`);
    for (const scene of document.querySelectorAll('.scene')) {
      const figure = scene.querySelector('.scene-figure').getBoundingClientRect(), list = [...scene.querySelectorAll('.scene-steps > li > p')].map((p) => p.getBoundingClientRect());
      let end = figure.bottom;
      for (const r of list) { if (r.top < end) out.push('a text overlaps the part before it'); if (r.top - end > 64) out.push(`a gap of ${Math.round(r.top - end)} px`); end = r.bottom; }
    }
    for (const p of document.querySelectorAll('.scene-steps p, .claim, .source')) if (!p.checkVisibility({ visibilityProperty: true, opacityProperty: true })) out.push(`hidden: ${p.textContent.slice(0, 30)}`);
    if (document.querySelector('.story [aria-current], .story [data-off], .story [data-dim], .story [data-mute], .story [data-partial]')) out.push('a state is left');
    if (drawn) for (const e of document.querySelectorAll('.story .chart-svg :is(text, .bar, .point)')) if (+getComputedStyle(e).opacity < 1 || !e.getBoundingClientRect().width) out.push('a mark is hidden');
    return out;
  }, script);
  for (const f of new Set(found)) fail(where, 'plain', f);
}

async function checkStory(id) {
  const from = failures.length;
  // Then again with the marks of the direction, at the two full sizes.
  for (const marks of ['', MARKS[id]]) for (const size of Object.keys(STORY_SIZES)) for (const theme of THEMES) {
    if (marks === undefined || (marks && size === '390x620')) continue;
    states++;
    const where = { direction: id, page: marks ? 'story, marked' : 'story', theme, width: size }, height = STORY_SIZES[size].height;
    const { tab, errors } = await openStory(id, size, '&motion=plotted', { theme, marks });
    const { found, order } = await tab.evaluate(walkStory);
    if (order.join() !== STORY.map((_, i) => i + 1).join()) { fail(where, 'steps', `the order is ${order.join(' ')}`); continue; }
    let share = 0, worst = 0, room = Infinity, first = null;
    for (let n = 1; n <= STORY.length; n++) {
      await jump(tab, found[n]);
      const got = await tab.evaluate(readStory), want = STORY[n - 1];
      if (got.at.join() !== String(n)) { fail(where, 'current', `step ${n}: current is ${got.at.join(' ')}`); continue; }
      if (got.order !== STORY.map((_, i) => (i < n - 1 ? 'done' : i === n - 1 ? 'now' : 'next')).join(' ')) fail(where, 'current', `step ${n}: the route is ${got.order}`);
      if (got.sideways > 0) fail(where, 'overflow', `step ${n}: ${got.sideways} px`);
      for (const key of Object.keys(want)) if (typeof want[key] === 'number' ? Math.abs(want[key] - got.state[key]) > 0.01 : want[key].split(' ').sort().join() !== got.state[key].split(' ').sort().join()) fail(where, 'figure', `step ${n}: ${key} is ${got.state[key]}, not ${want[key]}`);
      if (got.text.bottom > height || got.text.top < 0 || (!got.wide && got.text.top < got.pin.bottom)) fail(where, 'text', `step ${n}: the text spans ${Math.round(got.text.top)} to ${Math.round(got.text.bottom)}, the figure ends at ${Math.round(got.pin.bottom)}`);
      room = Math.min(room, height - got.text.bottom);
      share = Math.max(share, got.pin.height / height);
      if (!got.wide && got.pin.height > height * 0.48) fail(where, 'pin', `step ${n}: the figure takes ${(got.pin.height / height * 100).toFixed(1)}%`);
      if (got.wide && got.pin.height > height * 0.86) fail(where, 'pin', `step ${n}: the figure is taller than its place`);
      for (const f of await tab.evaluate(audit, { phone: !got.wide })) fail(where, f.check, `step ${n}: ${f.detail}`);
      if (n === 1) first = JSON.stringify(got.state);
      // With the marks on, the part that a pair shares has a fill.
      if (marks && n === 6) {
        const both = await tab.$$eval('.chart[data-type="paired"] .bar[data-role="both"]', (all) => all.filter((e) => getComputedStyle(e).fill !== 'none' && e.getBoundingClientRect().height > 2).length);
        if (both !== 7) fail(where, 'figure', `step 6: ${both} shared parts have a fill, not 7`);
      }

      // Step 3 shows a part of the figure: there the test must see a difference.
      if (WHOLE.includes(n) || n === 3) {
        // The same drawing with the story switched off on every mark.
        const shoot = () => tab.screenshot({ type: 'png', encoding: 'base64' });
        const ours = await shoot();
        await tab.evaluate((i) => {
          const sheet = Object.assign(document.createElement('style'), { id: 'plain', textContent: '#plain-svg * { opacity: 1 !important; transform: none !important; clip-path: none !important; transition: none !important; } #plain-svg [data-mute] { display: none; }' });
          document.head.append(sheet);
          document.querySelectorAll('.scene-steps > li')[i].closest('.scene').querySelector('.chart-svg').id = 'plain-svg';
        }, n - 1);
        await settle(tab);
        const diff = await pixels(ours, await shoot());
        await tab.evaluate(() => { document.getElementById('plain').remove(); document.getElementById('plain-svg').removeAttribute('id'); });
        if (n === 3 && diff.count < 200) fail(where, 'whole', `the test is blind: ${diff.count} pixels at step 3`);
        if (n !== 3) worst = Math.max(worst, diff.count);
        if (n !== 3 && diff.count > 40) fail(where, 'whole', `step ${n}: ${diff.count} pixels differ from the plain figure`);
      }
    }
    // Back to the first step, then fast to the end and back.
    await jump(tab, found[1]);
    if (JSON.stringify((await tab.evaluate(readStory)).state) !== first) fail(where, 'back', 'the first state does not return');
    const before = await storyMarks(tab);
    const busy = await tab.evaluate(async (back) => {
      let most = 0;
      const wait = () => new Promise((r) => requestAnimationFrame(r));
      const bottom = document.documentElement.scrollHeight - innerHeight;
      for (const path of [(t) => t * bottom, (t) => (1 - t) * bottom]) for (let t = 0; t <= 1; t += 0.04) {
        scrollTo({ top: path(t), behavior: 'instant' });
        await wait();
        // One clock for each property of each mark: nothing queues.
        const count = new Map();
        for (const a of document.getAnimations()) if (a instanceof CSSTransition) { const of = count.get(a.effect.target) ?? {}; const key = `${a.effect.pseudoElement ?? ''}${a.transitionProperty}`; of[key] = (of[key] ?? 0) + 1; most = Math.max(most, of[key]); count.set(a.effect.target, of); }
      }
      scrollTo({ top: back, behavior: 'instant' });
      return most;
    }, found[1]);
    if (busy > 1) fail(where, 'queue', `${busy} moves of one property at once`);
    await jump(tab, found[1]);
    if ((await storyMarks(tab)) !== before) fail(where, 'left-over', 'attributes or styles differ after a fast scroll');

    // Scrub works in the pinned figure, but only when the figure is whole.
    for (const [n, whole] of [[2, false], [4, true]]) {
      await jump(tab, found[n]);
      const spot = await tab.$eval('.scene .chart-svg', (e) => { const r = e.getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; });
      if (size.startsWith('390')) await tab.touchscreen.tap(spot.x, spot.y);
      else { await tab.mouse.move(spot.x - 40, spot.y - 4); await tab.mouse.move(spot.x, spot.y); }
      await sleep(200);
      const box = Boolean(await tab.$('.scene .chart[data-scrub] .m-readout'));
      if (box !== whole) fail(where, 'scrub', whole ? 'no value box in the whole pinned figure' : `a value box at step ${n}, before the figure is whole`);
    }
    errors.forEach((e) => fail(where, 'script', e));
    await tab.close();
    console.log(`${id} story${marks ? ', marked' : ''} ${size} ${theme}: the figure takes ${(share * 100).toFixed(1)}% at most, ${Math.round(room)} px under the lowest text, ${worst} pixels differ from the plain figure at most; ${failures.length - from} failures so far`);
  }

  // Quiet and lively come to the same states.
  for (const level of ['quiet', 'lively']) {
    const where = { direction: id, page: 'story', width: '390x844', level };
    const { tab } = await openStory(id, '390x844', `&motion=${level}`);
    const { found } = await tab.evaluate(walkStory);
    for (const n of [9, 3, 7, 1]) {
      await jump(tab, found[n]);
      const { state } = await tab.evaluate(readStory);
      for (const key of Object.keys(STORY[n - 1])) if (typeof state[key] === 'number' && Math.abs(state[key] - STORY[n - 1][key]) > 0.01) fail(where, 'figure', `step ${n}: ${key} is ${state[key]}`);
    }
    await tab.close();
  }

  // Each state is a cut without a level, at Still and with reduced motion.
  for (const [level, query, features] of [['no level', '', []], ['still', '&motion=still', []], ['lively, reduced motion', '&motion=lively', [{ name: 'prefers-reduced-motion', value: 'reduce' }]]]) {
    states++;
    const where = { direction: id, page: 'story', width: '390x844', level };
    const { tab, errors } = await openStory(id, '390x844', query, { features });
    const { found, order } = await tab.evaluate(walkStory);
    if (order.length !== STORY.length) fail(where, 'steps', `the order is ${order.join(' ')}`);
    for (let n = 1; n <= STORY.length; n++) {
      const moves = await tab.evaluate(async (y) => {
        scrollTo({ top: y, behavior: 'instant' });
        let most = 0;
        for (let i = 0; i < 4; i++) { await new Promise((r) => requestAnimationFrame(r)); most = Math.max(most, document.getAnimations().length); }
        const secs = (v) => Math.max(...v.split(',').map((t) => parseFloat(t) * (t.trim().endsWith('ms') ? 0.001 : 1)));
        for (const e of document.querySelectorAll('.story, .story *')) for (const p of [undefined, '::before', '::after']) { const cs = getComputedStyle(e, p); if (secs(cs.transitionDuration) > 0.01 || (cs.animationName !== 'none' && secs(cs.animationDuration) > 0.01)) most++; }
        return most;
      }, found[n]);
      if (moves) fail(where, 'reduced-motion', `step ${n}: ${moves} moves`);
      const { at, state } = await tab.evaluate(readStory);
      if (at.join() !== String(n) || Object.keys(STORY[n - 1]).some((k) => typeof state[k] === 'number' && Math.abs(state[k] - STORY[n - 1][k]) > 0.01)) fail(where, 'figure', `step ${n}: ${JSON.stringify(state)}`);
    }
    errors.forEach((e) => fail(where, 'script', e));
    await tab.close();
  }

  // The plain document: a tall frame, no script, print, a low window.
  const framed = path.join(tmpdir(), `showcase-story-${process.pid}.html`);
  await writeFile(framed, (await readFile(path.join(ROOT, 'dist', `${id}-story.html`), 'utf8')).replace('<html ', '<html data-embedded data-frame="x" '));
  for (const [level, options] of [['tall frame', { html: String(pathToFileURL(framed)), height: 3000 }], ['no script', { script: false }], ['print', {}], ['low window', { height: 400 }]]) for (const size of ['390x844', '1360x900']) {
    states++;
    const where = { direction: id, page: 'story', width: size, level };
    const { tab, errors } = await openStory(id, size, level === 'no script' ? '' : '&motion=plotted', options);
    if (level === 'print') { await jump(tab, 900); await tab.emulateMediaType('print'); await sleep(500); }
    const found = level === 'print' ? await tab.evaluate(() => [...document.querySelectorAll('.scene, .scene *')].some((e) => getComputedStyle(e).position === 'sticky') || [...document.querySelectorAll('.story .chart-svg :is(text:not([data-mute]), .bar, .point)')].some((e) => +getComputedStyle(e).opacity < 1 || !e.getBoundingClientRect().width)) : false;
    if (found) fail(where, 'plain', 'a pin or a hidden mark in print');
    if (level !== 'print') await plainStory(tab, where, level !== 'no script');
    if (size === '390x844' && level !== 'print') {
      const dead = await deadRows(await full(tab));
      if (dead.best > DEAD_ROWS) fail(where, 'dead-space', `${dead.best} px blank at ${dead.at}`);
    }
    errors.forEach((e) => fail(where, 'script', e));
    await tab.close();
  }
  await rm(framed, { force: true });

  // The frame turns tall and back while the page is open.
  const { tab } = await openStory(id, '390x844', '&motion=plotted');
  await jump(tab, 0);
  const was = await storyMarks(tab);
  await tab.evaluate(() => { document.documentElement.dataset.embedded = ''; });
  await settle(tab);
  await plainStory(tab, { direction: id, page: 'story', width: '390x844', level: 'turned plain' }, true);
  await tab.evaluate(() => { delete document.documentElement.dataset.embedded; });
  await jump(tab, 0);
  if ((await storyMarks(tab)) !== was) fail({ direction: id, page: 'story', width: '390x844' }, 'left-over', 'the story differs after a turn to plain and back');
  await tab.close();
  console.log(`${id} story: ${failures.length - from} failures`);
}

/* ---- Sheet ----------------------------------------------------------- */

const SHEET_SIZES = { '390x844': { ...VIEWPORTS[390] }, '390x560': { ...VIEWPORTS[390], height: 560 }, '1360x900': { ...VIEWPORTS[1360] } };
/** The root attributes of the sheet state in round four. */
const SHEET_ON = { 'data-rows': 'sheet', 'data-marks': 'marker overprint', 'data-colours': 'project' };
const ROUTE = ['Queue', 'Running', 'Review', 'Merged'];
const REDUCED = [{ name: 'prefers-reduced-motion', value: 'reduce' }];
/** Pixels that two pictures of one state may differ by. */
const SAME = 8;
/** Room for the frame of a direction under the band of actions. */
const EDGE = 8;

/** Runs before the page. With window.freeze on, each new move of a sheet
    stands at its first frame until the test sets its time. It also counts
    the moves of a sheet. */
function holdMoves() {
  const animate = Element.prototype.animate;
  Object.assign(window, { held: [], freeze: false, moves: 0 });
  Element.prototype.animate = function (...args) {
    const move = animate.apply(this, args);
    if (!this.closest('.sheet, .sheet-dim')) return move;
    window.moves++;
    if (window.freeze) { move.pause(); move.currentTime = 0; window.held.push(move); }
    return move;
  };
}
const freeze = (tab) => tab.evaluate(() => { window.held = []; window.freeze = true; });
/** Sets the held moves to a share of the whole time. */
const holdAt = (tab, share) => tab.evaluate(async (part) => {
  const all = window.held.filter((a) => a.playState !== 'idle'), end = Math.max(0, ...all.map((a) => a.effect.getComputedTiming().endTime));
  for (const a of all) a.currentTime = end * part;
  await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
}, share);
/** Waits until nothing runs. A held move does not run. */
const calm = (tab) => tab.evaluate(async () => {
  const end = performance.now() + 5000;
  for (let quiet = 0; quiet < 4 && performance.now() < end;) {
    await new Promise((r) => setTimeout(() => requestAnimationFrame(r), 20));
    quiet = document.getAnimations().some((a) => a.playState === 'running') ? 0 : quiet + 1;
  }
});
/** Lets the held moves run to their end. */
const letGo = async (tab) => {
  await tab.evaluate(() => {
    window.freeze = false;
    for (const a of window.held.splice(0)) if (a.playState === 'paused') { if (a.currentTime >= a.effect.getComputedTiming().endTime) a.finish(); else a.play(); }
  });
  await tab.waitForFunction(() => !document.querySelector('.sheet-ghost'), { timeout: 5000, polling: 30 }).catch(() => {});
  await calm(tab);
};
const view = (tab) => tab.screenshot({ type: 'png', encoding: 'base64' });
/** The whole page. In a low window this picture moves the scroll place, so
    put it back. */
const wholePage = async (tab) => {
  const y = await tab.evaluate(() => scrollY);
  // It can also miss a part that is not drawn yet: two pictures must agree.
  let shot = await full(tab);
  for (let i = 0; i < 5; i++) { const next = await full(tab), same = next === shot; shot = next; if (same) break; }
  await tab.evaluate((top) => scrollTo({ top, behavior: 'instant' }), y);
  await calm(tab);
  return shot;
};

/** What a sheet may not leave: the attributes and the order of the board,
    and the children of the body. */
const boardMarks = (tab) => tab.evaluate(() => {
  const line = (e) => { let deep = 0; for (let p = e; p; p = p.parentElement) deep++; return `${deep} ${e.tagName} ${[...e.attributes].map((a) => `${a.name}=${a.value}`).sort().join(' ')} ${e.childElementCount ? '' : e.textContent}`; };
  // A cue of the tabs belongs to pieces.js, which places it when it likes.
  return [...document.querySelectorAll('.board, .board *, body > :not(.scroll-cue)')].map(line).concat([document.documentElement, document.body].map((e) => `${e.tagName} ${e.getAttributeNames().map((n) => `${n}=${e.getAttribute(n)}`).join(' ')}`)).join('\n');
});

/** Reads the open sheet as drawn, and the row that it belongs to. */
function readSheet() {
  const el = document.querySelector('dialog.sheet');
  if (!el) return null;
  const text = (sel, from) => from.querySelector(sel)?.textContent.trim() ?? null;
  const rect = (e) => { const { left, top, right, bottom } = e.getBoundingClientRect(); return { left, top, right, bottom }; };
  const row = el.closest('li.row'), place = rect(el), clip = getComputedStyle(el).clipPath;
  const n = /^inset\(([^)]*)\)/.exec(clip)?.[1].split(/\s+/).map(parseFloat) ?? [0];
  const [t, r = t, b = t, l = r] = n;
  const spec = [...el.querySelectorAll('.spec > div')].map((d) => `${text('dt', d)}: ${text('dd', d)}`);
  const view = el.querySelector('.sheet-view'), band = [...el.querySelectorAll('.row-body > :is(.actions, .dispatch)')].find((e) => !e.hidden);
  return {
    modal: el.matches(':modal'), count: document.querySelectorAll('dialog.sheet').length, open: document.querySelectorAll('.row details[open]').length,
    label: document.getElementById(el.getAttribute('aria-labelledby'))?.textContent.trim() ?? null,
    id: text('.sheet-bar .row-id', el), back: text('.sheet-back', el), title: text('.sheet-title', el), state: text('.sheet-head .state', el), tone: el.querySelector('.sheet-head .state')?.dataset.state, facts: text('.sheet-head .row-facts', el), spec,
    route: [...el.querySelectorAll('.sheet-route > li')].map((li) => `${text('.sheet-stop', li)} ${li.dataset.state}`), current: [...el.querySelectorAll('[aria-current="step"] .sheet-stop')].map((e) => e.textContent).join(),
    actions: [...el.querySelectorAll('.row-body .actions .btn')].map((e) => e.textContent.trim()),
    place, seen: { left: place.left + l, top: place.top + t, right: place.right - r, bottom: place.bottom - b }, row: rect(row), rowId: row.dataset.id,
    window: { width: document.documentElement.clientWidth, height: innerHeight }, dim: +getComputedStyle(document.querySelector('.sheet-dim')).opacity, y: scrollY,
    view: { top: view.scrollTop, high: view.scrollHeight, seen: view.clientHeight }, band: band && rect(band), focus: el.contains(document.activeElement),
  };
}
/** The same facts from the closed row, read before the sheet opens. */
const readRow = (row) => {
  const text = (sel) => row.querySelector(sel)?.textContent.trim() ?? null;
  const { left, top, right, bottom } = row.getBoundingClientRect();
  return { id: text('.row-id'), title: text('.row-title'), state: text('.state'), tone: row.querySelector('.state').dataset.state, facts: text('.row-facts'), spec: [...row.querySelectorAll('.spec > div')].map((d) => `${d.querySelector('dt').textContent.trim()}: ${d.querySelector('dd').textContent.trim()}`), actions: [...row.querySelectorAll('.actions .btn')].map((b) => b.textContent.trim()), folds: row.querySelectorAll('.row-body summary').length, rect: { left, top, right, bottom } };
};
const unlike = (a, b) => { const [x, y] = [a, b].map((s) => s.split('\n')), i = x.findIndex((l, k) => l !== y[k]); return `"${x[i]}" is now "${y[i]}"`.replace(/\s+/g, ' ').slice(0, 300); };
const near = (a, b, sides, room = 2) => sides.every((side) => Math.abs(a[side] - b[side]) <= room);
const spans = (r) => `${r.left.toFixed(1)}..${r.right.toFixed(1)} by ${r.top.toFixed(1)}..${r.bottom.toFixed(1)}`;

/** One console page, or another page with a board, with the driver's answers
    to it. rows names the row to use in a panel; else it is the first one. */
async function openBoard(id, size, { theme = 'light', level = 'quiet', features = [], attrs = SHEET_ON, html, script = true, page = 'console', rows = {} } = {}) {
  const tab = await browser.newPage(), errors = [], phone = size.startsWith('390');
  tab.on('pageerror', (e) => errors.push(String(e)));
  tab.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  tab.on('request', (r) => { if (/^https?:/.test(r.url())) errors.push(`a request to ${r.url()}`); });
  await tab.setJavaScriptEnabled(script);
  await tab.setViewport({ deviceScaleFactor: 1, ...SHEET_SIZES[size] });
  await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }, ...features]);
  await tab.evaluateOnNewDocument(stillPeer);
  await tab.evaluateOnNewDocument(holdMoves);
  await withRoot(tab, attrs);
  await tab.goto(`${html ?? specimen(id, page)}?theme=${theme}&motion=${level}&rate=1`, { waitUntil: 'load' });
  // The numbers above the board draw when they come into view: see them first.
  if (script) { if (level === 'plotted') await tab.evaluate(scrollThrough); await calm(tab); }
  const summary = (row) => `.row[data-id="${row}"] summary`;
  const spot = (sel, dx = 0.5) => tab.$eval(sel, (e, x) => { const r = e.getBoundingClientRect(); return [r.left + r.width * x, r.top + r.height / 2]; }, dx);
  const press = async (sel, dx) => { const at = await spot(sel, dx); await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at)); };
  /** Shows the first row of a panel in the middle of the window. */
  const goTo = async (panel) => {
    const row = await tab.evaluate((name, own) => {
      const el = [...document.querySelectorAll('[role="tabpanel"][data-name]')].find((p) => p.dataset.name.startsWith(name));
      if (el.hidden) document.getElementById(el.getAttribute('aria-labelledby')).click();
      const first = el.querySelector(own ? `.row[data-id="${own}"]` : '.row:not([hidden])');
      first.scrollIntoView({ block: 'center', behavior: 'instant' });
      return first.dataset.id;
    }, panel, rows[panel]);
    if (!phone) await tab.focus(summary(row));
    await calm(tab);
    return row;
  };
  const enter = async (row) => { if (phone) await press(summary(row)); else { await tab.focus(summary(row)); await tab.keyboard.press('Enter'); } };
  const leave = async () => { if (phone) await press('.sheet-back'); else await tab.keyboard.press('Escape'); };
  const read = () => tab.evaluate(readSheet);
  const row = (name) => tab.$eval(`.row[data-id="${name}"]`, readRow);
  return { tab, errors, phone, summary, spot, press, goTo, enter, leave, read, row };
}

/** Nothing of a sheet is left, and the focus is back on the row. */
async function closed({ tab }, row, bad, what) {
  const left = await tab.evaluate((name) => ({ parts: document.querySelectorAll('.sheet, .sheet-dim, .sheet-ghost').length, // A number of the page can wait for a scroll with a paused move.
    moves: document.getAnimations().filter((a) => a.playState === 'running' || a.effect.target?.closest('.board, .sheet, .sheet-dim')).map((a) => `${a.transitionProperty ?? a.animationName ?? 'move'} of ${a.effect.target?.className || a.effect.target?.tagName}`).join(', '), focus: document.activeElement === document.querySelector(`.row[data-id="${name}"] summary`) }), row);
  if (left.parts) bad('left-over', `${what}: ${left.parts} parts of the sheet are left`);
  if (left.moves) bad('left-over', `${what}: moves are left: ${left.moves}`);
  if (!left.focus) bad('focus', `${what}: the focus is not on the row`);
}

/** Opens and closes a row of each panel, with every frame that matters. A
    page of its own gives its route, and the row that has the most text. */
async function sheetPass(id, o, bad) {
  const page = await openBoard(id, o.size, o);
  const { tab, errors, phone } = page;
  const worst = { open: 0, close: 0, page: 0 }, route = o.route ?? ROUTE;
  for (const panel of o.panels ?? ROUTE) {
    const say = (check, detail) => bad(check, `${panel}: ${detail}`);
    const row = await page.goTo(panel), want = await page.row(row);
    const marks = await boardMarks(tab), whole = await wholePage(tab);
    // The focus ring is no part of a move: it comes back with the focus.
    if (!phone) await tab.evaluate(() => document.activeElement.blur());
    const before = await view(tab);
    if (!o.cut) await freeze(tab);
    await tab.evaluate(() => { window.moves = 0; });
    await page.enter(row);
    const start = await page.read();
    if (!start?.modal) { say('open', 'no modal dialog'); break; }
    if (o.cut) {
      const n = await tab.evaluate(() => window.moves + document.getAnimations().length);
      if (n) say('cut', `${n} moves at the open`);
    } else {
      // 3. The first frame is the row, and the last frame is the place.
      const part = { ...want.rect, left: Math.max(want.rect.left, start.place.left), right: Math.min(want.rect.right, start.place.right) };
      if (!near(start.seen, part, phone ? ['left', 'top', 'right', 'bottom'] : ['top', 'bottom', 'left', 'right'])) say('first-frame', `it shows ${spans(start.seen)}, the row is ${spans(part)}`);
      if (start.dim > 0.01) say('first-frame', `the dim starts at ${start.dim}`);
      await holdAt(tab, 1);
      await calm(tab);
      const end = await page.read();
      if (!near(end.seen, end.place, ['left', 'top', 'right', 'bottom'], 0.5)) say('last-frame', `it shows ${spans(end.seen)} of ${spans(end.place)}`);
      const still = await view(tab);
      await letGo(tab);
      const diff = await pixels(still, await view(tab));
      worst.open = Math.max(worst.open, diff.count);
      if (diff.count > SAME) say('pop', `the open sheet differs by ${diff.count} pixels from the end of its move`);
    }
    await calm(tab);

    // 1. What the sheet holds. 2. Where it is.
    const got = await page.read();
    for (const key of ['id', 'title', 'state', 'tone', 'facts']) if (got[key] !== want[key]) say('content', `${key} is ${got[key]}, not ${want[key]}`);
    if (got.label !== want.title) say('content', `the dialog is called ${got.label}`);
    if ((o.page ? !got.spec.length : got.spec.length !== 4) || got.spec.join() !== want.spec.join()) say('content', `the facts are ${got.spec.join(', ')}`);
    if (!want.actions.length || got.actions.join() !== want.actions.join()) say('content', `the actions are ${got.actions.join(', ')}, not ${want.actions.join(', ')}`);
    // A state that is no stage of the work has no route.
    const at = route.indexOf(panel), stops = at < 0 ? [] : route.map((name, i) => `${name} ${i < at ? 'done' : i === at ? 'now' : 'next'}`);
    if (got.route.join() !== stops.join() || got.current !== (at < 0 ? '' : panel)) say('route', `the route is ${got.route.join(', ')}, current ${got.current || 'none'}`);
    if (!got.back?.startsWith(`Back to ${panel}`)) say('content', `the back control says ${got.back}`);
    if (got.open || got.count !== 1) say('open', `${got.open} folds are open, ${got.count} sheets`);
    const { width, height } = got.window, home = { left: phone ? 0 : width - 560, top: 0, right: width, bottom: height };
    if (!near(got.place, home, ['left', 'top', 'right', 'bottom'], 1)) say('place', `the sheet is at ${spans(got.place)}, not ${spans(home)}`);
    if (!phone && (got.row.left > got.place.left - 200 || got.dim < 0.99)) say('place', 'the list is not in view beside the sheet');

    const flash = await tab.evaluate((name) => [`.row[data-id="${name}"] summary`, '.sheet-back'].filter((sel) => getComputedStyle(document.querySelector(sel)).webkitTapHighlightColor !== 'rgba(0, 0, 0, 0)'), row);
    if (flash.length) say('first-frame', `the browser flashes on a tap of ${flash.join(' and ')}`);

    // 12. The audit of a page, and the band of actions.
    for (const f of await tab.evaluate(audit, { phone })) say(f.check, f.detail);
    const low = async (when) => { const { band } = await page.read(); if (!band || (phone && height - band.bottom > EDGE) || band.bottom > height + 1 || band.top < 0) say('band', `${when}: the actions are at ${band ? spans(band) : 'no place'}`); };
    await low('at the start');
    if (height === 560 && (!o.page || row === o.rows?.[panel]) && got.view.high - got.view.seen < 40) say('band', 'the body does not scroll in a low window');
    await tab.$eval('.sheet-view', (e) => { e.scrollTop = 9999; });
    await settle(tab);
    await low('at the end');
    await tab.$eval('.sheet-view', (e) => { e.scrollTop = 0; });

    // 4. The focus is in the sheet, and Tab stays there both ways.
    if (!got.focus) say('focus', 'the focus is not in the sheet');
    const controls = want.actions.length + 1 + want.folds;
    for (const shift of [false, true]) {
      if (shift) await tab.keyboard.down('Shift');
      let out = false;
      const seen = new Set();
      for (let i = 0; i < Math.max(8, controls + 1); i++) { await tab.keyboard.press('Tab'); const now = await tab.evaluate(() => (document.activeElement.closest('.sheet') ? [...document.querySelectorAll('.sheet *')].indexOf(document.activeElement) : null)); if (now === null) out = true; else seen.add(now); }
      if (shift) await tab.keyboard.up('Shift');
      if (out) say('focus', `${shift ? 'Shift Tab' : 'Tab'} leaves the sheet`);
      if (seen.size !== controls) say('focus', `Tab finds ${seen.size} controls, not ${controls}`);
    }

    // The keys turn focus rings on. A tap on the title turns them off again.
    if (phone) await page.press('.sheet-title');

    // 5. The list is inert. A press on another row opens nothing.
    const other = await tab.evaluate(() => {
      const sheet = document.querySelector('.sheet');
      for (const row of document.querySelectorAll('[role="tabpanel"]:not([hidden]) .row:not([hidden])')) {
        const r = row.querySelector('summary').getBoundingClientRect(), x = r.left + 24, y = r.top + r.height / 2;
        if (row.contains(sheet) || y < 70 || y > innerHeight - 8) continue;
        const hit = document.elementFromPoint(x, y);
        if (!sheet.contains(hit)) return { hit: hit?.className || hit?.tagName };
        if (!hit.closest('button, a, summary')) return { x, y };
      }
      return {};
    });
    if (other.hit) say('inert', `a point of another row is ${other.hit}`);
    else if (other.x) {
      await (phone ? tab.touchscreen.tap(other.x, other.y) : tab.mouse.click(other.x, other.y));
      await calm(tab);
      const now = await page.read();
      if ((now?.count ?? 0) > 1 || (now && now.rowId !== row) || await tab.$('.row details[open]')) say('inert', 'a press on another row opens it');
      // On a wide window that press is on the dimmed list, so it closes.
      if (phone && !now) say('inert', 'a tap in the sheet closes it');
      if (!phone && now) say('dismiss', 'a click on the dimmed list does not close the sheet');
      if (!now) { await closed(page, row, say, 'after the click on the list'); await tab.mouse.move(2, 2); await page.enter(row); await calm(tab); }
    }
    if (!await page.read()) { say('open', 'the sheet does not open again'); break; }

    // 6. The close: into the row, with no pop, and nothing is left.
    if (!o.cut) await freeze(tab);
    await tab.evaluate(() => { window.moves = 0; });
    await page.leave();
    if (o.cut) {
      const n = await tab.evaluate(() => window.moves + document.getAnimations().length);
      if (n) say('cut', `${n} moves at the close`);
    } else {
      await holdAt(tab, 1);
      await calm(tab);
      const end = await page.read();
      if (!end) say('last-frame', 'the sheet closes with no move');
      else {
        const part = { ...want.rect, left: Math.max(want.rect.left, end.place.left), right: Math.min(want.rect.right, end.place.right) };
        if (!near(end.seen, part, ['left', 'top', 'right', 'bottom'])) say('last-frame', `the close ends at ${spans(end.seen)}, the row is ${spans(part)}`);
      }
      const diff = await pixels(before, await view(tab));
      worst.close = Math.max(worst.close, diff.count);
      if (diff.count > SAME) say('pop', `the end of the close differs by ${diff.count} pixels from the page before`);
      await letGo(tab);
    }
    await calm(tab);
    await closed(page, row, say, 'after the close');
    const now = await boardMarks(tab);
    if (now !== marks) say('left-over', `the board differs: ${unlike(marks, now)}`);
    const diff = await pixels(whole, await wholePage(tab));
    worst.page = Math.max(worst.page, diff.count);
    if (diff.count > SAME) {
      say('left-over', `the page differs by ${diff.count} pixels`);
      if (process.env.SHEET_SHOTS) for (const [name, shot] of [['before', whole], ['after', await wholePage(tab)]]) await writeFile(path.join(process.env.SHEET_SHOTS, `${o.size}-${o.theme}-${o.level}-${panel}-${name}.png`), Buffer.from(shot, 'base64'));
    }
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return worst;
}

/** 7. An input turns a move round, from the place where it is. */
async function sheetTurn(id, o, bad) {
  const page = await openBoard(id, o.size, o), { tab } = page;
  const row = await page.goTo(o.panels?.[0] ?? 'Running'), marks = await boardMarks(tab);
  const jumpOf = (a, b) => Math.max(...['left', 'top', 'right', 'bottom'].map((side) => Math.abs(a.seen[side] - b.seen[side])), Math.abs(a.dim - b.dim) * 100);
  const turn = async (what, act) => {
    await holdAt(tab, 0.4);
    const was = await page.read();
    // The new moves stand at their first frame: it is where the old one was.
    await act();
    const now = await page.read();
    if (!was || !now) return bad('turn', `${what}: no sheet in the move`);
    if (Math.min(...['top', 'bottom'].map((side) => Math.abs(was.seen[side] - was.place[side]))) < 1) bad('turn', `${what}: the test is blind, the move is over at 40%`);
    if (jumpOf(was, now) > 1.5) bad('turn', `${what}: it jumps by ${jumpOf(was, now).toFixed(1)}`);
    await letGo(tab);
  };
  await freeze(tab);
  await page.enter(row);
  await turn('open, then close', page.leave);
  if (await page.read()) bad('turn', 'the sheet stays open after a close in its opening');
  else await closed(page, row, (check, detail) => bad(check, detail), 'after a turned open');
  if ((await boardMarks(tab)) !== marks) bad('turn', 'the board differs after a turned open');
  await page.enter(row);
  await calm(tab);
  await freeze(tab);
  await page.leave();
  await turn('close, then open', () => (page.phone ? page.press(page.summary(row)) : tab.keyboard.press('Enter')));
  const end = await page.read();
  if (!end || !near(end.seen, end.place, ['left', 'top', 'right', 'bottom'], 0.5)) bad('turn', 'the sheet is not open after an open in its closing');
  page.errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 8. The drag of the bar, and a drag in the body. */
async function sheetDrag(id, o, bad) {
  const page = await openBoard(id, o.size, o), { tab } = page, { height } = SHEET_SIZES[o.size];
  const row = await page.goTo(o.panels?.[0] ?? 'Running'), marks = await boardMarks(tab);
  const finger = tab.touchscreen;
  /** Moves a finger by steps. At rest it stops before it lifts. */
  const drag = async ([x, y], by, steps, { rest, look } = {}) => {
    const seen = [];
    await finger.touchStart(x, y);
    for (let i = 1; i <= steps; i++) {
      await finger.touchMove(x, y + (by * i) / steps);
      if (rest) await sleep(16);
      if (look && i % (steps / 2) === 0) { await settle(tab); seen.push(await page.read()); }
    }
    if (rest) await sleep(160);
    await finger.touchEnd();
    return seen;
  };
  const ready = async () => { if (!await page.read()) await page.enter(row); await calm(tab); };
  const bar = () => page.spot('.sheet-bar', 0.6);

  await ready();
  // The sheet starts after a few pixels, then it moves as far as the finger.
  const [half, held] = await drag(await bar(), 120, 24, { rest: true, look: true });
  if (Math.abs(held.place.top - half.place.top - 60) > 1.5) bad('drag', `the sheet moves ${(held.place.top - half.place.top).toFixed(1)} with a finger that moves 60`);
  if (held.place.top < 100 || held.place.top > 120) bad('drag', `the sheet is at ${held.place.top.toFixed(1)} under a finger that moved 120`);
  if (held.dim > 0.95) bad('drag', 'the dim does not follow the finger');
  await calm(tab);
  const back = await page.read();
  if (!back || Math.abs(back.place.top) > 0.5) bad('drag', 'a short drag does not come back');

  await ready();
  await drag(await bar(), Math.round(height * 0.45), 10, { rest: true });
  await calm(tab);
  if (await page.read()) bad('drag', 'a long drag does not close the sheet');
  else await closed(page, row, (check, detail) => bad(check, detail), 'after a long drag');
  if ((await boardMarks(tab)) !== marks) bad('drag', 'the board differs after a drag');

  await ready();
  await drag(await bar(), 110, 4);
  await calm(tab);
  if (await page.read()) bad('drag', 'a fast short drag does not close the sheet');

  await ready();
  const place = await tab.$eval('.sheet-view', (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height * 0.55]; });
  const first = await page.read();
  await drag(place, -170, 10, { rest: true });
  await calm(tab);
  const up = await page.read();
  if (!up) bad('drag', 'a drag up in the body closes the sheet');
  else {
    if (first.view.high - first.view.seen > 40 && up.view.top < 30) bad('drag', `a drag in the body scrolls it by ${up.view.top}`);
    if (up.y !== first.y) bad('drag', `a drag in the body moves the list by ${up.y - first.y}`);
    await tab.$eval('.sheet-view', (e) => { e.scrollTop = 0; });
    await drag(place, 260, 10, { rest: true });
    await calm(tab);
    const down = await page.read();
    if (!down || down.place.top || down.y !== first.y) bad('drag', 'a drag down in the body moves the sheet or the list');
  }
  page.errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 9. An action in the sheet says and does what it does in the fold. */
async function sheetAct(id, o, bad) {
  const said = {};
  for (const way of ['fold', 'sheet']) {
    const { 'data-rows': rows, ...others } = SHEET_ON;
    const page = await openBoard(id, o.size, { ...o, attrs: way === 'fold' ? others : SHEET_ON, html: way === 'fold' ? undefined : o.html }), { tab } = page;
    const row = await page.goTo('Running'), at = `.row[data-id="${row}"]`;
    await page.enter(row);
    await calm(tab);
    if (Boolean(await page.read()) !== (way === 'sheet')) bad('action', `no ${way} for the action`);
    // Read the words at each stage, as they stand in the page.
    const stage = () => tab.evaluate((sel) => {
      const words = (e) => e?.textContent.replace(/\s+/g, ' ').trim().replace(/\d+ s\b/, 'N s').replace(/\d\d:\d\d(:\d\d)?/, 'TIME') ?? null, el = document.querySelector(sel);
      return { row: words(el.querySelector('summary')), tone: el.querySelector('summary .state').dataset.state, dispatch: words(el.querySelector('.dispatch .dispatch-what') ?? el.querySelector('.dispatch')), receipt: words(document.querySelector('.actlog > li:last-child')), actions: !el.querySelector('.actions').hidden };
    }, at);
    await tab.$eval(`${at} [data-act="work.hold"]`, (e) => e.scrollIntoView({ block: 'nearest', behavior: 'instant' }));
    await page.press(`${at} [data-act="work.hold"]`);
    const got = [];
    for (const status of ['pending', 'sent', 'acked']) {
      await tab.waitForFunction((s) => document.querySelector('.actlog > li:last-child')?.dataset.status === s, { timeout: 9000, polling: 20 }, status).catch(() => bad('action', `${way}: the action is not ${status}`));
      got.push(await stage());
    }
    await calm(tab);
    got.push(await stage());
    said[way] = JSON.stringify(got, null, 1);
    if (way === 'sheet') {
      const now = await page.read(), own = await page.row(row);
      if (!now) bad('action', 'the sheet closes after an action');
      else {
        for (const key of ['state', 'tone', 'facts']) if (now[key] !== own[key]) bad('action', `the sheet says ${now[key]}, the row says ${own[key]}`);
        if (page.phone && now.window.height - now.band.bottom > EDGE) bad('action', 'the receipt is not in the band');
      }
      // The Undo button that had the focus is gone. The keys still reach the sheet.
      await tab.keyboard.press('Tab');
      if (!(await page.read())?.focus) bad('action', 'Tab does not go back into the sheet after an action');
      await tab.keyboard.press('Escape');
      await calm(tab);
      await closed(page, row, bad, 'after an action');
    }
    page.errors.forEach((e) => bad('script', e));
    await tab.close();
  }
  if (said.fold !== said.sheet) { const [a, b] = [said.fold, said.sheet].map((s) => s.split('\n')); const i = a.findIndex((l, k) => l !== b[k]); bad('action', `the fold gives ${a[i]}, the sheet gives ${b[i]}`); }
  if (!/hold|Hold/.test(said.fold ?? '')) bad('action', 'the test is blind: no receipt in the fold');
}

/** 11. From the input to the last frame of the move. The best of a few: this
    measures the piece, not the machine. A busy machine gets more tries. */
async function sheetTime(id, o, bad) {
  const page = await openBoard(id, o.size, o), { tab } = page, row = await page.goTo(o.panels?.[0] ?? 'Running');
  const time = async (act) => {
    await tab.evaluate((type) => {
      window.took = null;
      addEventListener(type, (e) => {
        let ran = false;
        const look = () => {
          const ghost = document.querySelector('.sheet-ghost');
          if (ran && !ghost) window.took = performance.now() - e.timeStamp;
          else { ran ||= Boolean(ghost); requestAnimationFrame(look); }
        };
        look();
      }, { capture: true, once: true });
    }, page.phone ? 'pointerup' : 'keydown');
    await act();
    const ms = await tab.waitForFunction(() => window.took, { timeout: 4000, polling: 30 }).then((h) => h.jsonValue()).catch(() => Infinity);
    await calm(tab);
    return ms;
  };
  const best = { open: Infinity, close: Infinity }, over = () => best.open > 300 || best.close > 240;
  for (let i = 0; i < 5 || (i < 15 && over()); i++) {
    best.open = Math.min(best.open, await time(() => page.enter(row)));
    best.close = Math.min(best.close, await time(page.leave));
  }
  if (best.open > 300) bad('time', `the open takes ${best.open.toFixed(0)} ms`);
  if (best.close > 240) bad('time', `the close takes ${best.close.toFixed(0)} ms`);
  await tab.close();
  return `open ${best.open.toFixed(0)} ms, close ${best.close.toFixed(0)} ms`;
}

/** 13. Where the piece is off, a row folds and no part of a sheet is there. */
async function sheetOff(id, o, bad) {
  const { 'data-rows': rows, ...others } = SHEET_ON;
  const page = await openBoard(id, o.size, { ...o, script: o.way !== 'no script', attrs: o.way === 'no attribute' ? others : o.way === 'tall frame' ? { ...SHEET_ON, 'data-embedded': '' } : SHEET_ON }), { tab } = page, panel = o.panels?.[0] ?? 'Running';
  if (o.way === 'no script') {
    // A page with no script shows one panel after the other.
    const name = await tab.$eval('[role="tabpanel"]:not([hidden]) .row', (e) => { e.scrollIntoView({ block: 'center' }); return e.dataset.id; });
    await page.press(page.summary(name));
    await sleep(300);
    if (!await tab.$eval(`.row[data-id="${name}"] details`, (e) => e.open)) bad('off', 'the row does not fold open');
  } else {
    const row = await page.goTo(panel);
    if (o.way === 'print') {
      // Paper takes the open sheet away and puts the parts back.
      await page.enter(row);
      await calm(tab);
      if (!await page.read()) bad('off', 'no sheet before print');
      await tab.emulateMediaType('print');
      await sleep(300);
      if (!await tab.$eval(`.row[data-id="${row}"] details > .row-body .actions`, (e) => e.checkVisibility() || e.isConnected).catch(() => false)) bad('off', 'the body is not back in its row');
      if (await tab.$('.sheet, .sheet-dim')) bad('off', 'a sheet is on paper');
    }
    await page.enter(row);
    await calm(tab);
    if (!await tab.$eval(`.row[data-id="${row}"] details`, (e) => e.open)) bad('off', 'the row does not fold open');
    if (await tab.$('summary[aria-haspopup]')) bad('off', 'a row still says that it opens a dialog');
    await page.enter(row);
    await calm(tab);
    if (await tab.$eval(`.row[data-id="${row}"] details`, (e) => e.open)) bad('off', 'the row does not fold shut');
  }
  if (await tab.$('.sheet, .sheet-dim, .sheet-ghost, dialog.sheet')) bad('off', 'a part of a sheet is in the page');
  page.errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 15. The sheet in the frames of round four, and in a sandboxed host. */
async function sheetHost(o, bad) {
  const file = o.file ?? path.join(ROOT, '..', 'survey-round-4.html'), body = await readFile(file);
  const server = createServer((req, res) => {
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(req.url === '/host' ? `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{display:block;border:0;width:390px;height:700px}</style><iframe id="host" src="/" sandbox="allow-scripts"></iframe>` : req.url === '/' ? body : '');
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const base = `http://127.0.0.1:${server.address().port}`;
  const tab = await browser.newPage(), errors = [], phone = o.width < 760;
  try {
    tab.on('pageerror', (e) => errors.push(String(e)));
    tab.on('console', (m) => m.type() === 'error' && !/favicon/.test(m.text() + m.location().url) && errors.push(m.text()));
    await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: o.theme ?? 'light' }]);
    await tab.setViewport({ deviceScaleFactor: 1, width: o.width, height: o.height, ...(phone ? { isMobile: true, hasTouch: true } : {}) });
    await tab.goto(`${base}${o.sandbox ? '/host' : '/'}`, { waitUntil: 'load' });
    const top = o.sandbox ? await (await tab.$('#host')).contentFrame() : tab.mainFrame();
    const ready = () => top.waitForFunction(() => document.querySelector('iframe[data-state="ready"]') && !document.querySelector('.set[data-pending]'), { timeout: 20000, polling: 50 });
    await ready();
    if (o.form) { await top.$eval(`.seg[data-key="f"] button[value="${o.form}"]`, (e) => e.click()); await sleep(100); await ready(); await sleep(200); }
    const frames = await top.$$('.frame iframe');
    for (const [i, handle] of frames.entries()) {
      const inner = await handle.contentFrame(), say = (check, detail) => bad(check, `frame ${i + 1}: ${detail}`);
      // A frame can be scaled: the driver finds each point by itself.
      const point = async (sel, dx = 0.5) => {
        const box = await handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; });
        const [x, y] = await inner.$eval(sel, (e, part) => { const r = e.getBoundingClientRect(); return [r.left + r.width * part, r.top + r.height / 2]; }, dx);
        return [box.x + x * box.scale, box.y + y * box.scale];
      };
      const press = async (sel, dx) => { const at = await point(sel, dx); await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at)); };
      const rest = async () => { await sleep(120); await inner.waitForFunction(() => !document.querySelector('.sheet-ghost') && !document.getAnimations().some((a) => a.playState === 'running'), { timeout: 6000, polling: 50 }).catch(() => say('host', 'the frame does not come to rest')); };
      const row = await inner.$eval('#panel-running .row', (e) => { e.scrollIntoView({ block: 'center', behavior: 'instant' }); return e.dataset.id; });
      if (await inner.evaluate(() => document.documentElement.dataset.rows !== 'sheet')) say('host', 'the page does not open at the sheet state');
      await sleep(400);
      const state = () => top.evaluate(() => `${location.hash} ${[...document.querySelectorAll('.seg button[aria-pressed="true"]')].map((b) => b.value).join()} ${document.querySelectorAll('.frame iframe').length}`);
      const was = await state();
      await press(`.row[data-id="${row}"] summary`);
      await rest();
      const got = await inner.evaluate(readSheet);
      if (!got?.modal) { say('host', 'a press on a row opens no sheet'); continue; }
      const { width, height } = got.window, wide = width >= 760, home = { left: wide ? width - 560 : 0, top: 0, right: width, bottom: height };
      if (!near(got.place, home, ['left', 'top', 'right', 'bottom'], 1)) say('host', `the sheet is at ${spans(got.place)} in ${width} by ${height}`);
      if (got.band.bottom > height + 1) say('host', 'the actions are out of the frame');
      o.note?.(`${width} by ${height}`);
      if (!phone) {
        for (const key of ['t', '2', 'ArrowRight', 'ArrowDown', 'v']) await tab.keyboard.press(key);
        await sleep(150);
        if ((await state()) !== was) { say('host-key', `a key in the sheet changes the explorer from ${was} to ${await state()}`); break; }
      }
      await press('.sheet-back');
      await rest();
      const left = await inner.evaluate(() => ({ parts: document.querySelectorAll('.sheet, .sheet-dim').length, focus: document.activeElement?.tagName }));
      if (left.parts) say('host', 'the sheet does not close in the frame');
      if (left.focus !== 'SUMMARY') say('host', `the focus is on ${left.focus} after the close`);
      if (!phone && i === frames.length - 1) {
        // The same key outside a sheet must reach the explorer.
        await tab.keyboard.press('t');
        await sleep(150);
        if ((await state()) === was) say('host-key', 'the test is blind: the key does nothing without a sheet');
      }
    }
    errors.forEach((e) => bad('script', e));
  } finally { await tab.close(); server.close(); }
}

/** Every check of the sheet, or with a break in the page: that a check sees it. */
async function checkSheet(id) {
  const from = failures.length;
  const run = async (level, where, job) => {
    states++;
    const n = failures.length;
    const more = await job((check, detail) => fail({ direction: id, page: 'sheet', level, ...where }, check, detail)).catch((e) => fail({ direction: id, page: 'sheet', level, ...where }, 'script', String(e)));
    console.log(`${id} sheet ${where.width} ${where.theme ?? ''} ${level}: ${typeof more === 'string' ? `${more}, ` : more?.open !== undefined ? `pixels at the end of open ${more.open}, close ${more.close}, page ${more.page}, ` : ''}${failures.length - n} failures`);
  };
  for (const size of Object.keys(SHEET_SIZES)) for (const theme of THEMES) {
    for (const level of ['quiet', 'plotted']) await run(level, { width: size, theme }, (bad) => sheetPass(id, { size, theme, level }, bad));
    await run('still', { width: size, theme }, (bad) => sheetPass(id, { size, theme, level: 'still', cut: true }, bad));
    await run('plotted, reduced motion', { width: size, theme }, (bad) => sheetPass(id, { size, theme, level: 'plotted', features: REDUCED, cut: true }, bad));
  }
  for (const size of ['390x844', '1360x900']) {
    await run('quiet, no marks', { width: size, theme: 'light' }, (bad) => sheetPass(id, { size, attrs: { 'data-rows': 'sheet' } }, bad));
    for (const level of ['quiet', 'plotted']) {
      await run(`${level}, turned`, { width: size }, (bad) => sheetTurn(id, { size, level }, bad));
      await run(`${level}, time`, { width: size }, (bad) => sheetTime(id, { size, level }, bad));
    }
    await run('quiet, action', { width: size }, (bad) => sheetAct(id, { size }, bad));
    for (const way of ['no attribute', 'tall frame', 'no script', 'print']) await run(way, { width: size }, (bad) => sheetOff(id, { size, way }, bad));
  }
  for (const size of ['390x844', '390x560']) for (const level of ['quiet', 'plotted']) await run(`${level}, drag`, { width: size }, (bad) => sheetDrag(id, { size, level }, bad));
  if (id === 'survey') {
    for (const [width, height, form] of [[390, 844, ''], [390, 844, 'desktop'], [1440, 900, 'phone'], [1440, 900, 'desktop'], [1280, 720, 'phone'], [1280, 720, 'desktop']]) await run(`explorer ${form || 'as it opens'}`, { width: `${width}x${height}` }, async (bad) => { const seen = new Set(); await sheetHost({ width, height, form, note: (s) => seen.add(s) }, bad); return `frame ${[...seen].join(', ')}`; });
    await run('sandboxed host', { width: '390x700' }, async (bad) => { const seen = new Set(); await sheetHost({ width: 390, height: 844, sandbox: true, file: path.join(ROOT, 'dist', 'survey-round-4-artifact.html'), note: (s) => seen.add(s) }, bad); return `frame ${[...seen].join(', ')}`; });
  }
  console.log(`${id} sheet: ${failures.length - from} failures`);
}

/** One break for each check: the check that must see it, the words of the
    piece that change, and the test that runs. A break that no check sees is a
    failure: the check is blind. */
const PHONE = '390x844', LOW = '390x560', WIDE = '1360x900';
const pass = (size, more) => (id, html, bad) => sheetPass(id, { size, html, panels: ['Running'], ...more }, bad);
const off = (way) => (id, html, bad) => sheetOff(id, { size: PHONE, html, way }, bad);
const host = (width, height, more) => (id, html, bad, file) => sheetHost({ width, height, file, ...more }, bad);
const BREAKS = [
  ['1', 'open', 'the dialog is not modal', [['el.showModal();', 'el.show();']], pass(PHONE)],
  ['1', 'content', 'the sheet keeps no body', [['late.at(-1).append(body);', '']], pass(WIDE)],
  ['1', 'route', 'no stop is current', [["stop.setAttribute('aria-current', 'step');", '']], pass(PHONE)],
  ['2', 'place', 'a gap over the sheet on a phone', [['position: fixed;\n  inset: 0;', 'position: fixed;\n  inset: 40px 0 0;']], pass(PHONE)],
  ['2', 'place', 'the side sheet is 80 px narrow', [['.sheet { left: auto; width: 560px; }', '.sheet { left: auto; width: 480px; }']], pass(WIDE)],
  ['3', 'first-frame', 'the clip starts 12 px low', [['Math.ceil(r.top) - y', 'Math.ceil(r.top) - y + 12']], pass(PHONE)],
  ['3', 'first-frame', 'the same on a wide window', [['Math.ceil(r.top) - y', 'Math.ceil(r.top) - y + 12']], pass(WIDE)],
  ['3', 'first-frame', 'the browser flashes on a tap', [['.sheet, summary[aria-haspopup] { -webkit-tap-highlight-color: transparent; }', '']], pass(PHONE)],
  ['3', 'last-frame', 'the clip ends 10 px short', [["'inset(0px 0px 0px 0px)'", "'inset(10px 0px 0px 0px)'"]], pass(PHONE)],
  ['4', 'focus', 'the focus is lost after a close', [['summary.focus({ preventScroll: true });', 'document.activeElement.blur();']], pass(WIDE)],
  ['4', 'focus', 'Tab is free', [["e.key === 'Tab'", "e.key === 'None'"]], pass(WIDE)],
  ['5', 'inert', 'a press on the dimmed list opens a row', [['if (e.detail < 2) go(false);', "document.querySelector('[role=\"tabpanel\"]:not([hidden]) .row:nth-child(2) details').open = true;"]], pass(WIDE)],
  ['5', 'dismiss', 'a click on the dimmed list does nothing', [['if (e.detail < 2) go(false);', '']], pass(WIDE)],
  ['6', 'left-over', 'the dim stays', [['dim.remove();', '']], pass(PHONE)],
  ['6', 'left-over', 'the body goes back to another place', [['home.insertBefore(body, next);', 'home.prepend(body);']], pass(PHONE)],
  ['7', 'turn', 'a turned move starts at its end', [['(old || (dragged', '(false || (dragged']], (id, html, bad) => sheetTurn(id, { size: PHONE, html }, bad)],
  ['8', 'drag', 'the sheet moves half as far as the finger', [['`translateY(${y}px)`', '`translateY(${y / 2}px)`']], (id, html, bad) => sheetDrag(id, { size: PHONE, html }, bad)],
  ['8', 'drag', 'a long drag does not close', [['FAR = 0.3', 'FAR = 0.9']], (id, html, bad) => sheetDrag(id, { size: PHONE, html }, bad)],
  ['8', 'drag', 'a fast drag does not close', [['FAST = 0.5', 'FAST = 50']], (id, html, bad) => sheetDrag(id, { size: PHONE, html }, bad)],
  ['9', 'action', 'the sheet takes the click of an action', [['s.anims && s.view.contains(e.target)', 's.view.contains(e.target)']], (id, html, bad) => sheetAct(id, { size: PHONE, html }, bad)],
  ['10', 'cut', 'the sheet moves at Still', [['if (!/quiet|plotted|lively/.test(window.Motion?.level)) return done();', '']], pass(PHONE, { level: 'still', cut: true })],
  ['10', 'cut', 'the sheet moves with reduced motion', [['if (!/quiet|plotted|lively/.test(window.Motion?.level)) return done();', '']], pass(WIDE, { level: 'plotted', features: REDUCED, cut: true })],
  ['11', 'time', 'an open of 420 ms', [['--m-sheet: 240ms;', '--m-sheet: 420ms;']], (id, html, bad) => sheetTime(id, { size: PHONE, html }, bad)],
  ['11', 'time', 'a close of 320 ms', [['--m-sheet-back: 200ms;', '--m-sheet-back: 320ms;']], (id, html, bad) => sheetTime(id, { size: WIDE, html }, bad)],
  ['12', 'band', 'the actions scroll away', [['position: sticky; bottom: 0; margin: 0;', 'margin: 0;']], pass(LOW)],
  ['12', 'touch', 'a low back control', [['.sheet-back { margin-left: -8px;', '.sheet-back { height: 30px; min-height: 0; margin-left: -8px;']], pass(PHONE)],
  ['13', 'off', 'on without the attribute', [["root.dataset.rows === 'sheet' &&", '']], off('no attribute')],
  ['13', 'off', 'on in a tall frame', [["=== 'sheet' && !root.hasAttribute('data-embedded')", "=== 'sheet'"]], off('tall frame')],
  ['13', 'off', 'on in print', [['&& !print.matches', '']], off('print')],
  ['13', 'off', 'a part of a sheet is in the markup', [['</body>', '<div class="sheet" hidden></div></body>']], off('no script')],
  ['15', 'host', 'the dialog does not open in a frame', [['el.showModal();', '']], host(1440, 900), 'frame'],
  ['15', 'host-key', 'the keys leave the sheet', [["hear(el, 'keydown', (e) => e.stopPropagation());", '']], host(1440, 900), 'frame'],
  ['15', 'script', 'an error, in a sandbox', [['el.showModal();', 'el.showModal(); void localStorage.length;']], host(390, 844, { sandbox: true }), 'artifact'],
  ['16', 'pop', 'the text is smoothed in another way at rest', [['will-change: transform;', '']], pass(WIDE)],
  ['16', 'pop', 'the ghost does not dissolve into its row', [["[el, 'opacity', 0, 1, null, last],", '']], pass(WIDE)],
];
async function prove(id, page, breaks, specimenPage, round) {
  const files = { page: path.join(ROOT, 'dist', `${id}-${specimenPage}.html`), ...Object.fromEntries([...REAL, ...STATES].map((name) => [name, path.join(ROOT, 'dist', `${id}-${name}.html`)])), frame: path.join(ROOT, '..', `survey-round-${round}.html`), artifact: path.join(ROOT, 'dist', `survey-round-${round}-artifact.html`), frame7: path.join(ROOT, '..', 'survey-round-7.html'), artifact7: path.join(ROOT, 'dist', 'survey-round-7-artifact.html'), frame8: path.join(ROOT, '..', 'survey-round-8.html'), artifact8: path.join(ROOT, 'dist', 'survey-round-8-artifact.html') };
  const broken = path.join(tmpdir(), `showcase-${page}-${process.pid}.html`);
  for (const [number, check, what, edits, job, kind = 'page'] of breaks) {
    if (ONLY && !ONLY.test(`proof ${number} ${check} ${what}`)) continue;
    states++;
    let html = await readFile(files[kind], 'utf8');
    for (const [from, to, raw] of edits) {
      // In the explorer the piece is a JSON string.
      const [a, b] = !/^(frame|artifact)[78]?$/.test(kind) || raw ? [from, to] : [from, to].map((s) => JSON.stringify(s).slice(1, -1));
      if (!html.includes(a)) throw new Error(`the page has no "${from}"`);
      html = html.replace(a, () => b);
    }
    await writeFile(broken, html);
    const found = [];
    await job(id, String(pathToFileURL(broken)), (name, detail) => found.push({ name, detail }), broken).catch((e) => found.push({ name: 'script', detail: String(e) }));
    const hit = found.find((f) => f.name === check);
    if (!hit) fail({ direction: id, page, level: 'proof' }, `${number} ${check}`, `it does not see: ${what}. It found ${found.map((f) => f.name).join(', ') || 'nothing'}`);
    console.log(`${id} proof ${number} ${check}, ${what}: ${hit ? `seen, "${hit.detail.slice(0, 130)}"` : 'NOT SEEN'}`);
  }
  await rm(broken, { force: true });
}

/* ---- Charts ---------------------------------------------------------- */

const CHART_SIZES = { '390x844': { ...VIEWPORTS[390] }, '390x643': { ...VIEWPORTS[390], height: 643 }, '360x740': { ...VIEWPORTS[390], width: 360, height: 740 }, '1360x900': { ...VIEWPORTS[1360] } };
/** The two states of round five, without their motion level. */
const CHART_STATES = {
  A: { 'data-marks': 'marker overprint', 'data-colours': 'project' },
  B: { 'data-marks': 'marker overprint', 'data-colours': 'project', 'data-density': 'dense' },
};

/** Runs before the page. It reads each figure from its own table, so each
    check compares the drawing with the numbers of the author. */
function chartTools() {
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];
  const cache = new Map();
  let ctx;
  const rgba = (css) => {
    ctx ??= Object.assign(document.createElement('canvas'), { width: 1, height: 1 }).getContext('2d', { willReadFrequently: true });
    if (!cache.has(css)) {
      ctx.clearRect(0, 0, 1, 1);
      ctx.fillStyle = css;
      ctx.fillRect(0, 0, 1, 1);
      cache.set(css, [...ctx.getImageData(0, 0, 1, 1).data]);
    }
    return cache.get(css);
  };
  const lum = (c) => c.slice(0, 3).map((v) => (v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4).reduce((s, v, i) => s + v * [0.2126, 0.7152, 0.0722][i], 0);
  const ratio = (a, b) => { const [x, y] = [lum(rgba(a)), lum(rgba(b))].sort((m, n) => n - m); return (x + 0.05) / (y + 0.05); };
  const ground = (el) => { for (let e = el; e; e = e.parentElement) { const css = getComputedStyle(e).backgroundColor; if (rgba(css)[3] > 252) return css; } return 'white'; };
  const shown = (el) => el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) && !el.closest('.vh');
  /** The words of an element, with one space between two parts. */
  const words = (el) => {
    const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT), out = [];
    while (walk.nextNode()) out.push(walk.currentNode.data);
    return out.join(' ').replace(/·/g, ' ').replace(/\s+/g, ' ').trim();
  };
  const lower = (s) => s[0].toLowerCase() + s.slice(1);
  const known = (s) => Number.isFinite(parseFloat(s));
  const figures = () => $$('.figure').map((el, n) => {
    const table = el.querySelector('table'), chart = el.querySelector('.chart'), meter = el.querySelector('.meter');
    const heads = table ? $$('thead th', table).slice(1).map((th) => th.textContent.trim()) : [];
    const rows = table ? $$('tbody tr', table).map((tr) => ({ name: tr.cells[0].textContent.trim(), cells: [...tr.cells].slice(1).map((c) => c.textContent.trim()), focal: 'focal' in tr.dataset })) : [];
    const set = { ...(table ?? meter)?.dataset }, ends = (set.range ?? '').split(' ').map((s) => heads.indexOf(s)).filter((k) => k >= 0);
    const series = heads.map((_, k) => k).filter((k) => !ends.includes(k)), focal = Math.max(0, heads.indexOf(set.focal));
    const kind = chart ? (ends.length ? 'range' : chart.dataset.type) : meter ? 'meter' : 'table';
    return { n, el, kind, chart, meter, table, heads, rows, set, ends, series, focal, plot: el.querySelector('.chart-plot, .meter-cells, .table[data-bars]'), touch: el.querySelector('.chart-plot, .meter') };
  });
  /** What a touch on row i must say, from the table alone. */
  const wanted = (f, i) => {
    if (f.kind === 'meter') { const { value, max } = f.set, text = `${value} in use ${max - value} free`; return { box: text, voice: text }; }
    const { name, cells } = f.rows[i], unit = f.set.unit ? ` ${f.set.unit}` : '';
    const order = [f.focal, ...f.series.filter((k) => k !== f.focal)], each = order.map((k) => `${lower(f.heads[k])} ${cells[k]}`).join(' ');
    if (f.kind === 'multiples') return { box: name, voice: `${name} ${each}`, heads: cells.map((v, k) => v + (k === f.focal ? unit : '')) };
    let text = f.kind === 'hbars' ? cells[0] + unit : f.series.length > 1 || f.ends.length ? each : cells[0];
    if (f.ends.length) text = known(cells[f.focal]) ? `${text} range ${cells[f.ends[0]]} to ${cells[f.ends[1]]}` : cells[f.focal];
    return { box: `${name} ${text}`, voice: `${name} ${text}` };
  };
  /** The place on the glass that belongs to row i. */
  const spot = (n, i, panel = 0) => {
    const f = figures()[n];
    if (f.kind === 'meter') { const r = f.el.querySelectorAll('.meter-cells i')[i ? f.set.max - 1 : 0].getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + r.height / 2 }; }
    const svg = $$('.chart-svg', f.el)[panel], r = svg.getBoundingClientRect();
    if (f.kind === 'hbars') { const b = $$('.bar', svg)[i].getBoundingClientRect(); return { x: r.left + r.width * 0.6, y: b.top + b.height / 2 }; }
    return { x: r.left + +$$('.tick[data-axis="category"]', svg)[i].getAttribute('x'), y: r.top + r.height * 0.55 };
  };
  const show = (n) => { figures()[n].touch?.scrollIntoView({ block: 'center', behavior: 'instant' }); };
  /** The answer to a touch, as drawn now. */
  const answer = (n) => {
    const f = figures()[n], boxes = $$('.m-readout'), box = boxes[0], r = box?.getBoundingClientRect();
    const over = r && $$('[data-snap]:is(.bar, .point)', f.el).filter(shown).some((el) => { const b = el.getBoundingClientRect(); return b.left < r.right - 1 && r.left < b.right - 1 && b.top < r.bottom - 1 && r.top < b.bottom - 1; });
    return {
      count: boxes.length, home: !!box && f.el.contains(box), box: box ? words(box) : '', over,
      inside: !r || (r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight), rect: r && [r.left, r.top, r.right, r.bottom].map(Math.round).join(' '),
      voice: $$('[aria-live]').filter((e) => !f.el.contains(e)).map(words).filter(Boolean).join(' '),
      heads: $$('.panel-value', f.el).map((e) => e.textContent.trim()),
      hairs: $$('.chart-svg', f.el).map((s) => $$('.m-hair', s).map((h) => new DOMMatrix(getComputedStyle(h).transform).e.toFixed(1)).join()),
      dim: $$('.bar', f.el).filter((e) => !('snap' in e.dataset)).length, bars: $$('.bar', f.el).length,
    };
  };
  window.charts = { $$, rgba, ratio, ground, shown, words, known, figures, wanted, spot, show, answer };
}

/** Checks 1 to 5 on every figure, as drawn. The chart sheet has eight figures,
    and each has a claim and a source of its own words. A page with the words of
    another page can have less (any): the other checks are the same. */
function readCharts({ dense, any }) {
  const { $$, ratio, ground, shown, known, figures } = window.charts;
  const out = [], lies = [], fallback = [], add = (check, detail) => out.push({ check, detail });
  const rect = (el) => el.getBoundingClientRect(), attr = (el, name) => +el.getAttribute(name);
  const root = document.documentElement, all = figures();
  if (root.scrollWidth > root.clientWidth) add('structure', `the page is ${root.scrollWidth} px wide in ${root.clientWidth}`);
  if (any ? !all.length : all.length !== 8) add('structure', `${all.length} figures, not 8`);
  const tone = { focal: [], target: [], context: [], grid: [] };

  for (const f of all) {
    const say = (check, detail) => add(check, `figure ${f.n + 1}, ${f.kind}: ${detail}`);

    // 1. Structure.
    const claim = f.el.querySelector('.claim'), source = f.el.querySelector('.source');
    if (!f.plot || (!any && (!claim || !source))) { say('structure', `no ${!claim ? 'claim' : !source ? 'source' : 'plot'}`); continue; }
    const count = claim?.textContent.trim().split(/\s+/).length;
    if (!any && (count < 8 || count > 14)) say('structure', `the claim has ${count} words`);
    if ((claim && rect(claim).bottom > rect(f.plot).top + 0.5) || (source && rect(f.plot).bottom > rect(source).top + 0.5)) say('structure', 'claim, plot and source are not in this order');
    if (!any && !/^Source: \S/.test(source.textContent.trim())) say('structure', 'the source line does not start with "Source:"');
    if (f.el.querySelector('.key, .legend, .roles')) say('structure', 'a legend');
    // The page clips its sides at a motion level, so ask each part.
    // A grid that scrolls is cut by its own box.
    for (const el of $$('*:not(.unit-view *)', f.el)) if (shown(el) && rect(el).width > 1 && (rect(el).right > root.clientWidth + 0.5 || rect(el).left < -0.5)) { say('structure', `${el.tagName.toLowerCase()} "${el.textContent.trim().slice(0, 20)}" goes over the side of the page`); break; }

    // 2. Fit. The box of a glyph is 2 px less than the box of its line.
    const paper = ground(f.plot), tint = f.el.querySelector('.range') && getComputedStyle(f.el.querySelector('.range')).fill;
    const texts = $$('.chart-svg text, .panel-head > *, .chart-scale, .cell-num, .table[data-bars] tbody th', f.el).filter(shown).map((el) => {
      const r = rect(el), cs = getComputedStyle(el), svg = el instanceof SVGElement;
      return { el, svg, cs, text: el.textContent.trim(), x0: r.left, x1: r.right, y0: r.top + 2, y1: r.bottom - 2 };
    });
    const hit = (a, b) => a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1, plot = rect(f.plot);
    if (!texts.length && f.kind !== 'meter' && !f.el.querySelector('.unit-row')) say('fit', 'no text');
    texts.forEach((t, i) => {
      if (t.x0 < plot.left - 0.5 || t.x1 > plot.right + 0.5 || t.y0 < plot.top - 0.5 || t.y1 > plot.bottom + 0.5) say('fit', `"${t.text}" is out of its plot`);
      const size = parseFloat(t.cs.fontSize), ink = t.svg ? t.cs.fill : t.cs.color;
      if (size < 12) say('fit', `"${t.text}" is ${size} px`);
      const least = Math.min(ratio(ink, paper), tint && t.el.matches('.value') ? ratio(ink, tint) : 99);
      if (least < 4.495) say('fit', `"${t.text}" has ${least.toFixed(2)}:1`);
      for (const o of texts.slice(i + 1)) if (hit(t, o)) say('fit', `"${t.text}" touches "${o.text}"`);
      if (f.kind === 'paired' && t.el.matches('.value, .series-label')) for (const bar of $$('.bar:not([data-role="both"])', f.el)) {
        if (t.el.matches('.value') && bar.dataset.role === t.el.dataset.role) continue;
        const b = rect(bar);
        if (hit(t, { x0: b.left, x1: b.right, y0: b.top, y1: b.bottom })) say('fit', `"${t.text}" touches a bar`);
      }
    });
    for (const el of $$('.bar:is([data-role="focal"], [data-role="comparison"]), .cell-bar, .series-line[data-role="focal"], .meter-cells i', f.el)) {
      const cs = getComputedStyle(el), css = el.matches('.series-line') ? cs.stroke : el.matches('.bar') ? cs.fill : cs.backgroundColor;
      const focal = el.dataset.role === 'focal' || el.closest('tr[data-focal]') || (f.meter && [...el.parentNode.children].indexOf(el) < f.set.value);
      const ownRole = focal || el.dataset.role === 'comparison';
      if (ownRole && ratio(css, paper) < 2.995) say('fit', `the ${focal ? 'focal' : 'comparison'} fill has ${ratio(css, paper).toFixed(2)}:1`);
      if (focal) tone.focal.push([ratio(css, paper), f]);
      else if (el.matches('.cell-bar')) tone.context.push([ratio(css, paper), f]);
    }
    for (const [key, sel, prop] of [['target', '.target', 'stroke'], ['context', '.bar[data-role="ink"]', 'fill'], ['context', '.series-line[data-role="ink"], .baseline', 'stroke'], ['grid', '.gridline', 'stroke']]) for (const el of $$(sel, f.el)) tone[key].push([ratio(getComputedStyle(el)[prop], paper), f]);

    // 3. Integrity.
    const lie = (got, want, what) => { const l = got / want; lies.push(l); if (!(l >= 0.95 && l <= 1.05)) say('integrity', `${what}: lie factor ${l.toFixed(3)}`); };
    const mid = (list) => [...list].sort((a, b) => a - b)[Math.floor(list.length / 2)];
    const number = (text) => parseFloat(text);
    const line = f.el.querySelector('.baseline');
    const axis = $$('.tick[data-axis="value"]', f.el).map((t) => ({ v: number(t.textContent), y: attr(t, 'y') - 4 })).sort((a, b) => a.v - b.v);
    const placeOf = (v) => axis[0].y + ((v - axis[0].v) * (axis.at(-1).y - axis[0].y)) / (axis.at(-1).v - axis[0].v);
    const ticks = $$('.tick[data-axis="category"]', f.el).map((t) => attr(t, 'x'));
    /** The runs of a path, each a list of [x, y]. */
    const runs = (d) => d.split('M').slice(1).map((s) => { const n = s.match(/-?[\d.]+/g).map(Number); return n.flatMap((v, i) => (i % 2 ? [] : [[v, n[i + 1]]])); });
    if (['bars', 'paired', 'hbars'].includes(f.kind)) {
      const bars = $$('.bar:not([data-role="both"])', f.el), per = f.series.length, flat = f.kind === 'hbars';
      if (bars.length !== per * f.rows.length) say('integrity', `${bars.length} bars for ${per * f.rows.length} numbers`);
      const list = bars.map((bar, i) => { const b = bar.getBBox(); return { v: number(f.rows[Math.floor(i / per)].cells[i % per]), long: flat ? b.width : b.height, zero: flat ? b.x : b.y + b.height, name: f.rows[Math.floor(i / per)].name }; });
      const unit = mid(list.map((b) => b.long / b.v)), zero = flat ? attr(line, 'x1') : attr(line, 'y1');
      for (const b of list) {
        lie(b.long, b.v * unit, b.name);
        if (Math.abs(b.zero - zero) > 1) say('integrity', `the bar of ${b.name} starts ${(b.zero - zero).toFixed(1)} px from the zero line`);
        // The value axis says the same as the bars.
        if (!flat) lie(placeOf(0) - placeOf(b.v), b.long, `${b.name} on the axis`);
      }
      if (!flat && axis[0].v !== 0) say('integrity', `the axis starts at ${axis[0].v}`);
    }
    if (f.kind === 'line' || f.kind === 'range') {
      const lines = $$('.series-line', f.el), dots = $$('.point:not(.endpoint-disc)', f.el).map((p) => { const b = p.getBBox(); return { x: b.x + b.width / 2, y: b.y + b.height / 2, role: p.dataset.role }; });
      // Over 20 rows only the end of a line has a point. The line itself is at each value.
      // A value line stands on a whole pixel, up to half a pixel from its value. Under
      // 11 px that is 5% of a height, so there the check is the one of 1 px above.
      const small = any ? 11 : 8;
      const few = f.rows.length > 20, stop = f.rows.findLastIndex((r) => known(r.cells[f.focal]));
      if (lines.length !== f.series.length) say('integrity', `${lines.length} lines for ${f.series.length} series`);
      f.series.filter((k) => k !== f.focal).forEach((k) => f.rows.forEach((r, i) => {
        const el = lines[f.series.indexOf(k)], at = el ? runs(el.getAttribute('d')).flat().filter((p) => Math.abs(p[0] - ticks[i]) < 1) : [], y = placeOf(number(r.cells[k]));
        if (at.length !== 1 || Math.abs(at[0][1] - y) > 1) say('integrity', `the line of ${f.heads[k]} at ${r.name} is ${at[0] ? (at[0][1] - y).toFixed(1) : 'gone,'} px from its value`);
        else if (axis[0].y - y > small) lie(axis[0].y - at[0][1], axis[0].y - y, `${f.heads[k]}, ${r.name}`);
      }));
      const path = lines[f.series.indexOf(f.focal)].getAttribute('d'), points = dots.filter((p) => f.series.length < 2 || p.role === 'focal').map((p) => [p.x, p.y]);
      f.rows.forEach((r, i) => {
        const x = ticks[i], on = points.filter((p) => Math.abs(p[0] - x) < 1), at = runs(path).flat().filter((p) => Math.abs(p[0] - x) < 1);
        if (!known(r.cells[f.focal])) {
          if (on.length || at.length) say('integrity', `a point at the gap ${r.name}`);
          for (const el of $$('.series-line, .range', f.el)) if (runs(el.getAttribute('d')).some((run) => Math.min(...run.map((p) => p[0])) < x && Math.max(...run.map((p) => p[0])) > x)) say('integrity', `the ${el.matches('.range') ? 'range' : 'line'} crosses the gap at ${r.name}`);
          return;
        }
        const y = placeOf(number(r.cells[f.focal])), bare = few && i !== stop;
        if (on.length !== (bare ? 0 : 1) || at.length !== 1 || (!bare && Math.abs(on[0][1] - y) > 1) || Math.abs(at[0][1] - y) > 1) say('integrity', `the point of ${r.name} is ${at[0] ? (at[0][1] - y).toFixed(1) : 'gone,'} px from its value, with ${on.length} dots`);
        else if (axis[0].y - y > small) lie(axis[0].y - at[0][1], axis[0].y - y, r.name);
        if (!f.ends.length) return;
        const [low, high] = f.ends.map((k) => placeOf(number(r.cells[k]))), edge = $$('.range', f.el).flatMap((el) => runs(el.getAttribute('d')).flat()).filter((p) => Math.abs(p[0] - x) < 1).map((p) => p[1]);
        if (edge.length < 2 || Math.abs(Math.min(...edge) - high) > 1 || Math.abs(Math.max(...edge) - low) > 1) say('integrity', `the range of ${r.name} goes from ${Math.max(...edge).toFixed(1)} to ${Math.min(...edge).toFixed(1)}, not from ${low.toFixed(1)} to ${high.toFixed(1)}`);
      });
    }
    if (f.kind === 'multiples') {
      const dots = $$('.chart-svg', f.el).flatMap((svg, k) => runs(svg.querySelector('.series-line').getAttribute('d')).flat().map((p, i) => ({ v: number(f.rows[i].cells[k]), up: attr(svg.querySelector('.baseline'), 'y1') - p[1], where: `${f.heads[k]} ${f.rows[i].name}` })));
      const top = dots.reduce((a, b) => (b.v > a.v ? b : a));
      for (const d of dots) {
        const want = (d.v / top.v) * top.up;
        if (Math.abs(d.up - want) > 1) say('integrity', `${d.where} stands ${d.up.toFixed(1)} px high, not ${want.toFixed(1)}`);
        else if (d.v >= top.v / 4) lie(d.up, want, d.where);
      }
      const scale = /^Each panel: (.+) to (.+), 0 to (\d+)/.exec(f.el.querySelector('.chart-scale')?.textContent.trim() ?? '');
      if (!scale || scale[1] !== f.rows[0].name || scale[2] !== f.rows.at(-1).name || +scale[3] < top.v) say('integrity', 'the line under the panels does not say the scale');
      const tops = new Set($$('.panel', f.el).map((p) => Math.round(rect(p).top))).size, wide = innerWidth >= 760;
      if (tops !== (wide ? 1 : Math.ceil(f.heads.length / 2))) say('structure', `the panels stand in ${tops} rows`);
      const last = $$('.panel-value', f.el).map((e) => e.textContent.trim()), unit = f.set.unit ? ` ${f.set.unit}` : '';
      f.heads.forEach((h, k) => { if (last[k] !== f.rows.at(-1).cells[k] + (k === f.focal ? unit : '')) say('values', `the head of ${h} says ${last[k]}`); });
    }
    if (f.kind === 'table') $$('thead th', f.table).forEach((th, k) => {
      if (!('bar' in th.dataset)) return;
      const list = $$('tbody tr', f.table).map((tr) => { const bar = tr.cells[k].querySelector('.cell-bar'), t = rect(bar.parentNode), b = rect(bar); return { v: number(tr.cells[k].textContent), long: b.width, left: b.left, track: t.width, name: tr.cells[0].textContent }; });
      const max = Math.max(...list.map((b) => b.v));
      for (const b of list) {
        lie(b.long, (b.v / max) * b.track, `${b.name}, column ${k + 1}`);
        if (Math.abs(b.left - list[0].left) > 0.5) say('integrity', `the bar of ${b.name} starts at another place`);
      }
    });
    if (f.kind === 'meter') {
      const cells = $$('.meter-cells i', f.el).map((i) => getComputedStyle(i).backgroundColor);
      if (cells.length !== +f.set.max || cells.filter((css) => css === cells[0]).length !== +f.set.value) say('integrity', `${cells.filter((css) => css === cells[0]).length} of ${cells.length} cells are full`);
    }

    // 5. Values rule.
    if (['line', 'range', 'bars', 'paired', 'hbars'].includes(f.kind)) {
      const value = f.rows.map((r) => number(r.cells[f.focal])), rows = value.flatMap((v, i) => (Number.isFinite(v) ? [i] : [])), labels = $$('.value', f.el);
      const printed = new Set(f.kind === 'line' || f.kind === 'range'
        ? [...labels.filter(shown).map((l) => ticks.findIndex((x) => Math.abs(x - attr(l, 'x')) < 1)), ...($$('.endpoint-label', f.el).some(shown) ? [rows.at(-1)] : [])]
        : labels.flatMap((l, i) => (shown(l) ? [i] : [])));
      for (const l of labels.filter(shown)) { const i = f.kind === 'line' || f.kind === 'range' ? ticks.findIndex((x) => Math.abs(x - attr(l, 'x')) < 1) : labels.indexOf(l); if (number(l.textContent) !== value[i]) say('values', `"${l.textContent}" stands at ${f.rows[i]?.name}`); }
      const numbers = rows.map((i) => value[i]), high = Math.max(...numbers), low = Math.min(...numbers);
      const own = new Set([rows[0], rows.at(-1), f.rows.findIndex((r) => r.name === (f.set.focalAt ?? f.set.focal))]);
      own.delete(-1);
      const key = [...own].every((i) => printed.has(i)) && [high, low].every((goal) => [...printed].some((i) => value[i] === goal)) && [...printed].every((i) => own.has(i) || value[i] === high || value[i] === low);
      const every = rows.every((i) => printed.has(i));
      // A ranked bar prints each value. A pair of columns prints its key values, so that its two names have room.
      const pair = f.kind === 'paired';
      if (!(f.kind === 'hbars' ? every : dense || pair ? key : every || key)) say('values', `it prints ${[...printed].map((i) => f.rows[i]?.name).join(', ')}`);
      if (!dense && !every && !pair) fallback.push(f.n + 1);
    }
  }

  // 4. Hierarchy.
  const least = (list) => Math.min(...list.map((x) => x[0])), most = (list) => Math.max(...list.map((x) => x[0]));
  const every = [['focal data', least(tone.focal)], ['target line', least(tone.target), most(tone.target)], ['context', least(tone.context), most(tone.context)], ['value lines', least(tone.grid), most(tone.grid)]];
  // A page without a target line has one step less.
  const steps = every.filter((s) => Number.isFinite(s[1]));
  if (!any && steps.length < 4) add('hierarchy', `only ${steps.map((s) => s[0]).join(', ')}`);
  for (let i = 1; i < steps.length; i++) if (!(steps[i - 1][1] > steps[i][2])) add('hierarchy', `${steps[i - 1][0]} has ${steps[i - 1][1].toFixed(2)}:1, ${steps[i][0]} ${steps[i][2].toFixed(2)}:1`);

  const ticks = (n) => { const svg = all[n]?.el.querySelector('.chart-svg'); return svg ? Math.round(rect(svg).height) : 0; };
  return {
    out, fallback,
    lies: [Math.min(...lies), Math.max(...lies), lies.length], tones: steps.map((s) => s[1]),
    figures: all.map((f) => Math.round(rect(f.el).height)), plots: all.map((f) => ticks(f.n)),
    first: { claim: Math.round(rect(all[0].el.querySelector('.claim') ?? all[0].el).bottom), plot: Math.round(rect(all[0].plot).bottom) }, page: Math.round(root.scrollHeight),
  };
}

/** One page with charts at a state: the chart sheet, or page with its own
    root attributes. */
async function openCharts(id, o) {
  const tab = await browser.newPage(), errors = [], size = CHART_SIZES[o.size ?? '390x844'];
  tab.on('pageerror', (e) => errors.push(String(e)));
  tab.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  tab.on('request', (r) => { if (/^https?:/.test(r.url())) errors.push(`a request to ${r.url()}`); });
  if (o.script === false) await tab.setJavaScriptEnabled(false);
  if (o.rate) await tab.emulateCPUThrottling(o.rate);
  await tab.setViewport({ deviceScaleFactor: 1, ...size });
  await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: o.theme ?? 'light' }, ...(o.features ?? [])]);
  await tab.evaluateOnNewDocument(chartTools);
  if (o.prepare) await tab.evaluateOnNewDocument(o.prepare);
  await withRoot(tab, o.attrs ?? CHART_STATES[o.state ?? 'A']);
  await tab.goto(`${o.html ?? specimen(id, o.page ?? 'charts')}?theme=${o.theme ?? 'light'}&motion=${o.level ?? 'still'}${o.query ?? ''}`, { waitUntil: 'load' });
  if (o.script !== false) await settle(tab);
  return { tab, errors, phone: size.width < 760 };
}

/** 1 to 5, and the older audit of the page. */
async function chartsRead(id, o, bad) {
  const { tab, errors, phone } = await openCharts(id, o);
  const got = await tab.evaluate(readCharts, { dense: o.dense ?? o.state === 'B', any: !!o.page });
  got.out.forEach((f) => bad(f.check, f.detail));
  for (const f of await tab.evaluate(audit, { phone })) bad(f.check, f.detail);
  if (phone && o.size === '390x844' && !o.page) {
    // The first claim and most of the first chart stand on the first screen.
    if (got.first.claim > 735 || got.first.plot > 735 + 90) bad('structure', `the first claim ends at ${got.first.claim} px and its chart at ${got.first.plot} px`);
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return got;
}

const tapAt = async (tab, n, i, panel) => { const p = await tab.evaluate((...a) => window.charts.spot(...a), n, i, panel); await tab.touchscreen.tap(p.x, p.y); };
const answerOf = (tab, n) => tab.evaluate((k) => window.charts.answer(k), n);
/** Compares the answer with the table, and gives the kind of the figure. */
async function sameAnswer(tab, n, i, how, check, bad) {
  const look = () => tab.evaluate((k, row) => { const f = window.charts.figures()[k]; return [window.charts.answer(k), window.charts.wanted(f, row)]; }, n, i);
  // The words are there at once. The box slides to its place in 90 ms.
  const [got, want] = await look();
  await calm(tab);
  const [{ inside, over, rect }] = await look();
  const say = (detail) => bad(check, `figure ${n + 1}, ${how}: ${detail}`);
  if (got.count !== 1 || !got.home) return say(`${got.count} readouts`);
  if (got.box !== want.box) say(`it shows "${got.box}", not "${want.box}"`);
  if (got.voice !== want.voice) say(`the live region says "${got.voice}", not "${want.voice}"`);
  if (!inside) say(`the readout is out of the window, at ${rect}`);
  if (over) say('the readout covers the mark that it reads');
  if (want.heads) {
    if (got.heads.join() !== want.heads.join()) bad('multiples', `figure ${n + 1}, ${how}: the heads say ${got.heads.join(', ')}, not ${want.heads.join(', ')}`);
    if (new Set(got.hairs).size !== 1 || !got.hairs[0]) bad('multiples', `figure ${n + 1}, ${how}: the lines stand at ${got.hairs.map((h) => h || 'no place').join(', ')}`);
  }
  if (got.bars && got.dim !== got.bars - Math.round(got.bars / (await tab.evaluate((k) => window.charts.figures()[k].rows.length, n)))) say(`${got.dim} of ${got.bars} bars are dim`);
}

/** 6 and 7. Touch at a phone size. */
async function chartsTouch(id, o, bad) {
  const { tab, errors } = await openCharts(id, { level: 'quiet', ...o }), only = (n) => !o.only || o.only.includes(n + 1);
  const all = await tab.evaluate(() => window.charts.figures().map((f) => ({ kind: f.kind, rows: f.rows.length, panels: f.kind === 'multiples' ? f.heads.length : 1 })));
  await tab.evaluate(() => { window.boxes = 0; new MutationObserver((list) => { for (const m of list) for (const e of m.addedNodes) if (e.classList?.contains('m-readout')) window.boxes++; }).observe(document.body, { subtree: true, childList: true }); });
  const clear = async (n, what) => {
    // A tap outside: on the title of the page or of a section.
    const at = await tab.evaluate((k) => { const el = window.charts.figures()[k].el, r = (el.querySelector('.claim') ?? el.closest('.section').querySelector('h2')).getBoundingClientRect(); return [r.left + 20, r.top + 8]; }, n);
    await tab.touchscreen.tap(...at);
    if ((await answerOf(tab, n)).count) bad('touch', `figure ${n + 1}, ${what}: the readout stays after a tap outside`);
  };
  for (const [n, f] of all.entries()) {
    if (f.kind === 'table' || f.kind === 'units' || !only(n)) continue;
    const rows = f.kind === 'meter' ? [0, 1] : [...Array(f.rows).keys()];
    await tab.evaluate((k) => window.charts.show(k), n);
    // A tap on each row, read in the task after the tap.
    for (const panel of Array(f.panels).keys()) for (const i of rows) {
      await tapAt(tab, n, i, panel);
      await sameAnswer(tab, n, i, `a tap on row ${i + 1}${f.panels > 1 ? ` in panel ${panel + 1}` : ''}`, 'touch', bad);
    }
    if (f.kind === 'multiples') await tapAt(tab, n, 0, 2);
    await clear(n, 'tap');
    if (f.kind === 'multiples') {
      const was = await tab.evaluate((k) => { const g = window.charts.figures()[k]; return window.charts.wanted(g, g.rows.length - 1).heads.join(); }, n), now = (await answerOf(tab, n)).heads.join();
      if (now !== was) bad('multiples', `figure ${n + 1}: after the touch the heads say ${now}, not ${was}`);
    }
    // A sideways drag. A ranked bar and a meter answer a tap only.
    if (f.kind !== 'meter' && f.kind !== 'hbars') {
      const from = await tab.evaluate((k) => window.charts.spot(k, 0), n);
      await tab.touchscreen.touchStart(from.x, from.y);
      for (const i of rows.slice(1)) {
        const to = await tab.evaluate((k, row) => window.charts.spot(k, row), n, i);
        await tab.touchscreen.touchMove(to.x, to.y + 2);
        // The browser gives a move to the page with the next frame.
        await settle(tab);
        await sameAnswer(tab, n, i, `a drag to row ${i + 1}`, 'touch', bad);
      }
      await tab.touchscreen.touchEnd();
      await sameAnswer(tab, n, rows.at(-1), 'after the drag', 'touch', bad);
      await clear(n, 'drag');
    }
    // A vertical drag belongs to the page. The browser makes this gesture.
    await calm(tab);
    const before = await tab.evaluate(() => { window.boxes = 0; return scrollY; }), at = await tab.evaluate((k) => window.charts.spot(k, 1), n);
    const way = before > 200 ? 1 : -1;
    await tab.touchscreen.touchStart(at.x, at.y);
    for (let i = 1; i <= 12; i++) { await tab.touchscreen.touchMove(at.x + i / 3, at.y + way * i * 14); await sleep(16); }
    await tab.touchscreen.touchEnd();
    await sleep(120);
    const after = await tab.evaluate(() => ({ y: scrollY, boxes: window.boxes }));
    if (Math.abs(after.y - before) < 80) bad('touch', `figure ${n + 1}: a vertical drag scrolls the page by ${Math.round(after.y - before)} px`);
    if (after.boxes) bad('touch', `figure ${n + 1}: a vertical drag shows a readout`);
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 8. Sort. */
async function chartsSort(id, o, bad) {
  const { tab, errors, phone } = await openCharts(id, { level: 'quiet', ...o });
  const read = () => tab.evaluate(() => {
    const { $$, words } = window.charts, table = document.querySelector('table[data-sort]');
    return {
      heads: $$('thead th', table).map((th) => { const b = th.querySelector('button'), r = b?.getBoundingClientRect(); return { text: th.textContent.trim(), sort: th.getAttribute('aria-sort'), w: r?.width ?? 0, h: r?.height ?? 0 }; }),
      rows: $$('tbody tr', table).map((tr) => [...tr.cells].map((c) => c.textContent.trim())), focal: $$('tbody tr', table).findIndex((tr) => 'focal' in tr.dataset),
      voice: $$('[aria-live]').map(words).filter(Boolean).join(' '),
    };
  });
  const first = await read(), name = first.rows[first.focal][0];
  await tab.evaluate(() => document.querySelector('table[data-sort]').scrollIntoView({ block: 'center', behavior: 'instant' }));
  for (const [k, head] of first.heads.entries()) {
    if (head.w < 43.9 || head.h < 43.9) bad('sort', `the head "${head.text}" is ${head.w.toFixed(0)} by ${head.h.toFixed(0)} px`);
    const text = first.rows.some((r) => !Number.isFinite(parseFloat(r[k]))), sel = `table[data-sort] th:nth-child(${k + 1}) button`;
    for (const turn of [0, 1]) {
      const how = `${turn ? 'the second' : 'the first'} press on "${head.text}"`;
      if (o.keys) { await tab.focus(sel); await tab.keyboard.press(turn ? 'Space' : 'Enter'); } else {
        const at = await tab.$eval(sel, (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
        await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at));
      }
      await sleep(30);
      await calm(tab);
      const now = await read(), up = text ? !turn : !!turn, list = now.rows.map((r) => (text ? r[k] : parseFloat(r[k])));
      const right = list.every((v, i) => !i || (up ? list[i - 1] <= v : list[i - 1] >= v));
      if (!right) bad('sort', `${how}: the order is ${list.join(', ')}`);
      const state = now.heads.map((h) => h.sort ?? '-').join(' '), want = now.heads.map((_, i) => (i === k ? (up ? 'ascending' : 'descending') : '-')).join(' ');
      if (state !== want) bad('sort', `${how}: aria-sort is ${state}, not ${want}`);
      if (!now.voice.includes(head.text) || !(text ? (up ? /A to Z/ : /Z to A/) : up ? /smallest first/ : /largest first/).test(now.voice)) bad('sort', `${how}: the live region says "${now.voice}"`);
      if (now.rows[now.focal]?.[0] !== name) bad('sort', `${how}: the focal row is ${now.rows[now.focal]?.[0]}`);
      if ([...now.rows].map((r) => r.join()).sort().join('|') !== [...first.rows].map((r) => r.join()).sort().join('|')) bad('sort', `${how}: a row changed`);
      for (const f of (await tab.evaluate(readCharts, { dense: o.state === 'B' })).out) if (/figure 8/.test(f.detail)) bad(f.check, `${how}: ${f.detail}`);
    }
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 9. Keys, and a mouse on a wide window. */
async function chartsKeys(id, o, bad) {
  const { tab, errors, phone } = await openCharts(id, { level: 'quiet', ...o });
  const all = await tab.evaluate(() => window.charts.figures().map((f) => ({ kind: f.kind, rows: f.rows.length })));
  const reached = new Set();
  for (let i = 0; i < 40 && reached.size < all.length; i++) {
    await tab.keyboard.press('Tab');
    const n = await tab.evaluate(() => { const a = document.activeElement, f = window.charts.figures().find((g) => g.el.contains(a)); return f && (f.touch === a || a.matches('.sort')) && getComputedStyle(a).outlineStyle !== 'none' ? f.n : -1; });
    if (n < 0 || reached.has(n)) continue;
    reached.add(n);
    const { kind, rows } = all[n];
    if (kind === 'table' || kind === 'units') continue;
    const last = kind === 'meter' ? 1 : rows - 1, [on, back] = kind === 'hbars' ? ['ArrowDown', 'ArrowUp'] : ['ArrowRight', 'ArrowLeft'];
    for (const [key, row] of [[on, 0], [on, 1], [back, 0], ['End', last], [on, last], ['Home', 0]]) {
      await tab.keyboard.press(key);
      await calm(tab);
      await sameAnswer(tab, n, row, `the key ${key}`, 'keyboard', bad);
    }
    await tab.keyboard.press('Escape');
    if ((await answerOf(tab, n)).count) bad('keyboard', `figure ${n + 1}: Escape leaves the readout`);
    // A window edge that cuts 12 px of the plot: the readout stays in the window.
    for (const edge of ['lower', 'upper']) {
      await tab.evaluate((k, side) => { const r = window.charts.figures()[k].touch.getBoundingClientRect(); scrollBy({ top: side === 'upper' ? r.top + 12 : r.bottom - innerHeight - 12, behavior: 'instant' }); }, n, edge);
      await tab.keyboard.press(on);
      await calm(tab);
      const got = await answerOf(tab, n);
      if (!got.count || !got.inside) bad('keyboard', `figure ${n + 1}, cut by the ${edge} edge of the window: ${got.count ? `the readout is out of the window, at ${got.rect}` : 'no readout'}`);
      await tab.keyboard.press('Escape');
    }
  }
  all.forEach((f, n) => { if (!reached.has(n)) bad('keyboard', `figure ${n + 1}, ${f.kind}: Tab does not get to it`); });
  if (!phone) for (const [n, f] of all.entries()) {
    if (f.kind === 'table' || f.kind === 'units') continue;
    await tab.evaluate((k) => window.charts.show(k), n);
    const at = await tab.evaluate((k) => window.charts.spot(k, 1), n);
    await tab.mouse.move(at.x, at.y);
    await calm(tab);
    await sameAnswer(tab, n, 1, 'the mouse on row 2', 'touch', bad);
    await tab.mouse.move(2, 2);
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 10. Density. */
async function chartsDensity(id, o, bad) {
  const got = {};
  for (const state of ['A', 'B']) { const { tab } = await openCharts(id, { ...o, state }); got[state] = await tab.evaluate(readCharts, { dense: state === 'B' }); await tab.close(); }
  const { A, B } = got;
  A.figures.forEach((h, n) => { if (B.figures[n] >= h) bad('density', `figure ${n + 1} is ${B.figures[n]} px high in B and ${h} in A`); });
  // The targets of the brief: line, columns and pairs near 150 px.
  for (const n of [0, 1, 2, 3]) if (Math.abs(B.plots[n] - 150) > 12 || Math.abs(A.plots[n] - 230) > 24) bad('density', `the chart of figure ${n + 1} is ${A.plots[n]} px high in A and ${B.plots[n]} in B`);
  return `figures A ${A.figures.join(' ')}, B ${B.figures.join(' ')}; charts A ${A.plots.join(' ')}, B ${B.plots.join(' ')}; page A ${A.page}, B ${B.page}`;
}

/** Runs before the page: lists each move of a chart, a meter or a table. */
function listMoves() {
  const animate = Element.prototype.animate;
  window.drawn = [];
  Element.prototype.animate = function (...args) {
    const owner = this.closest?.('.chart, .meter, .table[data-bars]');
    const move = animate.apply(this, args);
    if (owner) window.drawn.push({ n: [...document.querySelectorAll('.figure')].indexOf(owner.closest('.figure')), end: move.effect.getComputedTiming().endTime, line: this.matches('.series-line') ? move.effect.getComputedTiming().duration : 0 });
    return move;
  };
}
/** Text on the first screen that does not read yet at this time. */
function lateText(ms) {
  Motion.seek(ms);
  const out = [];
  const walk = document.createTreeWalker(document.querySelector('.page'), NodeFilter.SHOW_TEXT);
  while (walk.nextNode()) {
    const el = walk.currentNode.parentElement, r = el.getBoundingClientRect();
    // The columns of a number have a budget of their own.
    if (!walk.currentNode.data.trim() || r.top >= innerHeight || r.bottom <= 0 || !el.checkVisibility() || el.closest('.vh, .m-count')) continue;
    let opacity = 1;
    for (let e = el; e; e = e.parentElement) opacity *= getComputedStyle(e).opacity;
    if (opacity < 0.999) out.push(`${walk.currentNode.data.trim().slice(0, 24)} ${opacity.toFixed(2)}`);
  }
  return out;
}

/** 11. Motion. */
async function chartsMotion(id, o, bad) {
  const level = o.level ?? 'plotted', still = await openCharts(id, { ...o, level: 'still' }), picture = await wholePage(still.tab);
  await still.tab.close();
  const { tab, errors } = await openCharts(id, { ...o, level, prepare: listMoves });
  await tab.evaluate(scrollThrough);
  const once = await tab.evaluate(() => window.drawn);
  await tab.evaluate(scrollThrough);
  const twice = await tab.evaluate(() => window.drawn.length);
  if (level === 'plotted') {
    if (twice !== once.length) bad('motion', `${twice - once.length} moves on the second way through the page`);
    for (const n of Array(o.count ?? 8).keys()) if (!once.some((m) => m.n === n)) bad('motion', `figure ${n + 1} does not draw`);
    for (const d of new Set(once.map((m) => m.line).filter(Boolean))) if (d !== 700) bad('motion', `a line draws for ${d} ms`);
  } else if (twice) bad('motion', `${twice} moves of a chart at ${level}`);
  const left = await tab.evaluate(() => document.getAnimations().length + document.querySelectorAll('[data-draw], .m-count, .m-ghost, .m-readout').length);
  if (left) bad('motion', `${left} moves or helper parts are left`);
  const diff = await pixels(await wholePage(tab), picture);
  if (diff.count > SAME) bad('motion', `${diff.count} pixels differ from Still ${diff.size ?? ''}`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  if (!(o.size ?? '390').startsWith('1360')) {
    const budget = BUDGETS[level][0], { tab: early } = await openCharts(id, { ...o, level, query: '&hold=1' }), late = await early.evaluate(lateText, budget);
    if (late.length) bad('motion', `at ${budget} ms this text does not read: ${late.join('; ')}`);
    await early.close();
  }
  return `${diff.count} pixels from Still, ${once.length} moves, the last ends ${Math.round(Math.max(0, ...once.map((m) => m.end)))} ms after its start`;
}
async function chartsReduced(id, o, bad) {
  const { tab, errors } = await openCharts(id, { ...o, level: 'plotted', features: REDUCED, prepare: () => { window.samples = []; setInterval(() => window.samples.push(document.getAnimations().length), 40); } });
  await tab.evaluate(async () => { for (let y = 0; y < document.documentElement.scrollHeight; y += 400) { scrollTo(0, y); await new Promise((r) => setTimeout(r, 60)); } });
  // Touch still answers, on the first chart with rows.
  const n = await tab.evaluate(() => window.charts.figures().findIndex((f) => f.kind !== 'units'));
  await tab.evaluate((k) => window.charts.show(k), n);
  const at = await tab.evaluate((k) => window.charts.spot(k, 1), n);
  await tab.mouse.move(at.x, at.y);
  await sameAnswer(tab, n, 1, 'a pointer with reduced motion', 'touch', bad);
  const got = await tab.evaluate(() => ({ level: Motion.level, samples: window.samples }));
  if (got.level !== 'still') bad('motion', `with reduced motion the level is ${got.level}`);
  if (got.samples.length < 8 || got.samples.some(Boolean)) bad('motion', `with reduced motion ${Math.max(...got.samples)} moves run`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 12. No script, and print. */
async function chartsPlain(id, o, bad) {
  const { tab } = await openCharts(id, { ...o, script: false });
  // The driver can still read a page whose own scripts are off.
  const got = await tab.evaluate(() => ({
    wide: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    figures: [...document.querySelectorAll('.figure')].map((f) => {
      const table = f.querySelector('table'), meter = f.querySelector('.meter-label'), seen = (e) => e.checkVisibility({ visibilityProperty: true, opacityProperty: true });
      const cells = table ? [...table.querySelectorAll('th, td')] : [], frame = document.documentElement.clientWidth;
      return { cells: cells.length, seen: cells.filter((c) => { const r = c.getBoundingClientRect(); return seen(c) && r.width > 1 && r.height > 1 && r.right <= frame + 0.5 && r.left >= -0.5; }).length, meter: meter ? seen(meter) : null, svg: f.querySelectorAll('svg, button').length };
    }),
  }));
  if (got.wide > 0) bad('fallback', `without script the page is ${got.wide} px too wide`);
  got.figures.forEach((f, n) => {
    if (f.meter === false || (f.meter === null && (!f.cells || f.seen !== f.cells))) bad('fallback', `without script figure ${n + 1} shows ${f.seen} of ${f.cells} cells`);
    if (f.svg) bad('fallback', `without script figure ${n + 1} holds a control`);
  });
  if (got.figures.length !== (o.count ?? 8)) bad('fallback', `${got.figures.length} figures without script`);
  await tab.close();
}
async function chartsPrint(id, o, bad) {
  const { tab, errors } = await openCharts(id, { ...o, level: 'plotted' });
  // Print starts while the lower charts still wait for their draw.
  await tab.evaluate(() => dispatchEvent(new Event('beforeprint')));
  await tab.emulateMediaType('print');
  await sleep(300);
  const got = await tab.evaluate(() => window.charts.figures().map((f) => ({
    keep: getComputedStyle(f.el).breakInside, high: f.el.getBoundingClientRect().height,
    faint: [...f.el.querySelectorAll('.bar, .point, .series-line, .range, .cell-bar, .value:not([data-thin]), .meter i')].filter((e) => { const cs = getComputedStyle(e); return +cs.opacity < 1 || cs.transform !== 'none' || cs.clipPath !== 'none' || (e.matches('.series-line') && parseFloat(cs.strokeDashoffset) > 0); }).length,
    seen: window.charts.shown(f.plot),
  })));
  got.forEach((f, n) => {
    if (f.keep !== 'avoid') bad('fallback', `print can cut figure ${n + 1}`);
    if (!f.seen || f.faint) bad('fallback', `in print figure ${n + 1} has ${f.faint} parts that are not whole`);
    if (f.high > 900) bad('fallback', `figure ${n + 1} is ${Math.round(f.high)} px high on paper`);
  });
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 13. The round file, its frames, and a sandboxed host. */
async function chartsHost(o, bad) {
  const body = await readFile(o.file ?? path.join(ROOT, '..', 'survey-round-5.html'));
  const server = createServer((req, res) => {
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(req.url === '/host' ? '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{display:block;border:0;width:390px;height:700px}</style><iframe id="host" src="/" sandbox="allow-scripts"></iframe>' : req.url === '/' ? body : '');
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const tab = await browser.newPage(), errors = [], phone = o.width < 760, seen = new Set();
  try {
    tab.on('pageerror', (e) => errors.push(String(e)));
    tab.on('console', (m) => m.type() === 'error' && !/favicon/.test(m.text() + m.location().url) && errors.push(m.text()));
    await tab.evaluateOnNewDocument(chartTools);
    await tab.setViewport({ deviceScaleFactor: 1, width: o.width, height: o.height, ...(phone ? { isMobile: true, hasTouch: true } : {}) });
    await tab.goto(`http://127.0.0.1:${server.address().port}${o.sandbox ? '/host' : '/'}`, { waitUntil: 'load' });
    const top = o.sandbox ? await (await tab.$('#host')).contentFrame() : tab.mainFrame();
    const ready = async () => { await top.waitForFunction(() => document.querySelector('iframe[data-state="ready"]') && !document.querySelector('.set[data-pending]'), { timeout: 20000, polling: 50 }); await sleep(900); };
    const stateOf = async (handle) => (await handle.contentFrame()).evaluate(() => { const d = document.documentElement.dataset; return `${d.density === 'dense' ? 'B' : 'A'} ${d.motion}`; });
    await ready();
    if (!phone) {
      // A wide window opens at the grid, with a first screen of each state.
      for (const handle of await top.$$('.frame iframe')) seen.add(await stateOf(handle));
      if ([...seen].sort().join() !== 'A plotted,B quiet') bad('host', `the grid shows ${[...seen].join(', ') || 'nothing'}`);
      await top.$eval('.seg[data-key="v"] button[value="one"]', (e) => e.click());
      await sleep(200);
      await ready();
    }
    const frames = await top.$$('.frame iframe');
    if (phone ? frames.length !== 1 : !frames.length) bad('host', `${frames.length} frames`);
    for (const [k, handle] of frames.entries()) {
      const inner = await handle.contentFrame(), say = (check, detail) => bad(check, `frame ${k + 1}: ${detail}`);
      const state = await stateOf(handle);
      if (state !== 'A plotted') say('host', `it opens at ${state}`);
      seen.add(state);
      await inner.evaluate(() => { window.charts.show(0); });
      await handle.evaluate((e) => e.scrollIntoView({ block: 'center', behavior: 'instant' }));
      await sleep(100);
      const at = await inner.evaluate(() => window.charts.spot(0, 1)), box = await handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; });
      const x = box.x + at.x * box.scale, y = box.y + at.y * box.scale;
      if (y > o.height || y < 0) say('host', `the first chart is at ${Math.round(y)} px of ${o.height}`);
      await (phone ? tab.touchscreen.tap(x, y) : tab.mouse.move(x, y));
      await sleep(150);
      await sameAnswer(inner, 0, 1, `a touch in the frame at ${state}`, 'host', (c, d) => say(c, d));
      if (!phone) await tab.mouse.move(1, 1);
    }
    errors.forEach((e) => bad('script', e));
  } finally { await tab.close(); server.close(); }
  return `frames ${[...seen].join(', ')}`;
}

async function checkCharts(id) {
  const from = failures.length, notes = [];
  const run = async (level, where, job) => {
    states++;
    const n = failures.length, bad = (check, detail) => fail({ direction: id, page: 'charts', level, ...where }, check, detail);
    const more = await job(bad).catch((e) => bad('script', String(e)));
    console.log(`${id} charts ${where.width} ${where.theme ?? ''} ${level}: ${typeof more === 'string' ? `${more}, ` : ''}${failures.length - n} failures`);
  };
  const lies = [];
  for (const size of ['390x844', '1360x900', '360x740']) for (const theme of size === '360x740' ? ['light'] : THEMES) for (const state of ['A', 'B']) {
    const o = { size, theme, state }, where = { width: size, theme }, phone = size !== '1360x900';
    await run(`${state}, still`, where, async (bad) => {
      const got = await chartsRead(id, o, bad);
      lies.push(got.lies);
      return `lie factor ${got.lies.slice(0, 2).map((l) => l.toFixed(3)).join(' to ')} on ${got.lies[2]} marks, contrast ${got.tones.map((t) => t.toFixed(2)).join(' > ')}, key values at figure ${got.fallback.join(' ') || 'none'}, first chart ends at ${got.first.plot} px`;
    });
    if (phone) await run(`${state}, touch`, where, (bad) => chartsTouch(id, o, bad));
    await run(`${state}, sort`, where, (bad) => chartsSort(id, o, bad));
    await run(`${state}, sort with keys`, where, (bad) => chartsSort(id, { ...o, keys: true }, bad));
    await run(`${state}, keys`, where, (bad) => chartsKeys(id, o, bad));
    await run(`${state}, ${state === 'A' ? 'plotted' : 'quiet'}`, where, (bad) => chartsMotion(id, { ...o, level: state === 'A' ? 'plotted' : 'quiet' }, bad));
  }
  for (const size of ['390x844', '360x740', '1360x900']) for (const state of ['A', 'B']) {
    if (size === '390x844' && state === 'A') await run('density', { width: size }, (bad) => chartsDensity(id, {}, bad));
    await run(`${state}, reduced motion`, { width: size }, (bad) => chartsReduced(id, { size, state }, bad));
    await run(`${state}, no script`, { width: size }, (bad) => chartsPlain(id, { size, state }, bad));
    await run(`${state}, print`, { width: size }, (bad) => chartsPrint(id, { size, state }, bad));
  }
  if (id === 'survey') {
    for (const [width, height] of [[390, 844], [1440, 900], [1280, 720]]) await run('round file', { width: `${width}x${height}` }, (bad) => chartsHost({ width, height }, bad));
    await run('sandboxed host', { width: '390x700' }, (bad) => chartsHost({ width: 390, height: 844, sandbox: true, file: path.join(ROOT, 'dist', 'survey-round-5-artifact.html') }, bad));
  }
  if (!flags.has('--no-sheets')) {
    const shots = { '390x844': [], '1360x900': [] };
    for (const size of Object.keys(shots)) for (const state of ['A', 'B']) for (const theme of size === '390x844' ? THEMES : ['light']) {
      const { tab } = await openCharts(id, { size, state, theme });
      await wholePage(tab);
      shots[size].push({ label: `${state} ${state === 'A' ? 'Report' : 'Console'}, ${theme}`, width: parseInt(size, 10), data: await tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64', fullPage: true }) });
      await tab.close();
    }
    await sheet(path.join(EVIDENCE, `${id}-charts.webp`), shots['390x844'], 0.8);
    await sheet(path.join(EVIDENCE, `${id}-charts-desktop.webp`), shots['1360x900'], 0.6);
  }
  console.log(`${id} charts: lie factor ${Math.min(...lies.map((l) => l[0])).toFixed(3)} to ${Math.max(...lies.map((l) => l[1])).toFixed(3)}; ${failures.length - from} failures`);
}

/** One fault for each check, as BREAKS is for the sheet. */
const readAt = (o) => (id, html, bad) => chartsRead(id, { size: '390x844', html, ...o }, bad);
const touchAt = (...only) => (id, html, bad) => chartsTouch(id, { html, only }, bad);
const sortAt = (o) => (id, html, bad) => chartsSort(id, { html, ...o }, bad);
const moveAt = (o) => (id, html, bad) => chartsMotion(id, { html, ...o }, bad);
const hostAt = (o) => (id, html, bad, file) => chartsHost({ width: 390, height: 844, file, ...o }, bad);
/** The line that ends a touch. Without it no tap reads. */
const LIFT = "on('pointerup', (e) => { if (touch) { const { drag } = touch; if (held && !drag && where(e) === at) return leave(); nearest(e, stays); units?.keep?.(at, 'auto'); letGo(); if (stays) timer = setTimeout(see, drag ? 0 : 400); } });";
const CHART_BREAKS = [
  ['1', 'structure', 'a figure without its claim', [['<figcaption class="claim">Wednesday was the best day: 31 PRs merged</figcaption>', '']], readAt()],
  ['1', 'structure', 'a table that is too wide', [['.table[data-bars] th[data-bar] { width: 33%; }', '.table[data-bars] th[data-bar] { min-width: 210px; }']], readAt()],
  ['2', 'fit', 'tick text of 10 px', [['.chart-svg .tick { font-size: 12px;', '.chart-svg .tick { font-size: 10px;']], readAt()],
  ['2', 'fit', 'categories that touch', [['if (n < 3 || least < 2) return;', 'return;']], readAt()],
  ['2', 'fit', 'tick text that is too faint', [['.chart-svg .tick { font-size: 12px; fill: var(--ink2); }', '.chart-svg .tick { font-size: 12px; fill: var(--line); }']], readAt()],
  ['3', 'integrity', 'a ranked bar 10% too long', [['(r.values[0] / max) * full', '(r.values[0] / max) * full * (i === 1 ? 1.1 : 1)']], readAt()],
  ['3', 'integrity', 'columns on a cut axis', [['y(v || 0), bw, y(0) - y(v || 0)', 'y(v || 0), bw, y(5) - y(v || 0)']], readAt()],
  ['3', 'integrity', 'a panel with its own scale', [['(1 - v / hi) * (H - z - 2)', '(1 - v / (k === 1 ? 10 : hi)) * (H - z - 2)']], readAt()],
  ['3', 'integrity', 'a line across the gap', [['else runs.push([]);', '']], readAt()],
  ['3', 'integrity', 'a range above its high value', [['y(r.ends[1]) : NaN', 'y(r.ends[1] * 1.15) : NaN']], readAt()],
  ['3', 'integrity', 'a table bar that is not in proportion', [["bar.style.setProperty('--v', (number(tr, k) || 0) / max);", "bar.style.setProperty('--v', Math.sqrt((number(tr, k) || 0) / max));"]], readAt()],
  ['4', 'hierarchy', 'a target line darker than the focal line', [['.target { stroke: color-mix(in oklab, var(--third) 88%, var(--surface)); }', '.target { stroke: var(--ink); }']], readAt()],
  ['4', 'hierarchy', 'value lines as strong as the context', [['.range { fill:', '.chart-svg .gridline { stroke: var(--line) !important; } .range { fill:']], readAt()],
  ['5', 'values', 'every value at "key"', [["if (sw.values === 'key' || clash || (pair && sw.values)) {", 'if (clash) {']], readAt({ state: 'B' })],
  ['5', 'values', 'every value on a pair of columns', [[' || (pair && sw.values)', '']], readAt()],
  ['5', 'values', 'a ranked bar without its value', [["      p.label('value', x0 + w + 8,", "      if (i !== 2) p.label('value', x0 + w + 8,"]], readAt({ state: 'B' })],
  ['5', 'values', 'no lowest value at "key"', [['add(Math.min(...all), []);', ''], ['.add(rows[0]);', ';']], readAt({ state: 'B' })],
  ['6', 'touch', 'the readout of the wrong row', [['go(where(e, touch ?? e), hold);', 'go(Math.max(0, where(e, touch ?? e) - 1), hold);']], touchAt(1)],
  ['6', 'touch', 'a sideways drag that does nothing', [['if (touch.drag) nearest(e);', '']], touchAt(1)],
  ['6', 'touch', 'a vertical drag that starts a readout', [['if (dx > 6 && dx > Math.abs(e.clientY - touch.clientY)) touch.drag = !units?.keep;', 'touch.drag = true;'], ['.chart-plot, .meter { touch-action: pan-y;', '.chart-plot, .meter { touch-action: none;']], touchAt(1)],
  ['6', 'touch', 'a readout out of the window', [['Math.max(edge, Math.min(side, room))', 'side + 200']], touchAt(5)],
  ['6', 'touch', 'a readout that stays after a tap outside', [['if (!chart.units && !chart.contains(e.target)) chart.leaveScrub();', 'void chart;'], ["on('blur', leave);", '']], touchAt(5)],
  ['6', 'touch', 'a meter that says the wrong count', [["h('b', '', max - value), free)", "h('b', '', max), free)"]], touchAt(7)],
  ['7', 'multiples', 'a line in one panel only', [['for (const s of svgs()) $(', 'for (const s of [svg]) $(']], touchAt(6)],
  ['7', 'multiples', 'heads that keep the touched value', [['for (const [el, was] of heads) el.textContent = was;', '']], touchAt(6)],
  ['8', 'sort', 'a sort that does not reorder', [['body.append(...rows.toSorted(by));', '']], sortAt()],
  ['8', 'sort', 'aria-sort says the other state', [["up ? 'ascending' : 'descending'", "up ? 'descending' : 'ascending'"]], sortAt()],
  ['8', 'sort', 'a head of 30 px', [['min-width: 44px; min-height: 44px; padding: 0; font-weight: inherit;', 'min-width: 44px; min-height: 30px; padding: 0; font-weight: inherit;']], sortAt()],
  ['9', 'keyboard', 'a plot that Tab does not reach', [['area.tabIndex = 0;', '']], (id, html, bad) => chartsKeys(id, { html }, bad)],
  ['9', 'keyboard', 'Down does nothing on ranked bars', [['down: flat,', 'down: false,']], (id, html, bad) => chartsKeys(id, { html }, bad)],
  ['9', 'keyboard', 'a readout below the window', [['Math.min(y, innerHeight - 4 - top - box.offsetHeight)', 'y']], (id, html, bad) => chartsKeys(id, { html }, bad)],
  ['9', 'keyboard', 'a readout above the window', [['Math.max(4 - top, ', 'Math.max(-1e4, ']], (id, html, bad) => chartsKeys(id, { html }, bad)],
  ['10', 'density', 'dense charts as high as the others', [['--chart-height: 150;', '--chart-height: 230;']], (id, html, bad) => chartsDensity(id, { html }, bad)],
  ['11', 'motion', 'a chart that draws twice', [['.filter((el) => !seen.has(el) && el.checkVisibility())', '.filter((el) => el.checkVisibility())'], ['if (rank < 2) return;\n\n    on(document', "if (rank < 2) return;\n    setInterval(() => { for (const el of document.querySelectorAll('.table[data-bars] .cell-bar')) el.animate({ opacity: [0, 1] }, 10); }, 900);\n    on(document"]], moveAt()],
  ['11', 'motion', 'an end state that is not Still', [['[data-motion="plotted"] {', '[data-motion="plotted"] .range { opacity: 0.5; }\n[data-motion="plotted"] {']], moveAt()],
  ['11', 'motion', 'values that wait for the pen', [['latest = now ? budget(0) - 20 : Infinity;', 'latest = Infinity;']], moveAt()],
  ['11', 'motion', 'a draw at Quiet', [["on(document, 'pieces:sort', sorted);", "on(document, 'pieces:sort', sorted);\n    for (const bar of $$('.bar')) bar.animate({ opacity: [0, 1] }, 700);"]], moveAt({ level: 'quiet', state: 'B' })],
  ['11', 'motion', 'a draw with reduced motion', [["calm.matches ? 'still' : asked", 'asked']], (id, html, bad) => chartsReduced(id, { html }, bad)],
  ['12', 'fallback', 'no table without script', [['.range { fill:', 'table[data-chart] { display: none; } .range { fill:']], (id, html, bad) => chartsPlain(id, { html }, bad)],
  ['12', 'fallback', 'print that cuts a figure', [['.figure { break-inside: avoid; }', '.figure { break-inside: auto; }']], (id, html, bad) => chartsPrint(id, { html }, bad)],
  ['13', 'host', 'the file opens at state B', [['"start":"report"', '"start":"console"', 'raw']], hostAt(), 'frame'],
  ['13', 'host', 'a touch that does not work in a frame', [[LIFT, '']], hostAt(), 'frame'],
  ['13', 'host', 'the same in the sandboxed host', [[LIFT, '']], hostAt({ sandbox: true }), 'artifact'],
];

/* ---- Real pages ------------------------------------------------------ */

const ROUND6 = JSON.parse(await readFile(path.join(ROOT, 'round6.json'), 'utf8'));
const FACTS = JSON.parse(await readFile(path.join(ROOT, 'content', 'real-snapshot.json'), 'utf8'));
/** The root attributes and the level of a real page at state B of round six. */
const realState = (page) => {
  if (page === 'real-grid') return UNIT_STATES.B;
  const { 'data-motion': level, ...attrs } = { ...ROUND6.variants.find((v) => v.id === 'survey').attrs, ...ROUND6.pageAttrs[page] };
  return { page, level, attrs, dense: attrs['data-density'] === 'dense' };
};
/** The row with the content of its issue page, and the stages of the work. */
const REAL_BOARD = { ...realState('real-work'), panels: ['Working', 'In review', 'Shipped', 'Stopped'], route: ['Working', 'In review', 'Shipped'], rows: { Shipped: FACTS.issue.key } };
const REAL_COUNT = { 'real-runbook': 1, 'real-story': 6, 'real-work': 0, 'real-grid': 6 };

/** The words that the rebuilt pages add: names of parts and of controls. None
    of them holds a number or says a fact. HOOKS.md "Real pages" lists them. */
const OWN_WORDS = new Set(['issues by state', 'state', 'check', 'grant', 'window', 'updated', 'project', 'limit', 'past hour, every five minutes, utc', 'every five minutes, utc', 'the values on this page are test values. the limit and the steps are from the runbook.', 'test values', 'work', 'search by key or title', 'opened', 'merged', 'pull request', 'review rounds', 'what the reviewer read', 'time', 'number', 'touch a square to read its issue and see its links.', 'open', 'older', 'newer']);

const plainText = (s) => String(s).replace(/`|\*\*|- \[.\] |### /g, '').replace(/ \u2014 /g, ', ').replace(/\s+/g, ' ').trim().toLowerCase();
/** Every text of the snapshot, and each form in which a page prints a date.
    The page with the unit plot also takes the lines of real-units.json. */
function snapshotWords(page) {
  const list = [], utc = { timeZone: 'UTC' };
  const day = (d) => [d.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', ...utc }), d.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', ...utc })];
  const date = (d) => { const [short, full] = day(d), clock = d.toISOString().slice(11, 16); list.push(short, full, clock, `${full}, ${clock} UTC`); };
  const walk = (v, key) => {
    if (v && typeof v === 'object') { for (const [k, x] of Object.entries(v)) { if (!Array.isArray(v)) list.push(k); walk(x, k); } return; }
    list.push(String(v));
    if (/^\d{4}-\d\d-\d\dT/.test(v)) date(new Date(v));
    if (key === 'reset') date(new Date(v * 1000));
  };
  walk(FACTS);
  for (const [t] of FACTS.runbook.values) date(new Date(t * 1000));
  for (const e of FACTS.issue.timeline) if (e.round) list.push(`Review round ${e.round}: ${e.outcome}`);
  for (const p of FACTS.issue.pullRequests) list.push(`#${p.number} ${p.title}`, `PR #${p.number}`);
  for (const r of FACTS.work.rows) for (const p of r.pullRequests) list.push(`#${p.number} ${p.title}`, `PR #${p.number}`);
  for (const l of FACTS.story.lists) list.push(`${l.title} ${l.count}`);
  const { grant, window } = FACTS.runbook.metric;
  list.push(`${grant}, ${window}`, `limit ${FACTS.runbook.limit}`);
  if (page === 'real-grid') for (const u of UNITS) list.push([u.key, u.state, u.title, ...u.days].join(''));
  return list.map(plainText);
}

/** Each text of the author, by the smallest block that holds it. */
function realTexts() {
  const blocks = 'h1, h2, h3, p, li, dt, dd, th, td, caption, figcaption, button, label > span, time, .state, .row-id, .row-title, .row-facts, .count, .kicker-name, .kicker-rev, a.btn, summary b, .meter-label b, summary > span', out = new Map();
  const walk = document.createTreeWalker(document.querySelector('.page'), NodeFilter.SHOW_TEXT);
  while (walk.nextNode()) {
    const el = walk.currentNode.parentElement.closest(blocks);
    if (walk.currentNode.data.trim()) out.set(el ?? walk.currentNode, (out.get(el ?? walk.currentNode) ?? '') + walk.currentNode.data);
  }
  const text = (el, sel) => el.querySelector(sel)?.textContent.trim();
  const table = (t) => ({ caption: text(t, 'caption'), claim: t.closest('.figure').querySelector('.claim')?.textContent.trim(), rows: [...t.querySelectorAll('tbody tr')].map((tr) => [...tr.cells].map((c) => c.textContent.trim())), heads: [...t.querySelectorAll('thead th')].map((th) => th.textContent.trim()), target: t.dataset.target, labels: [...t.querySelectorAll('[data-label]')].map((e) => e.dataset.label) });
  return {
    texts: [...out.values()], title: text(document, 'h1'),
    tables: [...document.querySelectorAll('table')].map(table),
    stats: [...document.querySelectorAll('.stat')].map((s) => [text(s, 'dt'), text(s, '.value'), text(s, '.delta')]),
    meters: [...document.querySelectorAll('.meter')].map((m) => [m.dataset.value, m.dataset.max, text(m, '.meter-label')]),
    counts: [...document.querySelectorAll('[role="tab"]')].map((b) => [b.firstChild.data.trim(), text(b, '.count')]),
    readout: text(document, '.readout'),
    panels: [...document.querySelectorAll('[role="tabpanel"]')].map((p) => [p.dataset.name, p.dataset.total, p.querySelectorAll('.row').length]),
    rows: [...document.querySelectorAll('.row')].map((r) => ({ key: text(r, '.row-id'), id: r.dataset.id, title: text(r, '.row-title'), state: text(r, 'summary .state'), facts: text(r, '.row-facts'), panel: r.closest('[role="tabpanel"]')?.dataset.name, links: [...r.querySelectorAll('a')].map((a) => a.getAttribute('href')), spec: Object.fromEntries([...r.querySelectorAll('.spec:not(.over) > div')].map((d) => [text(d, 'dt'), text(d, 'dd')])) })),
  };
}

/** 2. The same facts. It reads the content before any script. */
async function realFacts(id, o, bad) {
  const { tab } = await openCharts(id, { ...o, script: false }), got = await tab.evaluate(realTexts), words = snapshotWords(o.page), all = words.join(' \n ');
  // An empty list says how many rows it holds. The count of rows is checked below.
  const own = (t) => OWN_WORDS.has(t) || got.panels.some(([name, , n]) => t === plainText(`No row in ${name} matches. Clear the search to see all ${n}.`));
  await tab.close();
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b), short = (s) => String(s).slice(0, 90);
  const counts = got.panels.map(([, , n]) => String(n));
  for (const text of new Set(got.texts.flatMap((t) => plainText(t).split(' · ')))) {
    if (own(text) || all.includes(text)) continue;
    // Two texts with their own check below.
    if (text === plainText(got.readout ?? '') || got.rows.some((r) => plainText(r.facts) === text)) continue;
    bad('facts', `"${short(text)}" is not in the snapshot`);
  }
  const numbers = new Set((all.match(/\d[\d.,:]*\d|\d/g) ?? []));
  for (const n of new Set(got.texts.flatMap((t) => t.match(/\d[\d.,:]*\d|\d/g) ?? []))) if (!numbers.has(n) && !counts.includes(n)) bad('facts', `the number ${n} is not in the snapshot`);
  for (const w of OWN_WORDS) if (/\d/.test(w)) bad('facts', `an own word holds a number: ${w}`);

  const { story, work, runbook } = FACTS;
  const grid = o.page === 'real-grid';
  if (o.page === 'real-story' || grid) {
    for (const t of got.tables) {
      if (t.caption === 'Issues by state') { if (!same(Object.fromEntries(t.rows.map(([k, v]) => [k, +v]).sort()), Object.fromEntries(Object.entries(story.states).sort()))) bad('facts', 'the states differ from the snapshot'); if (grid && t.claim !== story.project.label) bad('facts', `the claim is "${t.claim}"`); continue; }
      const f = story.figures.find((x) => x.caption === t.caption);
      if (!f) { bad('facts', `no figure "${t.caption}" in the snapshot`); continue; }
      if (!same(t.rows, f.rows)) bad('facts', `the numbers of "${t.caption}" differ: ${short(JSON.stringify(t.rows.find((r, i) => !same(r, f.rows[i]))))}`);
      if (t.claim !== f.headline) bad('facts', `the claim is "${t.claim}", not "${f.headline}"`);
      for (const l of t.labels) if (!f.rows.at(-1).includes(parseFloat(l).toString())) bad('facts', `the end of a line says ${l}`);
    }
    if (got.tables.length !== story.figures.length + 1) bad('facts', `${got.tables.length} tables`);
    if (!same(got.meters.map((m) => m.slice(0, 2)), grid ? [] : [[String(story.states.Shipped), String(work.total)]])) bad('facts', `the meter says ${got.meters}`);
  }
  if (o.page === 'real-runbook') {
    const clock = (t) => new Date(t * 1000).toISOString().slice(11, 16), values = new Map(runbook.values.map(([t, v]) => [clock(t), v])), rows = got.tables[0].rows;
    for (const [t, v] of rows) if (values.get(t) !== v) bad('facts', `${t} is ${v}, not ${values.get(t)}`);
    if (rows[0][1] !== runbook.values[0][1] || rows.at(-1)[1] !== runbook.values.at(-1)[1]) bad('facts', 'the past hour does not start and end where the snapshot does');
    if (+got.tables[0].target !== runbook.limit) bad('facts', `the limit line is ${got.tables[0].target}`);
    if (got.stats[0]?.[1] !== runbook.values.at(-1)[1] || got.stats[0]?.[2] !== `limit ${runbook.limit}`) bad('facts', `the value says ${got.stats[0]}`);
    // Every step of the book, in its order.
    const steps = plainText(runbook.words.split('OPERATOR STEPS\n')[1]), page = got.texts.map(plainText).filter((t) => steps.includes(t) && t.length > 40).join(' ');
    if (page !== steps) bad('facts', `the steps are ${page.length} characters, the book has ${steps.length}`);
  }
  if (o.page === 'real-work' || o.page === 'real-story' || grid) for (const r of got.rows) {
    const want = work.rows.find((w) => w.key === r.key);
    if (!want) { bad('facts', `no row ${r.key} in the snapshot`); continue; }
    if (r.title !== want.title.replace(/ \u2014 /g, ', ')) bad('facts', `${r.key}: the title is "${short(r.title)}"`);
    if (r.id !== r.key || r.state !== want.state || (r.panel && r.panel !== want.state)) bad('facts', `${r.key}: ${r.state} in ${r.panel}`);
    if (r.facts !== (want.merged && want.state === 'Shipped' ? `merged ${want.merged}` : `opened ${want.opened}`)) bad('facts', `${r.key}: the row says ${r.facts}`);
    if (!r.spec.Opened?.startsWith(want.opened)) bad('facts', `${r.key}: opened ${r.spec.Opened}`);
    if ((r.spec.Merged ?? '').slice(0, want.merged?.length ?? 0) !== (want.merged ?? '')) bad('facts', `${r.key}: merged ${r.spec.Merged}`);
    for (const p of want.pullRequests) if (!r.spec['Pull request']?.includes(`#${p.number} ${p.title}`)) bad('facts', `${r.key}: pull request ${r.spec['Pull request']}`);
    if (!r.links.includes(`https://jomcgi.dev/factory/issues/${r.key}`)) bad('facts', `${r.key}: no link to its page`);
    if (r.spec['Review rounds'] && +r.spec['Review rounds'] !== want.reviews) bad('facts', `${r.key}: ${r.spec['Review rounds']} review rounds`);
  }
  if (o.page === 'real-work') {
    if (got.rows.length < 24 || new Set(got.rows.map((r) => r.key)).size !== got.rows.length) bad('facts', `${got.rows.length} rows`);
    if (!same(Object.fromEntries(got.counts.map(([k, v]) => [k, +v])), story.states)) bad('facts', `the tabs say ${got.counts.join(' ')}`);
    const [name, total, n] = got.panels[0];
    if (got.readout !== `${name}: ${n} of ${total} shown.`) bad('facts', `the list says "${got.readout}"`);
    for (const [k, v] of got.panels) if (+v !== story.states[k]) bad('facts', `${k} has ${v}`);
  }
  return `${got.texts.length} texts, ${got.tables.length} tables, ${got.rows.length} rows`;
}

/** 4. Long text: words that break, text that is cut, text over text. */
function longText({ within }) {
  const out = [], root = document.querySelector(within), words = [], boxes = [];
  const seen = (el) => el.checkVisibility({ visibilityProperty: true, opacityProperty: true }) && !el.closest('.vh, [aria-hidden="true"], [aria-live], .sheet-dim');
  const sheet = document.querySelector('dialog.sheet');
  /** What the boxes over an element let through: the window of each box that does not show its overflow. */
  const windows = new Map();
  const shown = (el) => {
    if (!el || el === document.body) return { x0: -1e9, x1: 1e9, y0: -1e9, y1: 1e9 };
    if (windows.has(el)) return windows.get(el);
    const up = shown(el.parentElement), cs = getComputedStyle(el), r = el.getBoundingClientRect(), box = { ...up };
    // An svg element has no box of its own to cut with.
    if (!(el instanceof SVGElement) || el.tagName === 'svg') {
      if (cs.overflowX !== 'visible') { box.x0 = Math.max(up.x0, r.left); box.x1 = Math.min(up.x1, r.right); }
      if (cs.overflowY !== 'visible') { box.y0 = Math.max(up.y0, r.top); box.y1 = Math.min(up.y1, r.bottom); }
    }
    windows.set(el, box);
    return box;
  };
  const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT), range = document.createRange();
  while (walk.nextNode()) {
    const node = walk.currentNode, el = node.parentElement, svg = !!el.closest('svg');
    if (!node.data.trim() || (!seen(el) && !svg) || (svg && !el.checkVisibility({ visibilityProperty: true, opacityProperty: true }))) continue;
    if (sheet && within !== 'dialog.sheet' && !sheet.contains(el)) continue;
    // A line can end after a space, a hyphen, a dash or a slash, and at a <wbr>.
    if (!svg) for (const m of node.data.matchAll(/[^\s\-–/]+[-–/]*/g)) {
      range.setStart(node, m.index);
      range.setEnd(node, m.index + m[0].length);
      const lines = new Set([...range.getClientRects()].filter((r) => r.width > 0.5).map((r) => Math.round(r.top)));
      // A commit hash of 40 letters is longer than a line of a phone, and it has no word to keep.
      if (lines.size > 1 && !/^[0-9a-f]{40}\.?$/.test(m[0])) words.push(m[0]);
    }
    range.selectNodeContents(node);
    // The part of a text that a box cuts or scrolls away lies over nothing.
    const cut = shown(el);
    for (const r of range.getClientRects()) {
      const x0 = Math.max(r.left, cut.x0), x1 = Math.min(r.right, cut.x1), top = Math.max(r.top, cut.y0), high = Math.min(r.bottom, cut.y1) - top;
      if (x1 - x0 > 0.5 && high > 0.5) boxes.push({ x0, x1, y0: top + high * 0.22, y1: top + high * 0.78, text: node.data.trim().slice(0, 24), el });
    }
    // Text that a scroll brings into view is not cut: stop at the first scroll box.
    for (let e = el; e && e !== document.body; e = e.parentElement) {
      const cs = getComputedStyle(e), scrolls = (v) => /auto|scroll/.test(v);
      if (cs.overflowX === 'visible' && cs.overflowY === 'visible') continue;
      const r = e.getBoundingClientRect(), t = range.getBoundingClientRect();
      if ((t.right > r.right + 1 || t.left < r.left - 1) && !scrolls(cs.overflowX)) { out.push({ check: 'long-cut', detail: `"${node.data.trim().slice(0, 40)}" is cut at its side` }); break; }
      if ((t.bottom > r.bottom + 3 || t.top < r.top - 3) && !scrolls(cs.overflowY)) { out.push({ check: 'long-cut', detail: `"${node.data.trim().slice(0, 40)}" is cut at its foot` }); break; }
      if (scrolls(cs.overflowY)) break;
    }
  }
  for (const w of new Set(words)) out.push({ check: 'long-break', detail: `"${w}" breaks inside a word` });
  boxes.sort((a, b) => a.y0 - b.y0);
  const fixed = (el) => !!el.closest('.sheet-bar, .sheet .actions');
  boxes.forEach((a, i) => { for (let k = i + 1; k < boxes.length && boxes[k].y0 < a.y1; k++) { const b = boxes[k]; if (a.x0 < b.x1 - 1 && b.x0 < a.x1 - 1 && fixed(a.el) === fixed(b.el)) out.push({ check: 'long-over', detail: `"${a.text}" lies over "${b.text}"` }); } });
  return out;
}
async function realLong(id, o, bad) {
  const { tab, errors } = await openCharts(id, o), say = (what, list) => { for (const f of list) bad(f.check, `${what}: ${f.detail}`); };
  // The page at rest: a part that has not drawn yet would keep its text from the check.
  const read = async (within = '.page') => { await tab.evaluate(() => window.Motion?.finish()); await settle(tab); return tab.evaluate(longText, { within }); };
  if (o.longest) await tab.evaluate((title) => {
    for (const el of document.querySelectorAll('.row-title')) el.textContent = title;
  }, FACTS.work.longest);
  await settle(tab);
  say('as it opens', await read());
  if (await tab.$('.row')) {
    // A sheet holds the same text on its own ground.
    if (o.page === 'real-work') for (const key of [FACTS.issue.key, FACTS.work.rows[0].key]) {
      await tab.evaluate((name) => { const row = document.querySelector(`.row[data-id="${name}"]`); document.getElementById(row.closest('[role="tabpanel"]').getAttribute('aria-labelledby')).click(); row.querySelector('summary').click(); }, key);
      await calm(tab);
      if (!await tab.$('dialog.sheet')) { bad('long-cut', 'no sheet to read'); break; }
      await tab.evaluate(() => document.querySelectorAll('.sheet .row-body details').forEach((d) => { d.open = true; }));
      say(`the sheet of ${key}`, await read('dialog.sheet'));
      await tab.keyboard.press('Escape');
      await calm(tab);
    }
    await tab.evaluate(() => { document.querySelectorAll('[role="tabpanel"]').forEach((p) => { p.hidden = false; }); document.querySelectorAll('.page details').forEach((d) => { d.open = true; }); });
    await settle(tab);
    say('opened', await read());
    const wide = await tab.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    if (wide > 0) bad('long-cut', `opened, the page is ${wide} px too wide`);
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 1 and 3. The audit of a page at rest and opened, and each of its charts. */
async function realRead(id, o, bad) {
  const css = await readFile(path.join(ROOT, 'directions', `${id}.css`), 'utf8'), { families } = JSON.parse(await readFile(path.join(ROOT, 'fonts.json'), 'utf8'));
  let more = '';
  if (REAL_COUNT[o.page]) {
    const got = await chartsRead(id, { ...o, level: 'still' }, bad);
    if (got.figures.length !== REAL_COUNT[o.page]) bad('structure', `${got.figures.length} figures, not ${REAL_COUNT[o.page]}`);
    more = `lie factor ${got.lies.slice(0, 2).map((l) => l.toFixed(3)).join(' to ')} on ${got.lies[2]} marks`;
  }
  const { tab, errors, phone } = await openCharts(id, { ...o, level: 'still' });
  const found = [...await tab.evaluate(audit, { phone }), ...await tab.evaluate(fontCheck, Object.keys(families).filter((f) => css.includes(`"${f}"`)))];
  // What the reader came for is on the first screen of a phone, and the states
  // of the story take a third of a screen at most.
  const first = await tab.evaluate(() => {
    const foot = (sel) => Math.round(document.querySelector(sel)?.getBoundingClientRect().bottom ?? 1e4), split = document.querySelector('.split:has(.meter)');
    return { story: foot('.figure .chart'), runbook: foot('.stat'), work: foot('.row'), grid: foot('.unit-key'), split: split && Math.round(split.getBoundingClientRect().height), page: document.documentElement.scrollHeight, meter: [...document.querySelectorAll('.meter-bar i')].map((i) => i.getBoundingClientRect().width / i.parentNode.getBoundingClientRect().width) };
  });
  if (o.size === '390x844') {
    const y = first[o.page.slice(5)];
    if (y > 735) found.push({ check: 'first-screen', detail: `the answer ends at ${y} px` });
    if (first.split > 245) found.push({ check: 'first-screen', detail: `the states take ${first.split} px` });
    more += `, the answer ends at ${y} px, the page is ${first.page} px${first.split ? `, the states take ${first.split} px` : ''}`;
  }
  // The words of a meter are on the page. A touch adds none of its own.
  for (const m of await tab.$$('.meter')) {
    await m.hover();
    await settle(tab);
    const said = await m.evaluate((e) => e.querySelector('.m-readout')?.textContent ?? '');
    if (said) found.push({ check: 'facts', detail: `a touch on the meter says "${said}"` });
    await tab.mouse.move(1, 1);
  }
  for (const v of first.meter) if (Math.abs(v - FACTS.story.states.Shipped / FACTS.work.total) > 0.005) found.push({ check: 'integrity', detail: `the meter is ${(v * 100).toFixed(1)}% full` });
  if (phone) { const dead = await deadRows(await full(tab)); if (dead.best > DEAD_ROWS) found.push({ check: 'dead-space', detail: `${dead.best} px blank at ${dead.at}` }); }
  await tab.evaluate(() => { document.querySelectorAll('details').forEach((d) => { d.open = true; }); document.querySelectorAll('[role=tabpanel], .empty').forEach((p) => { p.hidden = false; }); });
  await settle(tab);
  found.push(...(await tab.evaluate(audit, { phone })).map((f) => ({ ...f, detail: `opened: ${f.detail}` })));
  await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: o.theme }, ...REDUCED]);
  found.push(...await tab.evaluate(motionCheck));
  for (const f of new Map(found.map((x) => [x.check + x.detail.replace('opened: ', ''), x])).values()) bad(f.check, f.detail);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return more.replace(/^, /, '');
}

/** 5. The facts of the issue in the open sheet, each one visible. */
async function realSheet(id, o, bad) {
  const page = await openBoard(id, o.size, { ...REAL_BOARD, ...o }), { tab } = page;
  await page.goTo('Shipped');
  await page.enter(FACTS.issue.key);
  await calm(tab);
  const got = await page.read();
  if (!got?.modal) bad('sheet-facts', 'no sheet');
  else {
    await tab.evaluate(() => document.querySelectorAll('.sheet details').forEach((d) => { d.open = true; }));
    const text = await tab.$eval('.sheet', (e) => { const parts = [], walk = document.createTreeWalker(e, NodeFilter.SHOW_TEXT); while (walk.nextNode()) if (walk.currentNode.parentElement.checkVisibility()) parts.push(walk.currentNode.data); return parts.join(''); });
    const flat = (s) => plainText(s).replace(/[\s.]+/g, ''), all = flat(text), { issue } = FACTS;
    const need = [issue.title, issue.state, issue.key, ...issue.pullRequests.flatMap((p) => [`#${p.number}`, p.title]), ...issue.description.split(/\n+/).map((l) => l.replace(/^\*\*[^*]+:\*\*\s*/, '')).filter(Boolean)];
    for (const e of issue.timeline.filter((x) => x.kind === 'review')) {
      need.push(`Review round ${e.round}: ${e.outcome}`, e.findings.split('\n')[0]);
      for (const m of e.findings.matchAll(/\): (.+)/g)) need.push(m[1]);
      for (const l of e.findings.split('\n\n').slice(1)) if (/^Reviewed/.test(l)) need.push(l);
    }
    for (const n of need) if (!all.includes(flat(n))) bad('sheet-facts', `the sheet does not say "${n.slice(0, 70)}"`);
    await page.leave();
    await calm(tab);
    await closed(page, FACTS.issue.key, bad, 'after the close');
  }
  page.errors.forEach((e) => bad('script', e));
  await tab.close();
  return got && `${got.spec.length} facts, ${got.view.high} px of content`;
}

/** 6. Without script every row, with its fold, and every table is there. */
async function realPlain(id, o, bad) {
  if (REAL_COUNT[o.page]) await chartsPlain(id, { ...o, count: REAL_COUNT[o.page] }, bad);
  const { tab } = await openCharts(id, { ...o, script: false });
  const rows = await tab.$$('.page .row > details > summary');
  for (const s of rows) await s.evaluate((e) => { e.parentNode.open = true; });
  const got = await tab.evaluate(() => {
    document.querySelectorAll('.row details, .units').forEach((d) => { d.open = true; });
    const hidden = [], walk = document.createTreeWalker(document.querySelector('.page'), NodeFilter.SHOW_TEXT);
    while (walk.nextNode()) { const e = walk.currentNode.parentElement; if (walk.currentNode.data.trim() && !e.checkVisibility() && !e.closest('.empty, .filterbar, .readout, [role="tablist"], .dispatch')) hidden.push(walk.currentNode.data.trim().slice(0, 40)); }
    return { hidden, wide: document.documentElement.scrollWidth - document.documentElement.clientWidth, meter: document.querySelector('.meter-label')?.checkVisibility() ?? true };
  });
  if (got.hidden.length) bad('fallback', `without script ${got.hidden.length} texts are hidden: ${got.hidden.slice(0, 3).join('; ')}`);
  if (got.wide > 0) bad('fallback', `without script the page is ${got.wide} px too wide`);
  if (!got.meter) bad('fallback', 'without script the meter says nothing');
  await tab.close();
  if (o.page === 'real-work') await sheetOff(id, { ...REAL_BOARD, page: o.page, size: o.size === '1360x900' ? o.size : '390x844', way: 'no script' }, bad);
}

/** 7. No request: read, scroll, open and touch the page, and count. */
async function realQuiet(id, o, bad) {
  const tab = await browser.newPage(), asked = [], file = o.html ?? specimen(id, o.page);
  tab.on('request', (r) => { if (!/^(data|blob):/.test(r.url()) && r.url().split('?')[0] !== file) asked.push(r.url()); });
  await tab.setViewport({ deviceScaleFactor: 1, ...CHART_SIZES['390x844'] });
  await withRoot(tab, o.attrs);
  await tab.goto(`${file}?motion=${o.level}`, { waitUntil: 'load' });
  await tab.evaluate(scrollThrough);
  await tab.evaluate(async () => {
    for (const el of document.querySelectorAll('[role="tab"], .row summary, .sheet-back')) { el.click(); await new Promise((r) => setTimeout(r, 30)); document.querySelector('.sheet-back')?.click(); }
    for (const el of document.querySelectorAll('.chart-plot')) { const r = el.getBoundingClientRect(); for (const type of ['pointermove', 'pointerdown', 'pointerup']) el.dispatchEvent(new PointerEvent(type, { bubbles: true, clientX: r.left + 80, clientY: r.top + 40, pointerType: 'touch' })); }
  });
  await sleep(600);
  const timed = await tab.evaluate(() => performance.getEntriesByType('resource').map((e) => e.name).filter((n) => !/^(data|blob):/.test(n)));
  for (const url of new Set([...asked, ...timed])) bad('request', `the page asks for ${url}`);
  await tab.close();
}

/** 8. The round file, and a sandboxed host. */
async function realHost(o, bad) {
  const body = await readFile(o.file ?? path.join(ROOT, '..', 'survey-round-6.html'));
  const server = createServer((req, res) => {
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(req.url === '/host' ? '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{display:block;border:0;width:390px;height:700px}</style><iframe id="host" src="/" sandbox="allow-scripts"></iframe>' : req.url === '/' ? body : '');
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const base = `http://127.0.0.1:${server.address().port}`, tab = await browser.newPage(), errors = [], phone = o.width < 760, say = (detail) => bad('host', detail);
  try {
    tab.on('pageerror', (e) => errors.push(String(e)));
    tab.on('console', (m) => m.type() === 'error' && !/favicon/.test(m.text() + m.location().url) && errors.push(m.text()));
    tab.on('request', (r) => { if (/^https?:/.test(r.url()) && !r.url().startsWith(base)) errors.push(`a request to ${r.url()}`); });
    await tab.evaluateOnNewDocument(chartTools);
    await tab.setViewport({ deviceScaleFactor: 1, width: o.width, height: o.height, ...(phone ? { isMobile: true, hasTouch: true } : {}) });
    await tab.goto(`${base}${o.sandbox ? '/host' : '/'}`, { waitUntil: 'load' });
    const top = o.sandbox ? await (await tab.$('#host')).contentFrame() : tab.mainFrame();
    const ready = async () => { await top.waitForFunction(() => document.querySelector('iframe[data-state="ready"]') && !document.querySelector('.set[data-pending]'), { timeout: 20000, polling: 50 }); await sleep(900); };
    const now = () => top.evaluate(() => Object.fromEntries([...document.querySelectorAll('.seg')].map((s) => [s.dataset.key, s.querySelector('[aria-pressed="true"]')?.value])));
    const frames = async () => Promise.all((await top.$$('.frame iframe')).map(async (handle) => ({ handle, inner: await handle.contentFrame() })));
    const what = ({ inner }) => inner.evaluate(() => {
      const img = [...document.images], d = document.documentElement.dataset;
      return img.length ? { picture: true, images: img.map((i) => ({ alt: i.alt, wide: i.naturalWidth, high: i.naturalHeight, shown: i.getBoundingClientRect().width, line: i.previousElementSibling?.textContent ?? '' })), scroll: scrollY } : { picture: false, page: d.page, motion: d.motion, density: d.density ?? '', rows: d.rows ?? '', marks: d.marks, colours: d.colours, words: document.querySelectorAll('img').length, scroll: scrollY };
    });
    const choose = async (key, value) => { await top.$eval(`.seg[data-key="${key}"] button[value="${value}"]`, (e) => e.click()); await sleep(150); await ready(); };
    const press = async ({ handle }, x, y) => {
      const box = await handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; });
      const at = [box.x + x * box.scale, box.y + y * box.scale];
      await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at));
      return at;
    };
    const picture = (got, page) => {
      const want = ROUND6.pictures[page];
      if (!got.picture) return say(`${page}: state A shows no picture`);
      if (got.images.length !== want.length) say(`${page}: ${got.images.length} pictures, not ${want.length}`);
      got.images.forEach((i, n) => {
        if (i.alt !== want[n]?.alt || !i.alt) say(`${page}: the picture has the alt "${i.alt}"`);
        if (i.line !== want[n]?.line) say(`${page}: the line over the picture says "${i.line}"`);
        if (i.wide !== 780 || i.high < 1000 || Math.abs(i.shown - 390) > 1) say(`${page}: the picture is ${i.wide} by ${i.high}, shown at ${i.shown}`);
      });
      if (got.scroll) say(`${page}: the picture opens at ${got.scroll} px`);
    };
    const live = (got, page) => {
      const want = { ...ROUND6.pageAttrs[page] };
      if (got.picture || got.page !== page || got.motion !== want['data-motion'] || got.density !== (want['data-density'] ?? '') || got.rows !== (want['data-rows'] ?? '') || got.marks !== 'marker overprint' || got.colours !== 'project') say(`${page}: state B is ${JSON.stringify(got)}`);
      if (got.scroll) say(`${page}: the page opens at ${got.scroll} px`);
    };
    await ready();
    const start = await now(), open = await frames();
    if (start.a !== 'real-story') say(`it opens at ${start.a}`);
    if (phone) {
      if (start.v !== 'one' || open.length !== 1) say(`it opens in view ${start.v} with ${open.length} frames`);
      live(await what(open[0]), 'real-story');
    } else {
      if (start.v !== 'ten' || open.length !== 2) say(`it opens in view ${start.v} with ${open.length} frames`);
      else { picture(await what(open[0]), 'real-story'); live(await what(open[1]), 'real-story'); }
      const sizes = await Promise.all(open.map(({ handle }) => handle.evaluate((e) => Math.round(e.getBoundingClientRect().width))));
      if (sizes.some((w) => Math.abs(w - 390) > 2)) say(`the first screens are ${sizes.join(' and ')} px wide`);
      await choose('v', 'one');
      live(await what((await frames())[0]), 'real-story');
    }

    // A touch on a chart answers in the frame.
    for (const page of ['real-story', 'real-runbook']) {
      if (page !== 'real-story') await choose('a', page);
      const [frame] = await frames(), { inner, handle } = frame;
      await inner.evaluate(() => window.charts.show(0));
      await handle.evaluate((e) => e.scrollIntoView({ block: 'nearest', behavior: 'instant' }));
      await sleep(200);
      const at = await inner.evaluate(() => window.charts.spot(0, 1));
      if (phone) await press(frame, at.x, at.y); else { const box = await handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; }); await tab.mouse.move(box.x + at.x * box.scale, box.y + at.y * box.scale); }
      await sleep(200);
      await sameAnswer(inner, 0, 1, `a touch on the first chart of ${page}`, 'host', (c, d) => say(d));
      if (!phone) await tab.mouse.move(1, 1);
    }
    // A tap on a work row opens its sheet, and Back closes it.
    await choose('a', 'real-work');
    {
      const [frame] = await frames(), { inner, handle } = frame;
      live(await what(frame), 'real-work');
      const spot = (sel) => inner.$eval(sel, (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
      await inner.$eval('.row summary', (e) => e.scrollIntoView({ block: 'center', behavior: 'instant' }));
      await handle.evaluate((e) => e.scrollIntoView({ block: 'nearest', behavior: 'instant' }));
      await sleep(200);
      await press(frame, ...await spot('.row summary'));
      await sleep(700);
      const got = await inner.evaluate(readSheet);
      if (!got?.modal || got.id !== FACTS.work.rows[0].key) say(`a tap on a work row gives ${got ? got.id : 'no sheet'}`);
      else {
        await press(frame, ...await spot('.sheet-back'));
        await sleep(700);
        if (await inner.$('.sheet')) say('the sheet does not close');
      }
      // Leave the reading place low: a change of state must not keep it.
      await inner.evaluate(() => scrollTo(0, 600));
      await sleep(200);
    }
    // One step to state A: the picture, its line and its text.
    for (const page of ['real-work', 'real-runbook', 'real-story']) {
      if (page !== 'real-work') await choose('a', page);
      if (page === 'real-work') { if (phone) await top.$eval('#prev', (e) => e.click()); else { await tab.mouse.click(4, o.height - 4); await tab.keyboard.press('ArrowLeft'); } await sleep(150); await ready(); }
      const [frame] = await frames();
      picture(await what(frame), page);
      await frame.inner.evaluate(() => scrollTo(0, 500));
      if (!await frame.inner.evaluate(() => scrollY)) say(`${page}: the picture does not scroll`);
    }
    await top.$eval('#next', (e) => e.click());
    await sleep(150);
    await ready();
    live(await what((await frames())[0]), 'real-story');
    errors.forEach((e) => bad('script', e));
  } finally { await tab.close(); server.close(); }
}

async function checkReal(id) {
  const from = failures.length;
  const run = async (page, level, where, job) => {
    if (ONLY && !ONLY.test(`${page} ${where.width} ${where.theme ?? ''} ${level}`)) return;
    states++;
    const n = failures.length, bad = (check, detail) => fail({ direction: id, page, level, ...where }, check, detail);
    const more = await job(bad).catch((e) => bad('script', String(e)));
    console.log(`${id} ${page} ${where.width} ${where.theme ?? ''} ${level}: ${typeof more === 'string' && more ? `${more}, ` : ''}${failures.length - n} failures`);
  };
  for (const page of REAL) {
    const own = realState(page), count = REAL_COUNT[page], state = { ...own, count };
    await run(page, 'facts', { width: '390x844' }, (bad) => realFacts(id, state, bad));
    for (const size of ['390x844', '1360x900', '360x740']) for (const theme of size === '360x740' ? ['light'] : THEMES) {
      const o = { ...state, size, theme }, where = { width: size, theme };
      await run(page, 'read', where, (bad) => realRead(id, o, bad));
      if (!count) continue;
      if (size !== '1360x900') await run(page, 'touch', where, (bad) => chartsTouch(id, o, bad));
      await run(page, 'keys', where, (bad) => chartsKeys(id, o, bad));
      await run(page, own.level, where, (bad) => chartsMotion(id, o, bad));
    }
    for (const size of ['390x844', '1360x900', '360x740']) {
      const o = { ...state, size }, where = { width: size };
      await run(page, 'long text', where, (bad) => realLong(id, o, bad));
      if (page !== 'real-runbook') await run(page, 'the longest title', where, (bad) => realLong(id, { ...o, longest: true }, bad));
      await run(page, 'no script', where, (bad) => realPlain(id, o, bad));
      if (count) await run(page, 'reduced motion', where, (bad) => chartsReduced(id, o, bad));
      if (count) await run(page, 'print', where, (bad) => chartsPrint(id, o, bad));
    }
    await run(page, 'requests', { width: '390x844' }, (bad) => realQuiet(id, state, bad));
  }
  const page = 'real-work';
  for (const size of Object.keys(SHEET_SIZES)) {
    for (const theme of THEMES) await run(page, 'sheet', { width: size, theme }, (bad) => sheetPass(id, { ...REAL_BOARD, size, theme }, bad));
    await run(page, 'sheet, still', { width: size }, (bad) => sheetPass(id, { ...REAL_BOARD, size, level: 'still', cut: true }, bad));
    await run(page, 'sheet, facts', { width: size }, (bad) => realSheet(id, { size }, bad));
    await run(page, 'sheet, turned', { width: size }, (bad) => sheetTurn(id, { ...REAL_BOARD, panels: ['Working'], size }, bad));
    if (size.startsWith('390')) await run(page, 'sheet, drag', { width: size }, (bad) => sheetDrag(id, { ...REAL_BOARD, panels: ['Shipped'], size }, bad));
    await run(page, 'sheet, time', { width: size }, (bad) => sheetTime(id, { ...REAL_BOARD, panels: ['Shipped'], size }, bad));
  }
  for (const [width, height] of [[390, 844], [1440, 900], [1280, 720]]) await run('real', 'round file', { width: `${width}x${height}` }, (bad) => realHost({ width, height }, bad));
  await run('real', 'sandboxed host', { width: '390x700' }, (bad) => realHost({ width: 390, height: 844, sandbox: true, file: path.join(ROOT, 'dist', 'survey-round-6-artifact.html') }, bad));
  await checkUnits(id, run);
  if (!flags.has('--no-sheets') && !ONLY) { await realSheets(id); await unitSheets(id); }
  if (ONLY?.source === 'thread sheet') await threadSheet(id);
  console.log(`${id} real: ${failures.length - from} failures`);
}

/** The contact sheets: each page of today beside its rebuild, and the three
    rebuilt pages on a wide window. */
async function realSheets(id) {
  const phone = [], desk = [];
  for (const page of ['real-story', 'real-work', 'real-runbook']) {
    for (const { file } of ROUND6.pictures[page]) phone.push({ label: `Today, ${file.split('-')[1]}`, width: 390, data: (await readFile(path.join(EVIDENCE, file))).toString('base64') });
    for (const size of ['390x844', '1360x900']) {
      const { tab } = await openCharts(id, { ...realState(page), size, level: 'still' });
      await wholePage(tab);
      (size === '390x844' ? phone : desk).push({ label: `Survey, ${page.slice(5)}`, width: parseInt(size, 10), data: await tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64', fullPage: true }) });
      await tab.close();
    }
  }
  // The open sheet of the issue stands beside its page of today.
  const { tab, goTo, enter } = await openBoard(id, '390x844', { ...REAL_BOARD, level: 'still' });
  await goTo('Shipped');
  await enter(FACTS.issue.key);
  await calm(tab);
  const high = await tab.$eval('.sheet-view', (e) => e.scrollHeight + e.previousElementSibling.offsetHeight);
  await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[390], height: high });
  await settle(tab);
  phone.splice(phone.findIndex((p) => p.label === 'Survey, work') + 1, 0, { label: 'Survey, its sheet', width: 390, data: await tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64' }) });
  await tab.close();
  await sheet(path.join(EVIDENCE, `${id}-real.webp`), phone, 0.6, 500_000);
  await sheet(path.join(EVIDENCE, `${id}-real-desktop.webp`), desk, 0.6, 500_000);
}

/* ---- The unit plot --------------------------------------------------- */

const ROUND7 = JSON.parse(await readFile(path.join(ROOT, 'round7.json'), 'utf8'));
const UNITS = JSON.parse(await readFile(path.join(ROOT, 'content', 'real-units.json'), 'utf8')).units.map(([key, state, title, opened, merged, links = []]) => ({ key, state, title: title.replace(/ \u2014 /g, ', '), days: [`opened ${opened}`, ...(merged ? [`merged ${merged}`] : [])], links, linked: new Set(links) }));
for (const u of UNITS) for (const key of u.links) UNITS.find((v) => v.key === key).linked.add(u.key);
const linkWords = (n) => `${n || 'No'} linked issue${n > 1 ? 's' : ''}`;
const UNIT_PLOT = '.chart[data-type="units"]';
/** B, C and D of round seven. The marks are the table of the brief: the form, and
    the role of the hue. */
const UNIT_STATES = Object.fromEntries([['B', 'grid'], ['C', 'ink'], ['D', 'dense']].map(([letter, id]) => {
  const { 'data-motion': level, ...attrs } = { ...ROUND7.variants.find((v) => v.id === id).attrs, ...ROUND7.pageAttrs['real-grid'] };
  return [letter, { page: 'real-grid', level, attrs, count: 6, dense: attrs['data-density'] === 'dense' }];
}));
const UNIT_MARKS = {
  B: { Shipped: ['full', '--focal'], Stopped: ['hollow', '--line'], 'In review': ['full', '--comparison'], Working: ['hollow', '--comparison'] },
  C: { Shipped: ['full', '--line'], Stopped: ['hollow', '--line'], 'In review': ['full', '--focal'], Working: ['hollow', '--focal'] },
};
UNIT_MARKS.D = UNIT_MARKS.B;

/** Runs before the page. It reads the squares from the paths as drawn, so no
    check trusts the arithmetic of the piece. */
function unitTools() {
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)], chart = () => document.querySelector('.chart[data-type="units"]');
  const names = () => Object.fromEntries($$('tbody tr', chart()).map((tr) => [tr.dataset.state, tr.cells[0].textContent.trim()]));
  /** Each square, column by column, in px of the window. */
  const squares = () => {
    const svg = chart().querySelector('.chart-svg').getBoundingClientRect(), name = names();
    return $$('.chart-marks .unit', chart()).flatMap((p) => [...p.getAttribute('d').matchAll(/M(-?[\d.]+) (-?[\d.]+)h([\d.]+)v([\d.]+)h-([\d.]+)z/g)].map((m) => {
      const [x, y, w, h] = m.slice(1).map(Number);
      return { state: name[p.dataset.state], x: svg.left + x - 0.5, y: svg.top + y - 0.5, w: w + 1, h: h + 1 };
    })).sort((a, b) => a.x - b.x || a.y - b.y);
  };
  const text = (el) => el?.textContent.trim() ?? null;
  const answer = () => {
    const box = chart().querySelector('.unit-answer'), ring = chart().querySelector('.unit-now')?.getBoundingClientRect(), link = box.querySelector('a');
    return {
      open: !!link, hint: link ? '' : text(box), state: text(box.querySelector('.unit-mark b')), mark: box.querySelector('.unit-mark')?.dataset.state, key: text(box.querySelector('code')), title: text(box.querySelector('.unit-title')),
      days: (box.querySelector('.unit-title + p')?.textContent ?? '').split('\n').filter(Boolean), link: link && [text(link), link.href, link.getBoundingClientRect().height],
      ring: ring && [ring.left + ring.width / 2, ring.top + ring.height / 2, ring.width], page: document.documentElement.scrollHeight, box: box.getBoundingClientRect().height,
      voice: $$('body > [aria-live]').map(text).join(''),
    };
  };
  const show = () => chart().querySelector('.chart-plot').scrollIntoView({ block: 'center', behavior: 'instant' });
  /** The part in view of a grid that scrolls, and the row under it. */
  const flow = () => {
    const view = chart().querySelector('.unit-view'), rect = (el) => { const r = el.getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom]; };
    if (!view) return null;
    const row = chart().querySelector('.unit-row'), [older, newer] = $$('button', row);
    return { view: rect(view), at: view.scrollLeft, most: view.scrollWidth - view.clientWidth, y: scrollY, keys: $$('span', row).map(text), names: [text(older), text(newer)], off: [older.disabled, newer.disabled], buttons: [rect(older), rect(newer)], row: rect(row) };
  };
  /** The links of the list, read in both directions: the places of the items. */
  const links = () => {
    const lis = $$('li', document.getElementById(chart().querySelector('table').dataset.list)), keys = lis.map((li) => li.querySelector('a').textContent), out = lis.map(() => new Set());
    lis.forEach((li, i) => (li.dataset.links ?? '').split(' ').forEach((key) => { const j = keys.indexOf(key); if (j >= 0 && j !== i) { out[i].add(j); out[j].add(i); } }));
    return out.map((set) => [...set].sort((a, b) => a - b));
  };
  /** The thread as drawn. A ring, a line end and a square count as the item under their middle. */
  const thread = () => {
    const svg = chart().querySelector('.chart-svg').getBoundingClientRect(), front = chart().querySelector('.chart-front'), marks = chart().querySelector('.chart-marks'), all = squares(), css = (el) => getComputedStyle(el), num = (v) => +(+v).toFixed(3);
    const at = (x, y) => all.findIndex((s) => Math.abs(s.x + s.w / 2 - svg.left - x) < 1.1 && Math.abs(s.y + s.h / 2 - svg.top - y) < 1.1);
    const boxes = (sel) => $$(sel, front).flatMap((p) => [...p.getAttribute('d').matchAll(/M(-?[\d.]+) (-?[\d.]+)h([\d.]+)v([\d.]+)h-([\d.]+)z/g)].map((m) => { const [x, y, w, h] = m.slice(1).map(Number); return { i: at(x + w / 2, y + h / 2), w }; }));
    const lines = $$('.unit-line', front), row = chart().querySelector('.unit-links'), clear = chart().querySelector('.unit-clear'), answer = chart().querySelector('.unit-answer').getBoundingClientRect(), rect = (el) => { const r = el.getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom].map(num); };
    return {
      now: boxes('.unit-now')[0]?.i ?? -1, rings: boxes('.unit-ring').map((b) => b.i), ringWide: boxes('.unit-ring')[0]?.w, top: boxes('.unit').map((b) => b.i),
      lines: lines.map((p) => { const [x0, y0, x1, y1] = p.getAttribute('d').match(/-?[\d.]+/g).map(Number); return [at(x0, y0), at(x1, y1)]; }), strokes: [...new Set($$('.unit-line, .unit-ring', front).map((p) => { const cs = css(p); return `${cs.strokeWidth} ${cs.opacity} ${cs.fill === 'none' ? 'open' : 'closed'}`; }))],
      order: [...front.children].map((el) => ({ 'unit-line': 0, 'unit-now': 1, 'unit-ring': 1 }[el.getAttribute('class')] ?? 2)), share: num(css(marks).opacity), front: Math.min(1, +css(front).opacity, ...[...front.children].map((el) => +css(el).opacity)),
      row: row && { text: row.textContent, buttons: $$('button', row).map((b) => ({ key: text(b), name: b.getAttribute('aria-label'), state: names()[b.dataset.state], rect: rect(b) })), self: [...row.children].findIndex((el) => el.matches('span')), rect: rect(row), over: row.scrollWidth - row.clientWidth, tall: row.scrollHeight - row.clientHeight },
      clear: clear && { name: clear.getAttribute('aria-label'), rect: rect(clear), words: clear.textContent }, answer: [answer.left, answer.top, answer.right, answer.bottom], head: text(chart().querySelector('.unit-answer .unit-mark')), bounds: rect(chart().querySelector('.chart-plot')),
      focus: chart().querySelector('.chart-plot').contains(document.activeElement),
    };
  };
  window.unit = { $$, chart, names, squares, answer, show, flow, links, thread };
  // No link opens here: the check has no network. It counts the press.
  window.opened = [];
  document.addEventListener('click', (e) => { const a = e.target.closest?.('a'); if (a) { e.preventDefault(); window.opened.push(a.href); } }, true);
}
const openUnits = (id, o) => openCharts(id, { ...o, prepare: `(${unitTools})();${o.more ?? ''}` });

/** The colours of some points of the plot, at two pixels for each px. */
const coloursAt = (png, points) => lab.evaluate(async (src, list) => {
  const img = new Image();
  img.src = `data:image/png;base64,${src}`;
  await img.decode();
  const ctx = Object.assign(document.createElement('canvas'), { width: img.width, height: img.height }).getContext('2d', { willReadFrequently: true });
  ctx.drawImage(img, 0, 0);
  return list.map(([x, y]) => [...ctx.getImageData(Math.round(x), Math.round(y), 1, 1).data].slice(0, 3));
}, png, points);

/** 9.1 to 9.3. Count and order, geometry, marks. */
async function unitsRead(id, o, bad) {
  const { tab, errors, phone } = await openUnits(id, { ...o, level: 'still' });
  await tab.evaluate(() => unit.show());
  await settle(tab);
  const got = await tab.evaluate(() => {
    const { $$, chart, squares } = unit, box = chart(), table = Object.fromEntries($$('tbody tr', box).map((tr) => [tr.cells[0].textContent.trim(), +tr.cells[1].textContent]));
    const rect = (el) => { const r = el.getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom]; };
    return {
      squares: squares(), table, plot: rect(box.querySelector('.chart-plot')), room: box.clientWidth,
      list: $$('li', document.getElementById(box.querySelector('table').dataset.list)).map((li) => [li.querySelector('a').textContent, unit.names()[li.dataset.state], li.querySelector('span')?.textContent ?? '']),
      key: $$('.unit-key button', box).map((b) => [b.querySelector('span').textContent, +b.querySelector('b').textContent]),
      ends: $$('.unit-end', box).map((e) => [e.textContent, ...rect(e)]), flow: unit.flow(), nodes: $$('.chart-svg *', box).length, wide: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    };
  });
  const { squares } = got, many = (list) => Object.fromEntries(Object.keys(FACTS.story.states).map((s) => [s, list.filter((x) => x === s).length])), same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

  // 1. Count and order.
  const drawn = many(squares.map((s) => s.state)), { states: facts } = FACTS.story;
  for (const [state, n] of Object.entries(facts)) if (drawn[state] !== n || got.table[state] !== n) bad('units-count', `${state}: ${drawn[state]} squares, ${got.table[state]} in the table, ${n} in the snapshot`);
  if (!same(got.key, Object.entries(facts))) bad('units-count', `the key says ${got.key.map((k) => k.join(' ')).join(', ')}`);
  if (squares.length !== UNITS.length || got.list.length !== UNITS.length) bad('units-count', `${squares.length} squares and ${got.list.length} lines for ${UNITS.length} issues`);
  const wrong = UNITS.findIndex((u, i) => squares[i]?.state !== u.state), line = UNITS.findIndex((u, i) => !same(got.list[i], [u.key, u.state, u.title]));
  if (wrong >= 0) bad('units-order', `square ${wrong + 1} is ${squares[wrong]?.state}, ${UNITS[wrong].key} is ${UNITS[wrong].state}`);
  if (line >= 0) bad('units-order', `line ${line + 1} is ${got.list[line]}, not ${UNITS[line].key}`);

  // 2. Geometry.
  const { x: x0, y: y0, w } = squares[0], rows = squares.filter((s) => s.x === x0).length, pitch = squares[1].y - y0, high = Math.max(...squares.map((s) => s.y + s.h)) - y0, long = Math.max(...squares.map((s) => s.x + s.w)) - x0;
  const off = squares.findIndex((s, i) => s.w !== w || s.h !== w || s.x !== x0 + Math.floor(i / rows) * pitch || s.y !== y0 + (i % rows) * pitch);
  if (off >= 0) bad('units-geometry', `square ${off + 1} is ${squares[off].w} by ${squares[off].h} px at ${squares[off].x}, ${squares[off].y}`);
  if (w !== pitch - 1 || x0 % 1) bad('units-geometry', `a square is ${w} px in a pitch of ${pitch}, and the grid starts at ${x0}`);
  const [left, right] = got.flow ? [got.flow.view[0], got.flow.view[2]] : [x0, x0 + long], most = o.dense || !phone ? 130 : 260;
  if (left < got.plot[0] || y0 < got.plot[1] || right > got.plot[2] || y0 + high > got.plot[3]) bad('units-geometry', 'a square is out of the plot');
  if (high > most || right - left > got.room || right - left < got.room * 0.94) bad('units-geometry', `the grid is ${right - left} by ${high} px in ${got.room}`);
  if (phone && ![7, 8].includes(pitch)) bad('units-geometry', `the pitch is ${pitch} px`);
  if (got.wide > 0) bad('units-geometry', `the page is ${got.wide} px too wide`);
  // The keys of the ends: under the grid, or between the two buttons.
  if (got.flow) { if (got.ends.length || got.flow.row[1] < y0 + high) bad('units-geometry', 'the row is not under the grid'); }
  else if (!same(got.ends.map((e) => e[0]), [UNITS[0].key, UNITS.at(-1).key]) || Math.abs(got.ends[0][1] - x0) > 1.5 || Math.abs(got.ends[1][3] - x0 - long) > 1.5 || got.ends.some((e) => e[2] < y0 + high - 1)) bad('units-geometry', `the ends say ${got.ends.map((e) => e[0])}`);
  if (got.nodes > 24) bad('units-geometry', `${got.nodes} nodes`);

  // 3. Marks: as styled, and as drawn at two pixels for each px.
  const want = UNIT_MARKS[o.state];
  const marks = await tab.evaluate((roles) => {
    const { rgba, ratio, ground } = window.charts, { chart, $$, names } = unit, plot = chart().querySelector('.chart-plot'), paper = ground(plot);
    const probe = document.createElement('i');
    plot.append(probe);
    const hue = (role) => { probe.style.color = `var(${role})`; return rgba(getComputedStyle(probe).color).slice(0, 3); };
    const out = Object.fromEntries($$('.chart-marks .unit', chart()).map((p) => {
      const name = names()[p.dataset.state], cs = getComputedStyle(p), key = getComputedStyle($$('.unit-key button', chart()).find((b) => b.dataset.state === p.dataset.state), '::before');
      return [name, { form: cs.fill === 'none' ? 'hollow' : 'full', fill: cs.fill === 'none' ? null : rgba(cs.fill).slice(0, 3), edge: rgba(cs.stroke).slice(0, 3), want: hue(roles[name][1]), faint: +cs.opacity < 1, contrast: ratio(cs.stroke, paper), keyForm: rgba(key.backgroundColor)[3] ? 'full' : 'hollow', keyEdge: rgba(key.borderTopColor).slice(0, 3) }];
    }));
    probe.remove();
    return { out, paper: rgba(paper).slice(0, 3) };
  }, want);
  await tab.setViewport({ ...CHART_SIZES[o.size], deviceScaleFactor: 2 });
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const spots = await tab.evaluate(() => { const all = unit.squares(), [left, , right] = unit.flow()?.view ?? [0, 0, innerWidth]; return Object.keys(unit.names()).map((s) => all.find((q) => q.state === unit.names()[s] && q.x > left + 1 && q.x + q.w < right - 1)); });
  const seen = await coloursAt(await tab.screenshot({ type: 'png', encoding: 'base64' }), spots.flatMap((s) => [[(s.x + s.w / 2) * 2, (s.y + s.h / 2) * 2], [s.x * 2, s.y * 2 + 5], [s.x * 2 + 1, s.y * 2 + 5], [s.x * 2 + 2, s.y * 2 + 5], [(s.x + s.w) * 2, s.y * 2 + 5]]));
  const near = (a, b) => a.every((v, i) => Math.abs(v - b[i]) < 5);
  spots.forEach((s, k) => {
    const m = marks.out[s.state], [form, role] = want[s.state], [mid, e1, e2, inside, gap] = seen.slice(k * 5, k * 5 + 5), core = form === 'full' ? m.want : marks.paper;
    if (m.form !== form || m.keyForm !== form) bad('units-marks', `${s.state} is ${m.form}, and ${m.keyForm} in the key, not ${form}`);
    if (!near(m.edge, m.want) || !near(m.keyEdge, m.want) || (m.fill && !near(m.fill, m.want))) bad('units-marks', `${s.state} has ${m.edge}, not ${role}, ${m.want}`);
    if (m.contrast < 2.995 || m.faint) bad('units-marks', `${s.state} has ${m.contrast.toFixed(2)}:1`);
    if (![e1, e2].every((p) => near(p, m.want)) || !near(mid, core) || !near(inside, core) || !near(gap, marks.paper)) bad('units-marks', `${s.state} is drawn with ${[e1, e2, inside, mid, gap].join(' / ')}`);
  });
  const pair = Object.entries(marks.out).map(([s, m]) => `${m.form} ${m.edge}`);
  if (new Set(pair).size !== 4) bad('units-marks', `two marks are the same: ${pair.join('; ')}`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return `pitch ${pitch}, ${Math.ceil(squares.length / rows)} by ${rows}, ${long} by ${high} px, ${got.nodes} nodes, contrast ${Object.entries(marks.out).map(([s, m]) => `${s} ${m.contrast.toFixed(2)}`).join(', ')}`;
}

/** The answer of issue i, in every part. */
function unitSame(got, i, squares, how, bad, check = 'units-touch') {
  const u = UNITS[i], s = squares[i], say = (detail) => bad(check, `${how}, ${u.key}: ${detail}`);
  if (got.key !== u.key || got.state !== u.state || got.title !== u.title) return say(`it says ${got.open ? `${got.state} ${got.key} "${got.title}"` : `"${got.hint}"`}`);
  if (got.days.join() !== u.days.join()) say(`the days are ${got.days}`);
  if (got.link[0] !== `Open ${u.key}` || got.link[1] !== `https://jomcgi.dev/factory/issues/${u.key}` || got.link[2] < 43.9) say(`the link is ${got.link}`);
  if (!got.ring || Math.abs(got.ring[0] - s.x - s.w / 2) > 1 || Math.abs(got.ring[1] - s.y - s.h / 2) > 1 || got.ring[2] <= s.w + 6) say(`the ring is at ${got.ring}`);
  if (got.voice !== [u.state, u.key, ...u.days, linkWords(u.linked.size), u.title].join(' · ').trim()) say(`the live region says "${got.voice}"`);
}

/** 9.4. Touch, at a phone size. */
async function unitsTouch(id, o, bad) {
  const { tab, errors } = await openUnits(id, { ...o, level: 'quiet' }), n = UNITS.length;
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const read = () => tab.evaluate(() => unit.answer()), squares = await tab.evaluate(() => unit.squares()), rows = squares.filter((s) => s.x === squares[0].x).length;
  const mid = (i) => [squares[i].x + squares[i].w / 2, squares[i].y + squares[i].h / 2], rest = await read(), heights = new Set([`${rest.page} ${rest.box}`]);
  if (rest.open || !OWN_WORDS.has(plainText(rest.hint)) || /\d/.test(rest.hint)) bad('units-touch', `before a touch it says "${rest.hint}"`);
  const long = UNITS.map((u, i) => i).sort((a, b) => UNITS[a].title.length - UNITS[b].title.length), lastColumn = Math.floor((n - 1) / rows) * rows;
  const picks = [...new Set([0, n - 1, lastColumn, Math.min(n - 1, lastColumn + 1), long[0], long.find((i) => UNITS[i].title), long.at(-1), ...Array.from({ length: 42 }, (_, k) => Math.round((k * 31.7 * rows) / 32 + k * 0.9) % n)])];
  for (const i of picks) {
    await tab.touchscreen.tap(...mid(i));
    const got = await read();
    unitSame(got, i, squares, 'a tap', bad);
    heights.add(`${got.page} ${got.box}`);
  }
  if (heights.size !== 1) bad('units-height', `the page and the answer have ${[...heights].join(', ')} px`);

  // A finger beside the short last column, or beside the grid, gets the nearest square.
  const end = squares.at(-1), gap = (s, x, y) => Math.hypot(Math.max(s.x - x, 0, x - s.x - s.w), Math.max(s.y - y, 0, y - s.y - s.h)), foot = squares[rows - 1];
  if (end.y < foot.y) for (const [x, y] of [[end.x + 3, end.y + end.h + 5], [end.x + 5, foot.y + 3], [end.x + 1, (end.y + foot.y) / 2], [end.x + end.w + 5, end.y + 3], [squares[0].x + 40, foot.y + foot.h + 5]]) {
    await tab.evaluate(() => unit.chart().leaveScrub());
    await tab.touchscreen.tap(x, y);
    const { key } = await read(), least = Math.min(...squares.map((s) => gap(s, x, y))), at = UNITS.findIndex((u) => u.key === key);
    if (at < 0 || gap(squares[at], x, y) > least + 1.5) bad('units-touch', `a tap beside the grid at ${Math.round(x)}, ${Math.round(y)} gives ${key}, ${at < 0 ? 'no square' : `${gap(squares[at], x, y).toFixed(1)} px away, not ${least.toFixed(1)}`}`);
  }

  // A sideways drag reads. The answer stays after the finger lifts.
  const row = 3, line = [0, 4, 9, 15, 22, 30, 38].map((c) => c * rows + row).filter((i) => i < n);
  await tab.touchscreen.touchStart(...mid(line[0]));
  for (const i of line.slice(1)) { await tab.touchscreen.touchMove(...mid(i)); await settle(tab); unitSame(await read(), i, squares, 'a drag', bad); }
  await tab.touchscreen.touchEnd();
  await sleep(2800);
  unitSame(await read(), line.at(-1), squares, 'three seconds after the drag', bad);
  // The link is a part of the answer: a tap on it follows it, and the answer stays.
  const link = await tab.$eval(`${UNIT_PLOT} .unit-answer a`, (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
  await tab.touchscreen.tap(...link);
  await settle(tab);
  if ((await tab.evaluate(() => window.opened.splice(0))).join() !== `https://jomcgi.dev/factory/issues/${UNITS[line.at(-1)].key}` || !(await read()).open) bad('units-touch', 'a tap on the link does not follow it');
  // A tap outside ends it.
  await tab.touchscreen.tap(200, await tab.$eval(`${UNIT_PLOT}`, (e) => e.closest('.figure').querySelector('.claim').getBoundingClientRect().top + 6));
  const gone = await read();
  if (gone.open || gone.ring || gone.voice || gone.hint !== rest.hint || gone.page !== rest.page) bad('units-touch', 'the answer stays after a tap outside');

  // A vertical drag belongs to the page.
  await calm(tab);
  const before = await tab.evaluate(() => scrollY), [x, y] = mid(20 * rows + 5), way = before > 200 ? 1 : -1;
  await tab.touchscreen.touchStart(x, y);
  for (let i = 1; i <= 12; i++) { await tab.touchscreen.touchMove(x + i / 3, y + way * i * 14); await sleep(16); }
  await tab.touchscreen.touchEnd();
  await sleep(120);
  const after = await tab.evaluate(() => scrollY);
  if (Math.abs(after - before) < 80) bad('units-touch', `a vertical drag scrolls the page by ${Math.round(after - before)} px`);
  if ((await read()).open) bad('units-touch', 'a vertical drag gives an answer');
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return `${picks.length} taps, the page is ${rest.page} px`;
}

/** 9.5. Keys. */
async function unitsKeys(id, o, bad) {
  const { tab, errors, phone } = await openUnits(id, { ...o, level: 'quiet' }), last = UNITS.length - 1;
  const stops = await tab.evaluate(() => unit.$$('.chart-plot, .chart-plot *', unit.chart()).filter((e) => e.tabIndex >= 0 && !e.disabled).length), flow = await tab.evaluate(() => !!unit.flow());
  // A grid that scrolls has one more: Older. Newer is off at the newest end.
  if (stops !== (flow ? 2 : 1)) bad('units-keys', `the plot is ${stops} Tab stops`);
  await tab.$eval(`${UNIT_PLOT} .unit-key button:last-of-type`, (e) => e.focus());
  await tab.keyboard.press('Tab');
  const on = await tab.evaluate(() => { const a = document.activeElement; return a === unit.chart().querySelector('.chart-plot') && getComputedStyle(a).outlineStyle !== 'none' && !!a.getAttribute('aria-label'); });
  if (!on) bad('units-keys', 'Tab does not go to the plot, or its focus does not show');
  await tab.evaluate(() => unit.show());
  await calm(tab);
  let squares = await tab.evaluate(() => unit.squares());
  const rows = squares.filter((s) => s.x === squares[0].x).length, foot = Math.floor(last / rows) * rows;
  let at = null;
  const press = async (key, to) => {
    await tab.keyboard.press(key);
    at = to;
    // A grid that scrolls keeps the square in view, with its ring. Its keys follow in the next frame.
    if (flow) await settle(tab);
    const now = await tab.evaluate(() => ({ squares: unit.squares(), flow: unit.flow(), answer: unit.answer() }));
    ({ squares } = now);
    unitSame(now.answer, to, squares, `the key ${key}`, bad, 'units-keys');
    if (!now.flow) return;
    const { x, w } = squares[to], { view: [left, , right], keys, off } = now.flow;
    if (x - 5 < left - 0.5 || x + w + 5 > right + 0.5) bad('units-keys', `the key ${key}, ${UNITS[to].key}: the square is at ${x} px, out of the view from ${left} to ${right}`);
    if (key === 'Home' && (keys[0] !== UNITS[0].key || !off[0])) bad('units-keys', `Home gives ${keys}`);
    if (key === 'End' && (keys[1] !== UNITS[last].key || !off[1])) bad('units-keys', `End gives ${keys}`);
  };
  await press('ArrowRight', 0);
  await press('ArrowRight', rows);
  await press('ArrowDown', rows + 1);
  await press('ArrowDown', rows + 2);
  await press('ArrowUp', rows + 1);
  await press('ArrowLeft', 1);
  await press('ArrowLeft', 1);
  await press('End', last);
  await press('ArrowRight', last);
  await press('ArrowDown', last);
  await press('ArrowLeft', last - rows);
  await press('ArrowRight', last);
  await press('ArrowUp', last - 1);
  // From under the short last column, Right goes to the last square.
  if (foot - 1 - rows >= 0 && last < foot + rows - 1) { for (let i = last - 1; i > foot - 1; i--) await tab.keyboard.press('ArrowUp'); await press('ArrowRight', last); }
  await press('Home', 0);
  await press('ArrowUp', 0);
  await tab.keyboard.press('Enter');
  if ((await tab.evaluate(() => window.opened.splice(0))).join() !== `https://jomcgi.dev/factory/issues/${UNITS[at].key}`) bad('units-keys', 'Enter does not follow the link');
  // Left and Right through the grid: the view follows at each edge.
  if (flow) {
    for (let i = 1; i <= Math.floor(last / rows); i++) await press('ArrowRight', Math.min(last, i * rows));
    for (let i = at - rows; i >= 0; i -= rows) await press('ArrowLeft', i);
    await press('Home', 0);
  }
  // Tab goes on to the link, and the answer stays. Newer comes first.
  if (flow) await tab.keyboard.press('Tab');
  await tab.keyboard.press('Tab');
  if (!await tab.evaluate(() => document.activeElement.matches('.unit-answer a') && unit.answer().open)) bad('units-keys', 'Tab does not go to the link of the answer');
  await tab.keyboard.down('Shift');
  for (let i = flow ? 2 : 1; i; i--) await tab.keyboard.press('Tab');
  await tab.keyboard.up('Shift');
  await tab.keyboard.press('Escape');
  if ((await tab.evaluate(() => unit.answer())).open) bad('units-keys', 'Escape leaves the answer');
  // Tab goes through the row, then to the control that releases. A key works on both.
  const chain = await tab.evaluate(() => unit.links()), some = chain.findIndex((l, i) => l.length > 2 && i % rows < 3 && i < 9 * rows);
  await press('Home', 0);
  for (let i = rows; i <= some; i += rows) await tab.keyboard.press('ArrowRight');
  for (let i = 0; i < some % rows; i++) await tab.keyboard.press('ArrowDown');
  await settle(tab);
  const names = await tab.evaluate(() => unit.$$('.unit-links button', unit.chart()).map((b) => b.getAttribute('aria-label'))), path = [];
  for (let i = 0; i < names.length + 3; i++) { await tab.keyboard.press('Tab'); path.push(await tab.evaluate(() => { const a = document.activeElement; return getComputedStyle(a).outlineStyle === 'none' ? 'no focus ring' : a.getAttribute('aria-label') ?? a.textContent.trim(); })); }
  const want = [`Open ${UNITS[some].key}`, ...names, 'Clear the selection'];
  if (names.length !== chain[some].length || path.slice(path.indexOf(want[0])).slice(0, want.length).join('; ') !== want.join('; ')) bad('units-keys', `Tab goes to ${path.join('; ')}, not ${want.join('; ')}`);
  await tab.$eval(`${UNIT_PLOT} .unit-links button`, (e) => e.focus());
  await tab.keyboard.press('Enter');
  await settle(tab);
  let next = await tab.evaluate(() => ({ key: unit.answer().key, focus: unit.thread().focus }));
  if (next.key !== UNITS[chain[some][0]].key || !next.focus) bad('units-keys', `Enter on the first button of the row gives ${next.key}${next.focus ? '' : ', and the focus is not on the plot'}`);
  await tab.$eval(`${UNIT_PLOT} .unit-clear`, (e) => e.focus());
  await tab.keyboard.press('Enter');
  await settle(tab);
  next = await tab.evaluate(() => ({ open: unit.answer().open, focus: unit.thread().focus }));
  if (next.open || !next.focus) bad('units-keys', `Enter on the control to release leaves ${next.open ? 'the answer' : 'the focus out of the plot'}`);
  await tab.evaluate(() => unit.show());
  await calm(tab);
  squares = await tab.evaluate(() => unit.squares());
  if (!phone) {
    // A mouse reads as it moves, and a click holds the answer for the way to its link.
    const i = 40 * rows + 6;
    await tab.mouse.click(squares[i].x + 4, squares[i].y + 4);
    unitSame(await tab.evaluate(() => unit.answer()), i, squares, 'the mouse', bad, 'units-keys');
    const [x, y] = await tab.$eval(`${UNIT_PLOT} .unit-answer a`, (e) => { const r = e.getBoundingClientRect(); return [r.left + 20, r.top + 20]; });
    await tab.mouse.move(squares[0].x - 40, squares[0].y);
    await tab.mouse.move(x, y);
    if ((await tab.evaluate(() => unit.answer())).key !== UNITS[i].key) bad('units-keys', 'the answer does not wait for the mouse');
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 9.6. The key. */
async function unitsKey(id, o, bad) {
  const { tab, errors, phone } = await openUnits(id, { ...o, level: 'quiet' });
  const read = () => tab.evaluate(() => ({
    pressed: unit.$$('.unit-key button', unit.chart()).map((b) => b.getAttribute('aria-pressed')).join(' '), high: unit.$$('.unit-key button', unit.chart()).map((b) => b.getBoundingClientRect().height),
    squares: Object.fromEntries(unit.$$('.chart-marks .unit', unit.chart()).map((p) => [unit.names()[p.dataset.state], +getComputedStyle(p).opacity])), page: document.documentElement.scrollHeight,
  }));
  const names = await tab.evaluate(() => unit.$$('.unit-key button span', unit.chart()).map((e) => e.textContent)), start = await read();
  await tab.evaluate(() => unit.show());
  await calm(tab);
  if (start.high.some((h) => h < 43.9)) bad('units-key', `the entries are ${start.high.map(Math.round).join(', ')} px high`);
  const press = async (k) => { const at = await tab.evaluate((i) => { const r = unit.$$('.unit-key button', unit.chart())[i].getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; }, k); await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at)); };
  const judge = async (k, how) => {
    const got = await read(), all = k < 0;
    if (got.pressed !== names.map((_, i) => String(i === k)).join(' ')) bad('units-key', `${how}: aria-pressed is ${got.pressed}`);
    names.forEach((name, i) => { const v = got.squares[name]; if (all || i === k ? v !== 1 : v > 0.3) bad('units-key', `${how}: ${name} has the opacity ${v}`); });
    if (got.page !== start.page) bad('units-key', `${how}: the page is ${got.page} px, not ${start.page}`);
  };
  await judge(-1, 'at rest');
  for (const [k, name] of names.entries()) { await press(k); await judge(k, `a press on ${name}`); await calm(tab); await press(k); await judge(-1, `a second press on ${name}`); await calm(tab); }
  // From one entry to the next.
  await press(0);
  await press(2);
  await judge(2, `a press on ${names[2]} after ${names[0]}`);
  // A grid that scrolls has faded the columns out of view too.
  if (await tab.evaluate(() => !!unit.flow())) for (const end of [0, 1e6]) {
    const all = await tab.evaluate((left) => { document.querySelector('.unit-view').scrollTo({ left, behavior: 'instant' }); return new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => { const [from, , to] = unit.flow().view; r(unit.squares().filter((s) => s.x > from && s.x + s.w < to)); }))); }, end);
    await calm(tab);
    const seen = await coloursAt(await view(tab), all.map((s) => [s.x, s.y + s.h / 2])), tone = (list) => new Set(list.map((p) => p.join())), kept = tone(seen.filter((_, i) => all[i].state === names[2])), faded = tone(seen.filter((_, i) => all[i].state !== names[2]));
    if (faded.size > 3 || [...faded].some((p) => kept.has(p) || (o.theme === 'dark' ? Math.max(...p.split(',')) > 90 : Math.min(...p.split(',')) < 190))) bad('units-key', `at ${end ? 'the newest' : 'the oldest'} end the other squares have ${[...faded].join(' / ')}`);
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 9.7. Motion: one draw, and a drag with no long task. */
const figureOf = async (tab) => {
  await tab.evaluate(async () => { await Motion.done; scrollTo({ top: document.querySelector('.chart[data-type="units"]').getBoundingClientRect().top + scrollY - 60, behavior: 'instant' }); });
  await calm(tab);
  return view(tab);
};
async function unitsMotion(id, o, bad) {
  const still = await openUnits(id, { ...o, level: 'still' }), picture = await figureOf(still.tab);
  await still.tab.close();
  const { tab, errors } = await openUnits(id, { ...o, more: `(${listMoves})();` });
  await tab.evaluate(scrollThrough);
  await tab.evaluate(scrollThrough);
  const moves = await tab.evaluate(() => { const n = [...document.querySelectorAll('.figure')].indexOf(document.querySelector('.chart[data-type="units"]').closest('.figure')); return window.drawn.filter((m) => m.n === n); });
  const clock = await tab.evaluate(async () => {
    const box = unit.chart(), start = performance.now();
    Motion.replay();
    let first = 0;
    // The time from the first px of the clip to its end.
    for (;;) { await new Promise((r) => requestAnimationFrame(r)); const on = (box.querySelector('.unit-view') ?? box.querySelector('.chart-marks')).getAnimations().some((a) => a.currentTime >= a.effect.getTiming().delay); if (on && !first) first = performance.now(); if ((first && !on) || performance.now() - start > 5000) return first ? performance.now() - first : -1; }
  });
  if (o.level === 'plotted' && (moves.length !== 1 || clock < 600 || clock > 900)) bad('units-motion', `${moves.length} draws, the last takes ${Math.round(clock)} ms`);
  if (o.level !== 'plotted' && (moves.length || clock >= 0)) bad('units-motion', `${moves.length} draws at ${o.level}`);
  // The replay also holds the charts below: they draw as the reader gets there.
  await tab.evaluate(scrollThrough);
  const diff = await pixels(await figureOf(tab), picture);
  if (diff.count) bad('units-motion', `${diff.count} pixels differ from Still`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return `${moves.length} draws, ${Math.round(clock)} ms, ${diff.count} pixels from Still`;
}
/** A mouse crosses the squares in view, then holds one with links. The tools of
    this file read the whole list, so their own time does not count. */
async function crossing(tab) {
  await tab.evaluate(() => unit.chart().leaveScrub());
  const [spot, end] = await tab.evaluate(() => {
    const [left, , right] = unit.flow()?.view ?? [0, 0, innerWidth], { items } = unit.chart().units, all = unit.squares().map((s, i) => ({ ...s, n: items[i].li.dataset.links?.split(' ').length ?? 0 })).filter((s) => s.x > left + 6 && s.x + s.w < right - 6), at = (s) => [s.x + s.w / 2, s.y + s.h / 2];
    return [at(all.toSorted((a, b) => b.n - a.n)[0]), [...at(all[0]), ...at(all.at(-1))]];
  }), [x0, y0, x1, y1] = end;
  await sleep(300);
  await tab.evaluate(() => { window.long = [0]; });
  for (let i = 0; i <= 60; i++) { await tab.mouse.move(x0 + ((x1 - x0) * i) / 60, (y0 + y1) / 2 + 40 * Math.sin(i / 4)); await sleep(12); }
  await tab.mouse.click(...spot);
  await sleep(500);
  return tab.evaluate(() => ({ long: Math.max(...window.long), held: !!document.querySelector('.unit-clear') && document.querySelectorAll('.unit-line').length > 0 }));
}
async function unitsSpeed(id, o, bad) {
  // Another job on the machine can hold one run, so the best of three counts.
  const worst = [];
  for (let run = 0; run < 3 && !worst.some((ms) => ms <= 50); run++) {
    const { tab } = await openUnits(id, { ...o, more: 'window.long = [0]; new PerformanceObserver((l) => window.long.push(...l.getEntries().map((e) => e.duration))).observe({ type: "longtask" });' });
    await tab.evaluate(scrollThrough);
    await tab.evaluate(() => unit.show());
    await calm(tab);
    const squares = await tab.evaluate(() => unit.squares()), cdp = await tab.createCDPSession();
    await cdp.send('Emulation.setCPUThrottlingRate', { rate: 4 });
    await sleep(400);
    await tab.evaluate(() => { window.long = [0]; });
    const [a, z] = [squares[0], squares.at(-1)];
    await tab.touchscreen.touchStart(a.x + 3, a.y + 20);
    for (let i = 1; i <= 60; i++) { await tab.touchscreen.touchMove(a.x + 3 + ((z.x - a.x) * i) / 60, a.y + 20 + 40 * (1 - Math.cos(i / 4))); await sleep(12); }
    await tab.touchscreen.touchEnd();
    await sleep(300);
    const slide = await tab.evaluate(() => Math.max(...window.long)), { long, held } = await crossing(tab);
    worst.push(Math.max(slide, long));
    if (!await tab.evaluate(() => unit.answer().open) || !held) bad('units-speed', 'the drag or the hold gives no answer');
    await tab.close();
  }
  if (Math.min(...worst) > 50) bad('units-speed', `a task of ${worst.map(Math.round).join(', ')} ms during a drag`);
  return `the longest task over 50 ms: ${Math.min(...worst) || 'none'}`;
}

/* 11. Hold, and the thread. Each check reads the links from the list of the page. */

const sameList = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const sorted = (list) => [...list].sort((a, b) => a - b);
/** The middle of square i in the window. A grid that scrolls first brings it to
    the middle of its view. */
const placeOf = async (tab, i) => {
  await tab.evaluate((k) => { const { view, at } = unit.flow() ?? {}; if (view) { const s = unit.squares()[k]; document.querySelector('.unit-view').scrollTo({ left: Math.round(at + s.x - (view[0] + view[2]) / 2), behavior: 'instant' }); } }, i);
  // A press within 80 ms of a scroll stops the scroll and holds nothing.
  await settle(tab);
  await sleep(100);
  return tab.evaluate((k) => { const s = unit.squares()[k]; return [s.x + s.w / 2, s.y + s.h / 2]; }, i);
};
/** The plot as it stands: the answer, the thread, the squares. */
const plotOf = (tab) => tab.evaluate(() => ({ answer: unit.answer(), thread: unit.thread(), squares: unit.squares() }));
/** A place on the claim, out of the chart. */
const outside = (tab) => tab.$eval(UNIT_PLOT, (e) => { const r = e.closest('.figure').querySelector('.claim').getBoundingClientRect(); return [r.left + 60, r.top + 6]; });
const crossOf = (thread) => { const [l, t, r, b] = thread.clear.rect; return [(l + r) / 2, (t + b) / 2]; };
/** Squares in view with links in view, far from each other. */
const someHeld = (tab) => tab.evaluate(() => {
  const [left, , right] = unit.flow()?.view ?? [0, 0, innerWidth], all = unit.squares(), links = unit.links(), seen = (i) => all[i].x > left + 6 && all[i].x + all[i].w < right - 6;
  const rich = links.flatMap((l, i) => (seen(i) && l.filter(seen).length > 1 ? [i] : [])), plain = all.flatMap((_, i) => (seen(i) ? [i] : []));
  return { held: rich[0], other: rich.at(-1), five: [0.05, 0.3, 0.5, 0.7, 0.95].map((p) => plain[Math.round(p * (plain.length - 1))]) };
});
/** At rest: the hint, and no part of a thread. */
function restSame({ answer, thread }, how, bad, check) {
  if (answer.open || answer.ring || answer.voice || !OWN_WORDS.has(plainText(answer.hint)) || thread.lines.length || thread.rings.length || thread.top.length || thread.clear || thread.row || thread.share !== 1) bad(check, `${how}: it is not at rest, and says "${answer.hint || answer.key}"`);
}
/** The thread of item i, as the list links it. */
function threadSame({ thread: t }, i, links, held, how, bad) {
  const say = (check, detail) => bad(check, `${how}, ${UNITS[i]?.key ?? i}: ${detail}`), want = links[i], near = want.length > 12 ? sorted([...want].sort((a, b) => Math.abs(a - i) - Math.abs(b - i)).slice(0, 12)) : want;
  if (t.now !== i || !sameList(sorted(t.rings), sorted(held ? [i, ...near] : near))) say('units-links', `the rings are on ${sorted(t.rings)}, and the list links ${near}`);
  if (!sameList(sorted(t.lines.map((l) => l[1])), near) || t.lines.some((l) => l[0] !== i)) say('units-lines', `the lines go from ${[...new Set(t.lines.map((l) => l[0]))]} to ${sorted(t.lines.map((l) => l[1]))}, not from ${i} to ${near}`);
  // A closed ring covers the end of its line, and the squares are over all.
  if (!sameList(t.order, sorted(t.order)) || t.strokes.some((s) => s !== '1px 1 closed')) say('units-lines', `a line goes over a ring or a square: ${t.order.join('')}, ${t.strokes}`);
  if (!sameList(sorted(t.top), sorted([i, ...near])) || t.front !== 1) say('units-focus', `at full strength are ${sorted(t.top)}, not ${sorted([i, ...near])}`);
  if (held && near.length ? t.share < 0.25 || t.share > 0.4 : t.share !== 1) say('units-focus', `the other squares show at ${t.share}`);
  if (!!t.clear !== held) say('units-hold', `it has ${t.clear ? 'a' : 'no'} control to release`);
  if (t.clear) {
    const { rect: [l, top, r, b], name, words } = t.clear;
    if (r - l < 43.9 || b - top < 43.9 || t.answer[2] - r > 24 || r > t.answer[2] + 0.5 || top < t.answer[1] - 0.5 || top > t.answer[1] + 12 || name !== 'Clear the selection' || words) say('units-release', `the control is ${Math.round(r - l)} by ${Math.round(b - top)} px at ${l}, ${top}, with the name "${name}"`);
  }
  if ((t.head.match(/12 of \d+ linked/)?.[0] ?? '') !== (want.length > 12 ? `12 of ${want.length} linked` : '')) say('units-bound', `the answer says "${t.head}"`);
  if (!t.row) return say('units-row', 'there is no row');
  if (!near.length) { if (t.row.text !== 'No linked issue.' || t.row.buttons.length) say('units-row', `the row says "${t.row.text}"`); return; }
  if (!sameList(t.row.buttons.map((b) => b.key), near.map((k) => UNITS[k].key)) || t.row.buttons.some((b, k) => b.state !== UNITS[near[k]].state || b.name !== `${b.key}, ${b.state}`)) say('units-row', `the buttons are ${t.row.buttons.map((b) => b.name).join('; ')}`);
  if (t.row.self !== near.filter((k) => k < i).length) say('units-row', `the mark of the item itself is at place ${t.row.self}`);
  if (t.row.buttons.some((b) => b.rect[3] - b.rect[1] < 43.9 || b.rect[2] - b.rect[0] < 43.9)) say('units-row', 'a button is under 44 px');
  if (new Set(t.row.buttons.map((b) => b.rect[1])).size !== 1 || t.row.tall > 0) say('units-row', `the row has ${new Set(t.row.buttons.map((b) => b.rect[1])).size} lines`);
}

/** 11.1. A mouse: peek, hold and release. */
async function unitsMouse(id, o, bad) {
  const { tab, errors } = await openUnits(id, { ...o, level: 'quiet' }), say = (detail) => bad('units-hold', detail);
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const links = await tab.evaluate(() => unit.links()), { held, other, five } = await someHeld(tab);
  const spot = (i) => tab.evaluate((k) => { const s = unit.squares()[k]; return [s.x + s.w / 2, s.y + s.h / 2]; }, i);
  const at = async (i, isHeld, how, square = i) => { const got = await plotOf(tab); unitSame(got.answer, square, got.squares, how, bad, 'units-hold'); threadSame(got, square, links, isHeld, how, bad); return got; };
  const click = async (i) => { await tab.mouse.click(...await spot(i)); await calm(tab); };
  for (const i of five) { await tab.mouse.move(...await spot(i)); await at(i, false, 'a peek'); }
  const y = await tab.evaluate(() => scrollY);
  await sleep(600);
  if (await tab.evaluate(() => scrollY) !== y) say('a peek moves the page');
  await tab.mouse.move(...await outside(tab));
  await settle(tab);
  restSame(await plotOf(tab), 'the mouse goes out of the plot', bad, 'units-hold');

  await click(held);
  const first = await at(held, true, 'a click');
  for (const i of five.filter((k) => k !== held)) { await tab.mouse.move(...await spot(i)); await settle(tab); await at(held, true, `the mouse over ${UNITS[i].key} in a hold`, held); }
  const link = await tab.$eval(`${UNIT_PLOT} .unit-answer a.btn`, (e) => { const r = e.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; });
  await tab.mouse.move(...link, { steps: 8 });
  await at(held, true, 'the mouse on the link', held);
  await tab.mouse.click(...link);
  if ((await tab.evaluate(() => window.opened.splice(0))).join() !== `https://jomcgi.dev/factory/issues/${UNITS[held].key}`) say('a click on the link does not go to the held item');
  await at(held, true, 'after a click on the link', held);
  if (first.answer.page !== (await plotOf(tab)).answer.page) bad('units-height', 'the page changes its height in a hold');

  // Four ways to release, and a hold that moves.
  const release = async (how, act, focus) => { await act(); await calm(tab); const got = await plotOf(tab); restSame(got, how, bad, 'units-release'); if (focus && !got.thread.focus) bad('units-release', `${how}: the focus is not on the plot`); };
  await release('a click on the held square', () => click(held));
  await click(held);
  await release('Escape', () => tab.keyboard.press('Escape'), true);
  await click(held);
  await release('a click outside the figure', async () => tab.mouse.click(...await outside(tab)));
  await click(held);
  await release('the control', async () => tab.mouse.click(...crossOf((await plotOf(tab)).thread)), true);
  await click(held);
  await click(other);
  await at(other, true, 'a click on another square');
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 11.2. A finger: the same, and a slide in the form that fits. */
async function unitsTap(id, o, bad) {
  const { tab, errors } = await openUnits(id, { ...o, level: 'quiet' });
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const links = await tab.evaluate(() => unit.links()), { held, other } = await someHeld(tab);
  const tap = async (i) => { const s = (await plotOf(tab)).squares[i]; await tab.touchscreen.tap(s.x + s.w / 2, s.y + s.h / 2); await sleep(450); await calm(tab); };
  const at = async (i, isHeld, how) => { const got = await plotOf(tab); unitSame(got.answer, i, got.squares, how, bad, 'units-hold'); threadSame(got, i, links, isHeld, how, bad); return got; };
  const gone = async (how) => restSame(await plotOf(tab), how, bad, 'units-release');
  await tap(held);
  await at(held, true, 'a tap');
  await tap(held);
  await gone('a tap on the held square');
  await tap(held);
  await tap(other);
  await at(other, true, 'a tap on another square');
  await tab.touchscreen.tap(...await outside(tab));
  await calm(tab);
  await gone('a tap outside');
  await tap(held);
  await tab.touchscreen.tap(...crossOf((await plotOf(tab)).thread));
  await calm(tab);
  await gone('a tap on the control');
  if (!(await plotOf(tab)).thread.focus) bad('units-release', 'after a tap on the control the focus is not on the plot');
  if (!o.dense) {
    const { squares } = await plotOf(tab), mid = (i) => [squares[i].x + 3, squares[i].y + 3], rows = squares.filter((s) => s.x === squares[0].x).length, way = [1, 7, 15, 24, 33].map((c) => c * rows + 4);
    await tab.touchscreen.touchStart(...mid(way[0]));
    for (const i of way.slice(1)) { await tab.touchscreen.touchMove(...mid(i)); await settle(tab); await at(i, false, 'a slide'); }
    await tab.touchscreen.touchEnd();
    await sleep(200);
    await calm(tab);
    await at(way.at(-1), true, 'the end of a slide');
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
}

/** 11.3 to 11.6 and 11.10. Twelve items or more: links, lines, focus, row and contrast. */
async function unitsThread(id, o, bad) {
  const { tab, errors, phone } = await openUnits(id, { ...o, level: 'still' });
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const start = await plotOf(tab), { squares } = start, links = await tab.evaluate(() => unit.links()), written = await tab.evaluate(() => unit.$$('#issues li').map((li) => li.dataset.links ?? ''));
  const wrong = UNITS.findIndex((u, i) => written[i] !== u.links.join(' ') || links[i].length !== u.linked.size);
  if (wrong >= 0) bad('units-links', `the line of ${UNITS[wrong].key} links "${written[wrong]}", not "${UNITS[wrong].links.join(' ')}"`);
  const last = UNITS.length - 1, rows = squares.filter((s) => s.x === squares[0].x).length, foot = Math.floor(last / rows) * rows, counts = links.map((l) => l.length), most = Math.max(...counts), older = (i) => links[i].filter((k) => k < i).length;
  const mixed = counts.map((n, i) => i).filter((i) => older(i) > 2 && counts[i] - older(i) > 2);
  const picks = [...new Set([0, last, foot, rows - 1, counts.indexOf(0), counts.indexOf(1), counts.indexOf(most), counts.lastIndexOf(most), mixed[0], mixed.at(-1), counts.lastIndexOf(3), UNITS.findIndex((u, i) => !u.title && counts[i]), UNITS.findIndex((u, i) => !u.title && !counts[i]), links.findIndex((l, i) => l.includes(i + 1)), counts.findIndex((n, i) => n && i < rows), counts.findLastIndex((n, i) => n && i > last - 3 * rows), links.findIndex((l) => l.length === 1 && l[0] === 0)])].filter((i) => i >= 0);
  const kinds = [picks.length >= 12, picks.some((i) => !counts[i]), picks.some((i) => counts[i] === 1), picks.some((i) => i < rows && counts[i]), picks.some((i) => !UNITS[i].title)];
  if (kinds.includes(false)) bad('units-links', `the sample lacks a kind: ${kinds}`);

  const heights = new Set([`${start.answer.page} ${start.answer.box}`]), rest = await view(tab), away = await outside(tab), left = await tab.evaluate(() => unit.flow()?.at);
  const press = async (i) => { const spot = await placeOf(tab, i); await (phone ? tab.touchscreen.tap(...spot) : tab.mouse.click(...spot)); await settle(tab); return spot; };
  let over = 0, tested = 0;
  for (const i of picks) {
    await tab.mouse.move(...await placeOf(tab, i));
    await settle(tab);
    const peek = await plotOf(tab);
    unitSame(peek.answer, i, peek.squares, 'a peek', bad, 'units-links');
    threadSame(peek, i, links, false, 'a peek', bad);
    await tab.mouse.move(...away);
    await settle(tab);
    const spot = await press(i), hold = await plotOf(tab), { thread: t } = hold;
    unitSame(hold.answer, i, hold.squares, 'a hold', bad, 'units-links');
    threadSame(hold, i, links, true, 'a hold', bad);
    for (const a of [peek.answer, hold.answer]) heights.add(`${a.page} ${a.box}`);
    if (t.row) over = Math.max(over, t.row.over);
    // The picture: the linked squares have their colour, and the others a share of it.
    if (counts[i] > 2) {
      tested++;
      const [from, , to] = (await tab.evaluate(() => unit.flow()?.view)) ?? [0, 0, 1e4], hues = await tab.evaluate(() => { const { rgba, ground } = window.charts, own = Object.fromEntries(unit.$$('.chart-marks .unit', unit.chart()).map((p) => [unit.names()[p.dataset.state], rgba(getComputedStyle(p).stroke).slice(0, 3)])); return { own, paper: rgba(ground(unit.chart().querySelector('.chart-plot'))).slice(0, 3), ink: rgba(getComputedStyle(unit.chart().querySelector('.unit-ring')).stroke).slice(0, 3) }; });
      const seen = hold.squares.map((s, k) => ({ ...s, k })).filter((s) => s.x > from + 1 && s.x + s.w < to - 1), got = await coloursAt(await view(tab), seen.map((s) => [s.x, s.y + 2])), near = (a, b, by) => a.every((v, c) => Math.abs(v - b[c]) < by), full = new Set([i, ...links[i]]);
      const pale = (state) => hues.own[state].map((v, c) => v * t.share + hues.paper[c] * (1 - t.share));
      const weak = seen.filter((s, n) => full.has(s.k) && !near(got[n], hues.own[s.state], 6)), strong = seen.filter((s, n) => !full.has(s.k) && near(got[n], hues.own[s.state], 6)), faded = seen.filter((s, n) => !full.has(s.k) && near(got[n], pale(s.state), 6)).length;
      if (weak.length || strong.length || faded < (seen.length - full.size) * 0.85) bad('units-focus', `a hold, ${UNITS[i].key}: ${weak.length} linked squares are weak, ${strong.length} others are at full strength, and ${faded} of ${seen.length} have the faded share`);
      const least = await tab.evaluate((tones) => tones.map((c) => window.charts.ratio(`rgb(${tones[0]})`, `rgb(${c})`)), [hues.ink, hues.paper, ...Object.keys(hues.own).map(pale)]);
      if (Math.min(...least.slice(1)) < 3) bad('units-contrast', `the ink has ${least.slice(1).map((v) => v.toFixed(2)).join(', ')} against the ground and the faded squares`);
      // A filter leaves the thread at full strength.
      if (tested === 1) {
        const other = await tab.evaluate((state) => { const b = unit.$$('.unit-key button', unit.chart()).find((e) => unit.names()[e.dataset.state] !== state); b.click(); return unit.names()[b.dataset.state]; }, UNITS[links[i][0]].state);
        threadSame(await plotOf(tab), i, links, true, `a hold with the filter ${other}`, bad);
        await tab.evaluate((state) => unit.$$('.unit-key button', unit.chart()).find((e) => unit.names()[e.dataset.state] === state).click(), other);
      }
    }
    await (phone ? tab.touchscreen.tap(...spot) : tab.mouse.click(...spot));
    await tab.mouse.move(...away);
    await tab.evaluate((x) => { document.activeElement.blur(); if (x !== undefined && x !== null) document.querySelector('.unit-view').scrollTo({ left: x, behavior: 'instant' }); }, left ?? null);
    await settle(tab);
    restSame(await plotOf(tab), `after the release of ${UNITS[i].key}`, bad, 'units-release');
    const { count } = await pixels(await view(tab), rest);
    if (count) bad('units-focus', `after the release of ${UNITS[i].key} ${count} pixels differ from the figure at rest`);
  }
  if (!tested) bad('units-focus', 'no pick has three links');
  if (heights.size !== 1) bad('units-height', `the page and the answer have ${[...heights].join(', ')} px`);

  // A press on a button of the row holds its item. The row can be longer than its place.
  const full = counts.lastIndexOf(most), far = links.reduce((best, l, i) => (l.length && i - l[0] > best - links[best][0] ? i : best), full);
  for (const [from, k] of [[full, 0], [full, most - 1], [far, 0]]) {
    await tab.evaluate(() => unit.chart().leaveScrub());
    await press(from);
    await tab.evaluate((n) => unit.$$('.unit-links button', unit.chart())[n].scrollIntoView({ block: 'nearest', inline: 'center', behavior: 'instant' }), k);
    await settle(tab);
    const [l, t, r, b] = (await plotOf(tab)).thread.row.buttons[k].rect;
    await (phone ? tab.touchscreen.tap((l + r) / 2, (t + b) / 2) : tab.mouse.click((l + r) / 2, (t + b) / 2));
    await settle(tab);
    const got = await plotOf(tab), i = links[from][k], s = got.squares[i], [x0, , x1] = (await tab.evaluate(() => unit.flow()?.view)) ?? [0, 0, 1e4];
    unitSame(got.answer, i, got.squares, 'a press in the row', bad, 'units-row');
    threadSame(got, i, links, true, 'a press in the row', bad);
    if (!got.thread.focus) bad('units-row', 'after a press in the row the focus is not on the plot');
    if (s.x < x0 - 0.5 || s.x + s.w > x1 + 0.5) bad('units-row', `a press on ${UNITS[i].key}: its square is out of the view`);
  }
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return `${picks.length} items, up to ${most} links, answer ${start.answer.box} px, a row goes over its place by up to ${over} px`;
}

/** 11.7. Forty links on one item of a copy. The plot draws the twelve nearest. */
async function unitsForty(id, o, bad) {
  const at = UNITS.length - 100, other = Array.from({ length: 40 }, (_, k) => UNITS[at + (k % 2 ? -1 : 1) * (2 * k + 3)].key).join(' ');
  const { tab, errors } = await openUnits(id, { ...o, level: 'still', more: `new MutationObserver((_, eye) => { const ol = document.getElementById('issues'); if (!ol || !document.querySelector('body script')) return; eye.disconnect(); for (const li of ol.children) li.removeAttribute('data-links'); ol.children[${at}].dataset.links = '${other}'; }).observe(document, { childList: true, subtree: true });` });
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const links = await tab.evaluate(() => unit.links()), before = (await plotOf(tab)).answer;
  if (links[at].length !== 40) bad('units-bound', `the copy has ${links[at].length} links`);
  await tab.mouse.click(...await placeOf(tab, at));
  await settle(tab);
  const got = await plotOf(tab);
  threadSame(got, at, links, true, 'forty links', bad);
  if (got.thread.lines.length !== 12) bad('units-bound', `forty links give ${got.thread.lines.length} lines`);
  if (got.answer.box !== before.box || got.answer.page !== before.page) bad('units-height', `with forty links the answer is ${got.answer.box} px high, not ${before.box}`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return got.thread.head;
}

/** 11.9. The moves of a hold at each level. A listener that runs after the kit
    reads the page in the task of the press. */
async function unitsHeld(id, o, bad) {
  const say = (detail) => bad('units-moves', detail), cut = o.level === 'still' || !!o.features;
  const spy = `window.spied = []; for (const type of ['pointerup', 'pointermove', 'click', 'keydown']) addEventListener(type, () => { if (!unit.chart()) return; const t = unit.thread(), all = document.getAnimations().filter((a) => unit.chart().contains(a.effect.target)); window.spied.push({ type, key: unit.answer().key, now: t.now, clear: !!t.clear, lines: t.lines.length, moves: all.map((a) => ({ line: a.effect.target.matches('.unit-line'), end: a.effect.getComputedTiming().endTime, loops: a.effect.getComputedTiming().iterations })) }); });`;
  const run = async (more) => {
    const { tab, errors } = await openUnits(id, { ...o, ...more, more: spy });
    await tab.evaluate(async () => { await Motion.done; Motion.finish(); unit.show(); });
    await calm(tab);
    const { held, other } = await someHeld(tab), links = await tab.evaluate(() => unit.links()), spot = (i) => tab.evaluate((k) => { const s = unit.squares()[k]; return [s.x + s.w / 2, s.y + s.h / 2]; }, i);
    const seen = [], shots = [], press = async (name, act) => { await tab.evaluate(() => { window.spied = []; }); await act(); seen.push({ name, spied: await tab.evaluate(() => window.spied) }); await sleep(400); await calm(tab); shots.push(await view(tab)); };
    shots.push(await view(tab));
    await press('peek', async () => tab.mouse.move(...await spot(held)));
    await press('hold', async () => { await tab.mouse.down(); await tab.mouse.up(); });
    await press('next', async () => tab.mouse.click(...await spot(other)));
    await press('row', async () => { const [l, t, r, b] = await tab.evaluate(() => { const e = unit.$$('.unit-links button', unit.chart())[0]; e.scrollIntoView({ block: 'nearest', inline: 'center', behavior: 'instant' }); const q = e.getBoundingClientRect(); return [q.left, q.top, q.right, q.bottom]; }); await tab.mouse.click((l + r) / 2, (t + b) / 2); });
    await press('release', async () => { await tab.mouse.click(...await outside(tab)); await tab.evaluate(() => document.activeElement.blur()); });
    const loops = await tab.evaluate(() => document.getAnimations().length);
    if (loops) say(`${loops} moves run after the release`);
    errors.forEach((e) => bad('script', e));
    await tab.close();
    return { seen, shots, held, other, links };
  };
  const { seen, shots, held, other, links } = await run({}), end = {}, still = o.level === 'still' ? null : await run({ level: 'still', features: undefined });
  for (const { name, spied } of seen) {
    const last = { peek: 'pointermove', row: 'click' }[name] ?? 'pointerup', got = spied.find((s) => s.type === last), at = { peek: held, hold: held, next: other, row: links[other][0], release: -1 }[name];
    if (!got) { say(`${name}: no event`); continue; }
    if (got.now !== at || (at >= 0 && got.key !== UNITS[at].key) || got.clear !== !['peek', 'release'].includes(name)) say(`${name}: in the task of the press the answer is ${got.key}, and the ring is on ${got.now}`);
    const moves = spied.flatMap((s) => s.moves), lines = moves.filter((m) => m.line), long = Math.max(0, ...moves.map((m) => m.end));
    end[name] = Math.round(long);
    if ((cut || name === 'peek') && moves.length) say(`${name} has ${moves.length} moves of ${long} ms`);
    if (moves.some((m) => m.loops !== 1) || long > (o.level === 'quiet' ? 130 : 300)) say(`${name}: a move of ${long} ms`);
    if (!cut && ['hold', 'next', 'row', 'release'].includes(name) && (!lines.length || (o.level === 'plotted' && name !== 'release' && Math.max(...lines.map((m) => m.end)) < 200))) say(`${name}: the lines have ${lines.length} moves`);
  }
  if (still) for (const [k, shot] of shots.entries()) { const { count } = await pixels(shot, still.shots[k]); if (count) say(`${['rest', ...seen.map((s) => s.name)][k]}: ${count} pixels differ from Still`); }
  const back = await pixels(shots[0], shots.at(-1));
  if (back.count) say(`after the release ${back.count} pixels differ from the start`);
  return Object.entries(end).map(([name, ms]) => `${name} ${ms} ms`).join(', ');
}

/** 9.8. No script, and print. */
async function unitsPlain(id, o, bad) {
  const { tab } = await openCharts(id, { ...o, script: false });
  const got = await tab.evaluate(() => {
    const fold = document.querySelector('details.units'), closed = !fold.open, seen = (e) => e.checkVisibility() && e.getBoundingClientRect().height > 1;
    fold.open = true;
    return { closed, summary: fold.querySelector('summary').textContent.trim(), table: seen(document.querySelector('table[data-chart="units"]')), lines: [...fold.querySelectorAll('li')].map((li) => [li.querySelector('a')?.textContent, li.querySelector('a')?.href, seen(li), li.querySelector('b')?.textContent]), wide: document.documentElement.scrollWidth - document.documentElement.clientWidth, thread: document.querySelectorAll('.unit-line, .unit-ring, .unit-now, .unit-links, .unit-clear').length,
      // The list scrolls in its own box, and a line is a target of 44 px that its link fills.
      high: Math.round(fold.getBoundingClientRect().height), low: Math.min(...[...fold.querySelectorAll('li')].map((li) => li.getBoundingClientRect().height)),
      whole: (() => { const li = fold.querySelector('li'); li.scrollIntoView({ block: 'center' }); const r = li.getBoundingClientRect(); return document.elementFromPoint(r.right - 4, r.bottom - 4)?.closest('a') === li.querySelector('a'); })() };
  });
  const miss = UNITS.findIndex((u, i) => got.lines[i]?.join() !== `${u.key},https://jomcgi.dev/factory/issues/${u.key},true,${u.state}`);
  if (got.lines.length !== UNITS.length || miss >= 0) bad('units-plain', `without script the fold has ${got.lines.length} lines, and line ${miss + 1} is ${got.lines[miss]}`);
  if (!got.closed || !got.table || got.summary !== `${UNITS.length} issues`) bad('units-plain', `without script: the table ${got.table ? 'shows' : 'is hidden'}, the fold "${got.summary}" is ${got.closed ? 'closed' : 'open'}`);
  if (got.thread) bad('units-plain', `without script there are ${got.thread} parts of a thread`);
  if (got.wide > 0) bad('units-plain', `without script the open page is ${got.wide} px too wide`);
  if (got.high > 480) bad('units-plain', `without script the open fold is ${got.high} px high`);
  if (got.low < 44 || !got.whole) bad('units-plain', `a line of the fold is ${Math.round(got.low)} px high, and its link ${got.whole ? 'fills' : 'does not fill'} it`);
  await tab.close();

  const { tab: paper, errors } = await openUnits(id, { ...o, level: 'plotted' });
  await paper.evaluate(() => { Motion.finish(); unit.show(); unit.chart().units.show(unit.links().findIndex((l) => l.length > 4), true); unit.$$('.unit-key button', unit.chart())[0].click(); dispatchEvent(new Event('beforeprint')); });
  await paper.emulateMediaType('print');
  await sleep(300);
  const print = await paper.evaluate(() => {
    const box = unit.chart(), marks = box.querySelector('.chart-marks');
    return { squares: unit.squares().length, faint: [marks, ...unit.$$('.unit', marks)].filter((p) => +getComputedStyle(p).opacity < 1).length, clip: getComputedStyle(marks).clipPath, answer: box.querySelector('.unit-answer').checkVisibility(), ring: unit.$$('.unit-now, .unit-ring, .unit-line, .unit-links', box).some((e) => e.getBoundingClientRect().width > 0), shown: marks.checkVisibility(), over: Math.max(box.querySelector('.chart-svg').getBoundingClientRect().right - box.getBoundingClientRect().right, box.getBoundingClientRect().left - box.querySelector('.chart-svg').getBoundingClientRect().left),
      // A grid that scrolls on a screen stands whole on the sheet, with no button.
      cut: unit.$$('.unit-view', box).some((e) => getComputedStyle(e).overflowX !== 'visible' || getComputedStyle(e).clipPath !== 'none'), buttons: unit.$$('.unit-row button', box).filter((e) => e.checkVisibility()).length };
  });
  if (print.squares !== UNITS.length || !print.shown || print.faint || print.clip !== 'none' || print.answer || print.ring || print.over > 0 || print.cut || print.buttons) bad('units-plain', `in print: ${JSON.stringify(print)}`);
  errors.forEach((e) => bad('script', e));
  await paper.close();
}

/** Clones the items of the page up to n before the kit runs. Only a check has
    these lists: no file holds an issue that is not real. */
const cloned = (n) => `new MutationObserver((_, eye) => { const ol = document.getElementById('issues'); if (!ol || !document.querySelector('body script')) return; eye.disconnect(); const all = [...ol.children]; while (ol.children.length < ${n}) ol.append(...all.slice(0, ${n} - ol.children.length).map((li) => li.cloneNode(true))); }).observe(document, { childList: true, subtree: true });`;
/** One finger goes down, moves by dx and dy, stands still and lifts. */
async function pull(tab, x, y, dx, dy, during) {
  await tab.touchscreen.touchStart(x, y);
  for (let i = 1; i <= 15; i++) { await tab.touchscreen.touchMove(x + (dx * i) / 15, y + (dy * i) / 15); await sleep(16); }
  await sleep(120);
  await during?.();
  await tab.touchscreen.touchEnd();
  await sleep(250);
}

/** 10.1. The bound, and the largest square that fits, at any number of items. */
async function unitsBound(id, o, bad) {
  const most = o.dense || o.size === '1360x900' ? 130 : 260, high = {}, said = [];
  for (const n of [UNITS.length, 2000, 5000, 20000]) {
    const { tab, errors } = await openUnits(id, { ...o, level: 'still', more: n > UNITS.length ? cloned(n) : '' }), say = (detail) => bad('units-bound', `${n} items: ${detail}`);
    const got = await tab.evaluate(() => {
      const all = unit.squares(), plot = unit.chart().querySelector('.chart-plot'), room = plot.parentNode.getBoundingClientRect(), box = plot.getBoundingClientRect(), css = getComputedStyle(plot);
      const [x0, y0] = [Math.min(...all.slice(0, 200).map((s) => s.x)), Math.min(...all.slice(0, 200).map((s) => s.y))];
      return { n: all.length, w: all[0].w, odd: all.filter((s) => s.w !== all[0].w || s.h !== s.w || (s.y - all[0].y) % 1 || s.x % 1).length, high: all.reduce((m, s) => Math.max(m, s.y + s.h), 0) - y0, long: all.at(-1).x + all.at(-1).w - x0, pitch: all[1].y - all[0].y,
        wide: plot.clientWidth - parseFloat(css.paddingLeft) - parseFloat(css.paddingRight), over: Math.max(0, box.right - room.right - 24, room.left - box.left - 24), page: document.documentElement.scrollWidth - innerWidth, figure: plot.closest('.figure').getBoundingClientRect().height, nodes: unit.$$('.chart-svg *', unit.chart()).length, flow: unit.flow() };
    });
    // A press on Older: one view less one column, so no item is passed over.
    if (got.flow && n > 2000) {
      await tab.$eval('.unit-row button', (e) => e.click());
      await settle(tab);
      const by = got.flow.at - await tab.evaluate(() => unit.flow().at), cols = (got.flow.view[2] - got.flow.view[0] - 4) / 7;
      if (Math.abs(by - Math.min(got.flow.at, (cols - 1) * 7)) > 6) say(`a press on Older moves the grid by ${by} px in a view of ${cols} columns`);
    }
    errors.forEach((e) => bad('script', e));
    await tab.close();
    if (got.n !== n) say(`${got.n} squares`);
    if (got.high > most) say(`the grid is ${got.high} px high, over ${most}`);
    if (got.w < 6 || got.odd || got.pitch !== got.w + 1) say(`a square is ${got.w} px in a pitch of ${got.pitch}, and ${got.odd} are not on whole pixels`);
    if ((got.flow ? got.flow.view[2] - got.flow.view[0] : got.long) > got.wide + 0.5 || got.over || got.page > 0) say(`the grid or its plot is wider than its column of ${got.wide} px, or the page is ${got.page} px too wide`);
    if (got.nodes > 24) say(`${got.nodes} nodes`);
    // The whole list stands in view if it fits at a pitch of 7 px or more, at the largest such pitch.
    const fit = [11, 10, 9, 8, 7].find((p) => Math.ceil(n / Math.floor(got.wide / p)) * p - 1 <= most);
    if (!!got.flow === !!fit || got.pitch !== (fit ?? 7)) say(`a pitch of ${got.pitch} px${got.flow ? ' that scrolls' : ''}, and ${fit ? `${fit} px fits` : 'the list does not fit'}`);
    if (got.flow && (Math.abs(got.flow.at - got.flow.most) > 0.5 || !got.flow.off[1] || (got.flow.view[2] - got.flow.view[0] - 4) % 7)) say(`it opens at ${got.flow.at} of ${got.flow.most}, in a view of ${got.flow.view[2] - got.flow.view[0]} px`);
    high[n] = got.figure;
    said.push(`${n}: ${got.pitch}${got.flow ? ' scrolls' : ''}, ${got.high} px`);
  }
  if (high[5000] !== high[20000]) bad('units-bound', `the figure is ${high[5000]} px high at 5,000 items and ${high[20000]} px at 20,000`);
  return `${said.join('; ')}, figure ${high[UNITS.length]} and ${high[20000]} px`;
}
/** 10.2. The form that fits is the picture of --before. */
async function unitsBefore(id, o, bad) {
  const { tab } = await openCharts(id, { ...o, level: 'still' });
  await tab.setViewport({ deviceScaleFactor: 1, ...CHART_SIZES[o.size], height: await tab.evaluate(() => document.documentElement.scrollHeight) });
  await settle(tab);
  const { count } = await pixels(await view(tab), (await readFile(path.join(BEFORE, `grid-${o.size}-${o.theme}.png`))).toString('base64'));
  if (count) bad('units-before', `${count} pixels differ`);
  await tab.close();
  return `${count} pixels`;
}

/** 10.3. The grid that scrolls: where it opens, its two keys and its buttons. */
async function unitsFlow(id, o, bad) {
  const { tab, errors } = await openUnits(id, { ...o, level: 'quiet' }), say = (detail) => bad('units-flow', detail), last = UNITS.length - 1;
  await tab.evaluate(() => unit.show());
  await calm(tab);
  /** The grid as it stands. The keys must name the first and the last column
      that show whole. A column that lacks 1 px counts as whole. */
  const look = async (how) => {
    const { flow, squares } = await tab.evaluate(() => ({ flow: unit.flow(), squares: unit.squares() })), [left, , right] = flow.view;
    const seen = squares.flatMap((s, i) => (s.x >= left - 1.1 && s.x + s.w <= right + 1.1 ? [i] : [])), keys = [UNITS[seen[0]].key, UNITS[seen.at(-1)].key];
    if (flow.keys.join() !== keys.join()) say(`${how}: the row says ${flow.keys}, and ${keys} are in view`);
    if (flow.off[0] !== (seen[0] === 0) || flow.off[1] !== (seen.at(-1) === last)) say(`${how}: Older is ${flow.off[0] ? 'off' : 'on'} and Newer is ${flow.off[1] ? 'off' : 'on'} at ${keys}`);
    return { ...flow, from: seen[0], to: seen.at(-1), n: seen.length };
  };
  const rest = await look('as it opens');
  if (rest.to !== last || rest.off.join() !== 'false,true' || Math.abs(rest.at - rest.most) > 0.5) say(`it opens at ${rest.keys}`);
  if (rest.names.join() !== 'Older,Newer' || rest.buttons.some(([l, t, r, b]) => r - l < 43.9 || b - t < 43.9)) say(`the buttons are ${rest.names} of ${rest.buttons.map(([l, t, r, b]) => `${Math.round(r - l)} by ${Math.round(b - t)}`).join(' and ')} px`);
  const press = async (k) => { const [l, t, r, b] = (await tab.evaluate(() => unit.flow())).buttons[k]; await tab.touchscreen.tap((l + r) / 2, (t + b) / 2); await sleep(700); };
  let now = rest, presses = 0;
  for (const [k, name, done] of [[0, 'Older', () => now.from === 0], [1, 'Newer', () => now.to === last]]) for (let i = 0; !done(); i++) {
    const was = now;
    if (i > 40) { say(`${name} does not get to the end`); break; }
    await press(k);
    presses++;
    now = await look(`after ${name}`);
    if (k ? now.from <= was.from : now.from >= was.from) { say(`${name} does not move the grid`); break; }
    if (k ? now.from > was.to : now.to < was.from) say(`${name} goes over a part: from ${was.keys} to ${now.keys}`);
    if (now.y !== was.y || await tab.evaluate(() => unit.answer().open)) say(`${name} moves the page by ${now.y - was.y} px, or gives an answer`);
  }
  // The keys follow each px of the scroll.
  for (let at = 0; at <= rest.most; at += 5) { await tab.evaluate((left) => { document.querySelector('.unit-view').scrollTo({ left, behavior: 'instant' }); return new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))); }, at); await look(`at ${at} px`); }
  // Another width: the newest end stays.
  await tab.setViewport({ deviceScaleFactor: 1, ...CHART_SIZES[o.size], width: 412 });
  await sleep(400);
  const wide = await look('at 412 px');
  if (wide.to !== last) say(`at another width it stands at ${wide.keys}`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return `${rest.n} squares in view from ${rest.keys[0]}, ${Math.round(rest.view[2] - rest.view[0])} px wide, ${presses} presses there and back`;
}

/** 10.4. Touch in the grid that scrolls. */
async function unitsPull(id, o, bad) {
  const { tab, errors } = await openUnits(id, { ...o, level: 'quiet' }), say = (detail) => bad('units-pull', detail), last = UNITS.length - 1;
  await tab.evaluate(() => unit.show());
  await calm(tab);
  const now = () => tab.evaluate(() => ({ ...unit.flow(), squares: unit.squares(), answer: unit.answer() }));
  const { most } = await now(), heights = new Set();
  const place = (left) => tab.evaluate((left) => document.querySelector('.unit-view').scrollTo({ left, behavior: 'instant' }), Math.round(left));
  for (const at of [most, most / 2, 0, 3.5 * 7]) {
    await place(at);
    await sleep(200);
    const { squares, view: [left, , right] } = await now(), seen = squares.flatMap((s, i) => (s.x >= left && s.x + s.w <= right ? [i] : []));
    for (const i of [seen[0], seen[3], seen.at(-1), seen.at(-4), ...Array.from({ length: 12 }, (_, k) => seen[Math.round(((k + 0.5) * seen.length) / 12.7)])]) {
      // A tap at the edge of the view moves the grid, so each tap starts from the same place.
      await place(at);
      await sleep(120);
      await tab.touchscreen.tap(squares[i].x + squares[i].w / 2, squares[i].y + squares[i].h / 2);
      await sleep(400);
      const got = await now(), ring = got.answer.ring;
      unitSame(got.answer, i, got.squares, `a tap at ${Math.round(at)} px`, bad, 'units-pull');
      heights.add(got.answer.page);
      // The grid moves only as far as the ring of an edge square needs.
      if (Math.abs(got.at - Math.round(at)) > 7) say(`a tap moves the grid from ${Math.round(at)} to ${got.at} px`);
      if (ring && (ring[0] - ring[2] / 2 < got.view[0] - 0.5 || ring[0] + ring[2] / 2 > got.view[2] + 0.5)) say(`the view cuts the ring of ${UNITS[i].key} at ${Math.round(at)} px`);
    }
  }
  if (heights.size !== 1) say(`the page has ${[...heights].join(', ')} px`);
  // A tap outside ends the answer. Then a sideways pull moves the grid only.
  const clear = async () => { await tab.touchscreen.tap(200, await tab.$eval(UNIT_PLOT, (e) => e.closest('.figure').querySelector('.claim').getBoundingClientRect().top + 6)); await sleep(150); if ((await now()).answer.open) say('the answer stays after a tap outside'); };
  await clear();
  await tab.evaluate((left) => document.querySelector('.unit-view').scrollTo({ left, behavior: 'instant' }), most);
  await sleep(200);
  const moved = [];
  for (const dx of [-60, 90, 150, -120]) {
    const was = await now(), x = dx > 0 ? was.view[0] + 40 : was.view[2] - 40, want = Math.max(0, Math.min(most, was.at - dx));
    let during;
    await pull(tab, x, was.view[1] + 50, dx, dx / 12, async () => { during = await now(); });
    const got = await now();
    moved.push(`${dx}: ${Math.round(was.at - got.at)}`);
    if (Math.abs(got.at - want) > 25) say(`a pull of ${dx} px moves the grid from ${was.at} to ${got.at} px`);
    if (got.y !== was.y) say(`a pull of ${dx} px moves the page by ${got.y - was.y} px`);
    if (during.answer.open || got.answer.open) say(`a pull of ${dx} px gives an answer`);
  }
  // A vertical drag belongs to the page.
  const was = await now(), way = was.y > 200 ? 1 : -1;
  await pull(tab, was.view[0] + 150, was.view[1] + 60, 5, way * 170);
  const got = await now();
  if (Math.abs(got.y - was.y) < 80 || got.answer.open || Math.abs(got.at - was.at) > 1) say(`a vertical drag moves the page by ${Math.round(got.y - was.y)} px and the grid by ${got.at - was.at}${got.answer.open ? ', with an answer' : ''}`);
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return `pulls ${moved.join(', ')}`;
}

/** 10.8. A window of 643 px, at the top of the page: the answer comes into it. */
async function unitsSight(id, o, bad) {
  const cut = !!o.features, { tab, errors } = await openUnits(id, o), say = (detail) => bad('units-sight', detail);
  const now = () => tab.evaluate(() => { const r = unit.chart().querySelector('.unit-answer').getBoundingClientRect(), ring = unit.chart().querySelector('.unit-now')?.getBoundingClientRect(); return { y: Math.round(scrollY), top: r.top, bottom: r.bottom, high: innerHeight, open: unit.answer().open, ring: ring && [ring.top, ring.bottom] }; });
  const whole = (s) => s.top > -1 && s.bottom < s.high + 1,
    // The fourth square of a column, counted from the newest one: it stands on the first screen.
    spot = (column) => tab.evaluate((c) => { const all = unit.squares(), rows = all.filter((s) => s.x === all[0].x).length, s = all[(Math.floor((all.length - 1) / rows) - c) * rows + 3]; return [s.x + s.w / 2, s.y + s.h / 2]; }, column);
  await tab.evaluate(async () => { await Motion.done; Motion.finish(); });
  await sleep(200);
  const start = await now(), said = [];
  if (start.y || whole(start)) say(`the place is at ${Math.round(start.top)} to ${Math.round(start.bottom)} px before a tap, so this checks nothing`);
  // The finger is down: nothing moves. It lifts: the page goes.
  const at = await spot(5);
  await tab.touchscreen.touchStart(...at);
  await sleep(250);
  if ((await now()).y !== start.y) say('the page moves under a finger');
  await tab.touchscreen.touchEnd();
  const from = performance.now(), path = [];
  let end;
  do { end = await now(); path.push(end.y); await sleep(16); } while (performance.now() - from < 900);
  end = await now();
  if (!end.open || !whole(end)) say(`900 ms after a tap the place is at ${Math.round(end.top)} to ${Math.round(end.bottom)} px in ${end.high}`);
  if (!end.ring || end.ring[0] < 0 || end.ring[1] > end.high) say(`the square goes out of the window, to ${end.ring}`);
  // The smallest move: the foot of the place stands at the foot of the window.
  if (end.y && Math.abs(end.bottom - end.high) > 1.5) say(`the page moves ${end.y} px, and the place ends ${Math.round(end.high - end.bottom)} px over the foot`);
  const steps = new Set(path.filter((y) => y !== start.y && y !== end.y)).size;
  if (cut ? steps : steps < 2) say(`the move has ${steps} steps between its ends`);
  said.push(`${end.y - start.y} px in ${steps} steps`);
  // In view already, 40 px over the foot: the page stays, for a tap and for the end of the answer.
  await tab.evaluate(() => scrollBy({ top: 40, behavior: 'instant' }));
  await sleep(200);
  end = await now();
  for (const k of [11, 19]) { await tab.touchscreen.tap(...await spot(k)); await sleep(500); const got = await now(); if (!got.open || got.y !== end.y) say(`with the place in view a tap moves the page by ${got.y - end.y} px`); }
  await tab.keyboard.press('Escape');
  await tab.evaluate(() => unit.chart().leaveScrub());
  await sleep(400);
  if ((await now()).y !== end.y) say('the page moves as the answer ends');
  // A slide. In the form that fits it reads, and the page waits for its end.
  await tab.evaluate(() => scrollTo({ top: 0, behavior: 'instant' }));
  await sleep(200);
  const slide = [];
  await pull(tab, ...await spot(22), 120, 0, async () => slide.push(await now()));
  await sleep(700);
  const last = await now();
  if (slide[0].y) say(`the page moves by ${slide[0].y} px while a finger slides`);
  if (o.dense ? last.open || last.y : !slide[0].open || !whole(last)) say(`after a slide the answer is ${last.open ? 'there' : 'gone'}, at ${Math.round(last.top)} to ${Math.round(last.bottom)} px`);
  // A key too.
  await tab.evaluate(() => { unit.chart().leaveScrub(); scrollTo({ top: 0, behavior: 'instant' }); document.querySelector('.chart[data-type="units"] .chart-plot').focus({ preventScroll: true }); });
  await sleep(200);
  await tab.keyboard.press('End');
  await sleep(900);
  if (!whole(await now())) say('a key leaves its answer out of sight');
  errors.forEach((e) => bad('script', e));
  await tab.close();
  return said.join(', ');
}

/** 10.10. 20,000 items on a machine that is four times slower. */
async function unitsLoad(id, o, bad) {
  const worst = [];
  let load, first;
  for (let run = 0; run < 3 && !worst.some((ms) => ms <= 50); run++) {
    const { tab } = await openUnits(id, { ...o, rate: 4, more: `${cloned(20000)}window.long = [0]; new PerformanceObserver((l) => window.long.push(...l.getEntries().map((e) => e.duration))).observe({ type: "longtask" });` });
    await tab.evaluate(() => unit.show());
    await calm(tab);
    // The longest task of the load: every piece starts, and the grid draws once.
    load = await tab.evaluate(() => Math.max(...window.long));
    // One draw alone, to the end of its layout.
    first = await tab.evaluate(() => { const start = performance.now(); unit.chart().redraw(); void unit.chart().querySelector('.chart-svg').getBoundingClientRect(); return performance.now() - start; });
    await calm(tab);
    await sleep(500);
    const { view: [left, top], at } = await tab.evaluate(() => { window.long = [0]; return unit.flow(); });
    for (const dx of [260, 260, -260]) await pull(tab, dx > 0 ? left + 20 : left + 300, top + 60, dx, 0);
    await sleep(300);
    const pulled = await tab.evaluate(() => [Math.max(...window.long), unit.flow().at]), { long, held } = await crossing(tab), got = [Math.max(pulled[0], long), pulled[1]];
    if (Math.abs(at - got[1]) < 100 || !held) bad('units-load', `the grid moves from ${at} to ${got[1]} px, and a click holds ${held ? 'a' : 'no'} square`);
    worst.push(got[0]);
    await tab.close();
  }
  if (Math.min(...worst) > 50) bad('units-load', `a task of ${worst.map(Math.round).join(', ')} ms while the grid moves`);
  return `the longest task of the load takes ${Math.round(load)} ms, one draw ${Math.round(first)} ms, the longest task over 50 ms: ${Math.min(...worst) || 'none'}`;
}

/** 9.9. The round file, and a sandboxed host. */
async function unitsHost(o, bad) {
  const body = await readFile(o.file ?? path.join(ROOT, '..', 'survey-round-7.html'));
  const server = createServer((req, res) => {
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(req.url === '/host' ? '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{display:block;border:0;width:390px;height:700px}</style><iframe id="host" src="/" sandbox="allow-scripts"></iframe>' : req.url === '/' ? body : '');
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const base = `http://127.0.0.1:${server.address().port}`, tab = await browser.newPage(), errors = [], phone = o.width < 760, say = (detail) => bad('host', detail);
  try {
    tab.on('pageerror', (e) => errors.push(String(e)));
    tab.on('console', (m) => m.type() === 'error' && !/favicon/.test(m.text() + m.location().url) && errors.push(m.text()));
    tab.on('request', (r) => { if (/^https?:/.test(r.url()) && !r.url().startsWith(base)) errors.push(`a request to ${r.url()}`); });
    await tab.evaluateOnNewDocument(unitTools);
    await tab.setViewport({ deviceScaleFactor: 1, width: o.width, height: o.height, ...(phone ? { isMobile: true, hasTouch: true } : {}) });
    await tab.goto(`${base}${o.sandbox ? '/host' : '/'}`, { waitUntil: 'load' });
    const top = o.sandbox ? await (await tab.$('#host')).contentFrame() : tab.mainFrame();
    const ready = async () => { await sleep(150); await top.waitForFunction(() => document.querySelector('iframe[data-state="ready"]') && ![...document.querySelectorAll('.frame iframe')].some((f) => f.dataset.state !== 'ready') && !document.querySelector('.set[data-pending]'), { timeout: 30000, polling: 50 }); await sleep(900); };
    const frames = async () => Promise.all((await top.$$('.frame iframe')).map(async (handle) => ({ handle, inner: await handle.contentFrame() })));
    const what = ({ inner }) => inner.evaluate(() => { const d = document.documentElement.dataset; return `${d.page === 'real-story' ? 'A' : d.page !== 'real-grid' ? d.page : d.units === 'open' ? 'C' : d.density === 'dense' ? 'D' : 'B'} ${d.motion}${d.marks === 'marker overprint' && d.colours === 'project' && d.colourway === 'eosine' ? '' : ' without its marks'}${scrollY ? ` at ${Math.round(scrollY)} px` : ''}`; });
    const only = async (letter, how) => { const all = await frames(), got = await Promise.all(all.map(what)); if (!got.length || got.some((g) => g !== `${letter} plotted`) || (phone && got.length !== 1)) say(`${how}: it shows ${got.join(', ') || 'nothing'}, not ${letter}`); return all; };
    /** A tap or the mouse on one square of the grid in a frame. */
    const touch = async ({ inner, handle }, i, how, settled) => {
      if (!settled) await inner.evaluate(() => unit.show());
      await handle.evaluate((e) => e.scrollIntoView({ block: 'nearest', behavior: 'instant' }));
      await sleep(250);
      const squares = await inner.evaluate(() => unit.squares()), box = await handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; });
      const at = [box.x + (squares[i].x + squares[i].w / 2) * box.scale, box.y + (squares[i].y + squares[i].h / 2) * box.scale];
      await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at));
      await sleep(150);
      if (settled) { await sleep(700); return inner.evaluate(() => { const r = unit.chart().querySelector('.unit-answer').getBoundingClientRect(); return { open: unit.answer().key, top: r.top, bottom: r.bottom, high: innerHeight }; }); }
      const got = await plotOf(inner);
      unitSame(got.answer, i, got.squares, how, (c, d) => say(d));
      // It is held, and the cross lets it go. The page can move to the answer first.
      await sleep(900);
      const { clear } = (await plotOf(inner)).thread;
      if (!clear) return say(`${how} does not hold`);
      const cross = [box.x + ((clear.rect[0] + clear.rect[2]) / 2) * box.scale, box.y + ((clear.rect[1] + clear.rect[3]) / 2) * box.scale];
      await (phone ? tab.touchscreen.tap(...cross) : tab.mouse.click(...cross));
      await sleep(150);
      const after = await inner.evaluate(() => ({ open: unit.answer().open, focus: unit.thread().focus }));
      if (after.open || !after.focus) say(`${how}: the cross leaves ${after.open ? 'the answer' : 'the focus out of the plot'}`);
    };
    const step = async (by) => { await top.$eval(by > 0 ? '#next' : '#prev', (e) => e.click()); await ready(); };
    await ready();
    const view = await top.$eval('.seg[data-key="v"] [aria-pressed="true"]', (e) => e.value), open = await frames();
    if (phone) {
      if (view !== 'one') say(`it opens in view ${view}`);
      await only('B', 'as it opens');
    } else {
      const got = await Promise.all(open.map(what)), wide = await Promise.all(open.map(({ handle }) => handle.evaluate((e) => Math.round(e.getBoundingClientRect().width)))), tops = await Promise.all(open.map(({ handle }) => handle.evaluate((e) => Math.round(e.getBoundingClientRect().top))));
      const over = await top.evaluate(() => Math.max(document.documentElement.scrollWidth - innerWidth, ...[...document.querySelectorAll('.frame')].map((e) => Math.ceil(e.getBoundingClientRect().right - document.documentElement.clientWidth))));
      if (view !== 'ten' || got.join() !== 'A plotted,B plotted,C plotted,D plotted') say(`it opens in view ${view} with ${got.join(', ')}`);
      if (new Set(tops).size !== 1 || wide.some((w) => w < 300) || over > 0) say(`the first screens are ${wide.join(', ')} px wide, at ${tops.join(', ')}, and ${over} px are cut`);
      await top.$eval('.seg[data-key="v"] button[value="one"]', (e) => e.click());
      await ready();
      await only('B', 'in the One view');
    }
    if ((await top.$$('.seg[data-key="a"] button')).length !== 1 || await top.$('.seg[data-key="v"] button[value="four"]')) say('the round has more than one page');
    // Leave the reading place low: a change of state must not keep it.
    const low = async () => { await (await frames())[0].inner.evaluate(() => scrollTo(0, 900)); await sleep(200); };
    await touch((await frames())[0], 700, 'a touch in the frame at B');
    await low();
    await step(1);
    await only('C', 'one step on');
    await touch((await frames())[0], 1340, 'a touch in the frame at C');
    await low();
    await step(1);
    await only('D', 'two steps on');
    const [frame] = await frames();
    if (phone) {
      // The page stands at its top: a tap brings its answer into the frame, and the round stays.
      const y = await top.evaluate(() => scrollY), got = await touch(frame, UNITS.length - 120, 'a tap in the frame at D', true);
      if (got.open !== UNITS.at(-120).key || got.top < -1 || got.bottom > got.high + 1) say(`a tap at the top of D gives ${got.open} from ${Math.round(got.top)} to ${Math.round(got.bottom)} px in ${got.high}`);
      if (await top.evaluate(() => scrollY) !== y) say('a tap in the frame scrolls the round');
      // A pull moves the grid, and no answer comes.
      await tab.touchscreen.tap(...await (async () => { const at = await frame.inner.$eval('h1', (e) => { const r = e.getBoundingClientRect(); return r.top; }), box = await frame.handle.evaluate((e) => { const r = e.getBoundingClientRect(); return [r.left, r.top]; }); return [box[0] + 200, box[1] + Math.max(8, at + 10)]; })());
      await frame.inner.evaluate(() => unit.show());
      await sleep(250);
      const from = await frame.inner.evaluate(() => unit.flow()), box = await frame.handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; });
      await pull(tab, box.x + 90 * box.scale, box.y + (from.view[1] + 60) * box.scale, 170, 0);
      const to = await frame.inner.evaluate(() => ({ ...unit.flow(), open: unit.answer().open }));
      if (Math.abs(from.at - to.at - 170 / box.scale) > 25 || to.open || to.keys[0] === from.keys[0]) say(`a pull of 170 px moves the grid in the frame from ${from.at} to ${to.at}${to.open ? ', with an answer' : ''}`);
    }
    // The grid stands between its ends now, and this square is in view there.
    await touch(frame, UNITS.length - 700, 'a touch in the frame at D');
    await low();
    // The page still moves when the reader steps on, as after a flick. The next page starts at its top all the same.
    await frame.inner.evaluate(() => { let n = 0; setInterval(() => scrollTo({ top: 60 + Math.abs((n++ % 160) - 80) * 3, behavior: 'instant' }), 16); });
    await sleep(100);
    await step(1);
    await only('A', 'three steps on');
    await low();
    await step(1);
    await only('B', 'four steps on');
    await step(-1);
    await only('A', 'one step back');
    errors.forEach((e) => bad('script', e));
  } finally { await tab.close(); server.close(); }
}

/** 9. Every check of the unit plot. run() counts and prints. */
async function checkUnits(id, run) {
  const page = 'real-grid', holds = async (o, go) => {
    await go('units, hold with a mouse', (bad) => unitsMouse(id, o, bad));
    if (o.size !== '1360x900') await go('units, hold with a finger', (bad) => unitsTap(id, o, bad));
    await go('units, forty links', (bad) => unitsForty(id, o, bad));
    for (const [level, features] of [['still'], ['plotted', REDUCED], ['quiet'], ['plotted']]) await go(`units, hold at ${features ? 'reduced motion' : level}`, (bad) => unitsHeld(id, { ...o, level, features }, bad));
  };
  for (const state of ['B', 'C']) for (const size of ['390x844', '1360x900', '360x740']) for (const theme of size === '360x740' ? ['light'] : THEMES) {
    const o = { ...UNIT_STATES[state], state, size, theme }, where = { width: size, theme }, go = (name, job) => run(page, `${state}, ${name}`, where, job);
    await go('units', (bad) => unitsRead(id, o, bad));
    // The two states have one script: C needs a part of the checks only.
    if (state === 'C' && theme === 'dark') continue;
    if (size !== '1360x900') await go('units, touch', (bad) => unitsTouch(id, o, bad));
    await go('units, the key', (bad) => unitsKey(id, o, bad));
    if (state === 'C') continue;
    await go('units, keys', (bad) => unitsKeys(id, o, bad));
    await go('units, plotted', (bad) => unitsMotion(id, o, bad));
    await go('units, thread', (bad) => unitsThread(id, o, bad));
    if (theme === 'dark') continue;
    await holds(o, go);
    await go('units, quiet', (bad) => unitsMotion(id, { ...o, level: 'quiet' }, bad));
    await go('units, reduced motion', (bad) => unitsMotion(id, { ...o, level: 'still', features: REDUCED }, bad));
    if (size !== '1360x900') await go('units, a slow machine', (bad) => unitsSpeed(id, o, bad));
    await go('units, no script and print', (bad) => unitsPlain(id, o, bad));
  }
  for (const [size, theme] of [['390x844', 'light'], ['360x740', 'light'], ['390x844', 'dark'], ['1360x900', 'light']]) {
    const o = { ...UNIT_STATES.D, state: 'D', size, theme }, where = { width: size, theme }, go = (name, job) => run(page, `D, ${name}`, where, job), phone = size !== '1360x900';
    await go('page', async (bad) => { await chartsRead(id, { ...o, level: 'still' }, bad); });
    await go('units', (bad) => unitsRead(id, o, bad));
    if (phone) await go('units, flow', (bad) => unitsFlow(id, o, bad));
    if (phone) await go('units, touch in flow', (bad) => unitsPull(id, o, bad));
    await go('units, the key', (bad) => unitsKey(id, o, bad));
    await go('units, thread', (bad) => unitsThread(id, o, bad));
    if (theme === 'dark') continue;
    await holds(o, go);
    await go('units, keys', (bad) => unitsKeys(id, o, bad));
    await go('units, plotted', (bad) => unitsMotion(id, o, bad));
    await go('units, quiet', (bad) => unitsMotion(id, { ...o, level: 'quiet' }, bad));
    await go('units, reduced motion', (bad) => unitsMotion(id, { ...o, level: 'still', features: REDUCED }, bad));
    await go('units, no script and print', (bad) => unitsPlain(id, o, bad));
  }
  for (const state of ['B', 'D']) for (const size of ['390x844', '360x740', '1360x900']) await run(page, `${state}, units, bound`, { width: size }, (bad) => unitsBound(id, { ...UNIT_STATES[state], state, size }, bad));
  if (BEFORE) for (const size of ['390x844', '360x740', '1360x900']) for (const theme of THEMES) await run(page, 'B, units, as before', { width: size, theme }, (bad) => unitsBefore(id, { ...UNIT_STATES.B, size, theme }, bad));
  for (const state of ['B', 'D']) for (const more of [{ level: 'quiet' }, { level: 'plotted' }, { level: 'quiet', features: REDUCED }]) await run(page, `${state}, units, answer in sight${more.features ? ', reduced motion' : ''}`, { width: '390x643', theme: more.level }, (bad) => unitsSight(id, { ...UNIT_STATES[state], state, size: '390x643', ...more }, bad));
  await run(page, 'D, units, 20,000 items on a slow machine', { width: '390x844' }, (bad) => unitsLoad(id, { ...UNIT_STATES.D, state: 'D', size: '390x844', level: 'quiet' }, bad));
  for (const [width, height] of [[390, 844], [1440, 900], [1280, 720]]) await run(page, 'round file', { width: `${width}x${height}` }, (bad) => unitsHost({ width, height }, bad));
  await run(page, 'sandboxed host', { width: '390x700' }, (bad) => unitsHost({ width: 390, height: 844, sandbox: true, file: path.join(ROOT, 'dist', 'survey-round-7-artifact.html') }, bad));
}

/** The pictures of round seven. */
async function unitSheets(id) {
  const shots = [], marks = [], desk = [];
  const shoot = async (o, width, clip, scale = 1) => {
    const { tab } = await openCharts(id, { ...o, level: 'still' });
    await wholePage(tab);
    if (scale > 1) await tab.setViewport({ ...CHART_SIZES[o.size], deviceScaleFactor: scale });
    await calm(tab);
    const box = clip ?? await tab.evaluate(() => { const r = document.querySelector('.chart[data-type="units"] .chart-svg').getBoundingClientRect(); return { x: r.left + 224, y: r.top + scrollY, width: 120, height: 80 }; });
    const data = await tab.screenshot({ type: clip ? 'webp' : 'png', ...(clip && { quality: 92 }), encoding: 'base64', clip: box, captureBeyondViewport: true });
    await tab.close();
    return data;
  };
  const first = { x: 0, y: 0, width: 390, height: 1100 }, size = '390x844', { B: grid, C: ink, D: dense } = UNIT_STATES;
  for (const [label, o] of [['A Bars', { ...realState('real-story'), theme: 'light' }], ['B Grid', { ...grid, theme: 'light' }], ['C Grid, ink', { ...ink, theme: 'light' }], ['D Grid, dense', { ...dense, theme: 'light' }], ['B Grid, dark', { ...grid, theme: 'dark' }], ['D Grid, dense, dark', { ...dense, theme: 'dark' }]]) shots.push({ label, width: 390, data: await shoot({ ...o, size }, 390, first, 2) });
  await sheet(path.join(EVIDENCE, `${id}-grid.webp`), shots, 1, 500_000);
  const long = [];
  for (const [label, n] of [['D, the 1,367 issues of the page', 0], ['A check: 5,000 cloned items', 5000], ['A check: 20,000 cloned items', 20000]]) long.push({ label, width: 390, data: await shoot({ ...dense, theme: 'light', size, prepare: n ? cloned(n) : '' }, 390, { ...first, height: 940 }, 2) });
  await sheet(path.join(EVIDENCE, `${id}-grid-bound.webp`), long, 1, 500_000);
  for (const [label, o] of [['B, light', { ...grid, theme: 'light' }], ['C, light', { ...ink, theme: 'light' }], ['B, dark', { ...grid, theme: 'dark' }], ['C, dark', { ...ink, theme: 'dark' }]]) marks.push({ label, width: 720, data: await shoot({ ...o, size }, 390, null, 2) });
  // Six times as large, with no smoothing.
  const tab = await browser.newPage();
  await tab.setViewport({ width: 1488, height: 1080 });
  await tab.setContent(`<!doctype html><style>body{margin:0;padding:16px;display:grid;grid-template-columns:720px 720px;gap:16px;background:#808080;font:600 14px system-ui;color:#fff}figure{margin:0}figcaption{margin-bottom:6px}img{display:block;width:720px;height:480px;image-rendering:pixelated}</style>${marks.map((m) => `<figure><figcaption>${m.label}</figcaption><img src="data:image/png;base64,${m.data}"></figure>`).join('')}`);
  await tab.evaluate(() => Promise.all([...document.images].map((i) => i.decode())));
  const file = path.join(EVIDENCE, `${id}-grid-marks.webp`), data = await tab.screenshot({ type: 'webp', quality: 92 });
  await writeFile(file, data);
  await tab.close();
  console.log(`evidence/${path.basename(file)} ${(data.length / 1000).toFixed(0)} kB`);
  desk.push({ label: 'B Grid, light', width: 1360, data: await shoot({ ...grid, theme: 'light', size: '1360x900' }, 1360, { x: 0, y: 0, width: 1360, height: 1500 }) });
  await sheet(path.join(EVIDENCE, `${id}-grid-desktop.webp`), desk, 1, 500_000);
  await threadSheet(id);
}
/** The hold and its thread: rest, peek and hold on one item with older and later links. */
async function threadSheet(id) {
  const { B, D } = UNIT_STATES, shots = [], item = UNITS.findIndex((u) => u.key === 'HOME-1229');
  for (const [label, o, how] of [['B, at rest', B, ''], ['B, a peek', B, 'peek'], ['B, a hold', B, 'hold'], ['D, the same hold', D, 'hold'], ['B, the hold, dark', { ...B, theme: 'dark' }, 'hold'], ['B, the hold at 1360 px', { ...B, size: '1360x900' }, 'hold']]) {
    const size = o.size ?? '390x844', wide = size === '1360x900', { tab } = await openUnits(id, { ...o, size, level: 'still' });
    await tab.setViewport({ ...CHART_SIZES[size], deviceScaleFactor: wide ? 1 : 2 });
    await tab.evaluate(() => unit.show());
    await calm(tab);
    if (how) {
      const spot = await placeOf(tab, item);
      await (how === 'peek' ? tab.mouse.move(...spot) : wide ? tab.mouse.click(...spot) : tab.touchscreen.tap(...spot));
      await settle(tab);
    }
    const clip = await tab.$eval(UNIT_PLOT, (e) => { const r = e.closest('.figure').getBoundingClientRect(); return { x: 0, y: Math.round(r.top + scrollY) - 12, width: innerWidth, height: innerWidth > 760 ? 470 : 660 }; });
    shots.push({ label, width: wide ? 1360 : 390, data: await tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64', clip, captureBeyondViewport: true }) });
    await tab.close();
  }
  await sheet(path.join(EVIDENCE, `${id}-grid-thread.webp`), shots, 1, 500_000);
}

const factsAt = (page) => (id, html, bad) => realFacts(id, { ...realState(page), html }, bad);
const longAt = (page, more) => (id, html, bad) => realLong(id, { ...realState(page), html, ...more }, bad);
const realRow = (size) => (id, html, bad) => sheetPass(id, { ...REAL_BOARD, panels: ['Shipped'], size, html }, bad);
const quietAt = (page) => (id, html, bad) => realQuiet(id, { ...realState(page), html }, bad);
const realFile = (o) => (id, html, bad, file) => realHost({ width: 390, height: 844, file, ...o }, bad);
const drawnAt = (page) => (id, html, bad) => chartsRead(id, { ...realState(page), level: 'still', size: '390x844', html }, bad);
const unitAt = (job, { state = 'B', size = '390x844', ...more } = {}) => (id, html, bad) => job(id, { ...UNIT_STATES[state], state, size, theme: 'light', html, ...more }, bad);
const UNIT_WIDE = { size: '1360x900' };
const sightAt = (more) => (id, html, bad) => unitsSight(id, { ...UNIT_STATES.B, size: '390x643', theme: 'light', level: 'quiet', html, ...more }, bad);
const unitFile = (o) => (id, html, bad, file) => unitsHost({ width: 390, height: 844, file, ...o }, bad);
/** Two neighbours with other states, near the middle. */
const SWAP = UNITS.findIndex((u, i) => i > 600 && u.state !== UNITS[i + 1].state);
/** One fault for each new check, as BREAKS is for the sheet. */
const REAL_BREAKS = [
  ['2', 'facts', 'a bar of the story with another number', [['<th scope="row">30 Nov</th><td class="num">311</td>', '<th scope="row">30 Nov</th><td class="num">301</td>']], factsAt('real-story'), 'real-story'],
  ['2', 'facts', 'a number of another row', [['<td class="num">127</td>', '<td class="num">41</td>']], factsAt('real-story'), 'real-story'],
  ['2', 'facts', 'a claim in other words', [['Half of the issues merge within 11.4 hours.', 'Most issues merge within 11.4 hours.']], factsAt('real-story'), 'real-story'],
  ['2', 'facts', 'one letter of a row title', [['Show the site icon on every', 'Show the site icon in every']], factsAt('real-work'), 'real-work'],
  ['2', 'facts', 'a limit that the book does not have', [['data-target="90"', 'data-target="95"']], factsAt('real-runbook'), 'real-runbook'],
  ['2', 'facts', 'a step that is gone', [['Coder turns that hung on HTTP 429 may need <code>connector cancel</code> afterwards.', '']], factsAt('real-runbook'), 'real-runbook'],
  ['2', 'facts', 'a meter that answers with the words of another page', [['if (!parts[1] && !meter.dataset.words) return;', '']], (id, html, bad) => realRead(id, { ...realState('real-story'), size: PHONE, theme: 'light', html }, bad), 'real-story'],
  ['3', 'integrity', 'the second line of the first chart 5% high', [["S(p.marks, 'path', { class: 'series-line', 'data-role': role, d: pathOf(pts, sw.step) });\n      if (sw.point !== 'none') {", "S(p.marks, 'path', { class: 'series-line', 'data-role': role, d: pathOf(k ? pts.map(([a, b]) => [a, b * 0.95]) : pts, sw.step) });\n      if (sw.point !== 'none') {"]], drawnAt('real-story'), 'real-story'],
  ['4', 'long-break', 'a title that breaks at any letter', [['</body>', '<style>.row-title { word-break: break-all !important; }</style></body>']], longAt('real-work'), 'real-work'],
  ['4', 'long-break', 'the long label in a narrow column', [['</body>', '<style>.spec > div { grid-template-columns: 30px 1fr !important; } .spec dt { overflow-wrap: anywhere; word-break: break-all; }</style></body>']], longAt('real-runbook'), 'real-runbook'],
  ['4', 'long-cut', 'a title on one line with its end cut', [['</body>', '<style>.row-title { display: block; white-space: nowrap !important; overflow: hidden !important; }</style></body>']], longAt('real-work', { longest: true }), 'real-work'],
  ['4', 'long-over', 'the facts of a row over its title', [['</body>', '<style>.row .row-facts { margin-top: -24px !important; }</style></body>']], longAt('real-work'), 'real-work'],
  ['4', 'long-over', 'a line of the fold over the line before, in the box that scrolls', [['</body>', '<style>.units li + li { margin-top: -30px !important; }</style></body>']], longAt('real-grid'), 'real-grid'],
  ['5', 'content', 'a sheet that keeps no facts', [['late.at(-1).append(body);', '']], realRow(PHONE), 'real-work'],
  ['5', 'first-frame', 'a first frame that is not the row', [['Math.ceil(r.top) - y', 'Math.ceil(r.top) - y + 12']], realRow(PHONE), 'real-work'],
  ['5', 'route', 'a route that starts at another stop', [["stop.setAttribute('aria-current', 'step');", '']], realRow(PHONE), 'real-work'],
  ['5', 'sheet-facts', 'a review finding that is gone', [['Active warnings can suppress the regional screening note', ''], ['The answer loses the explanation that screening is scoped to the activity region.', '']], (id, html, bad) => realSheet(id, { size: PHONE, html }, bad), 'real-work'],
  ['7', 'request', 'a picture from another address', [['</main>', '<img src="http://127.0.0.1:9/today.webp" alt=""></main>']], quietAt('real-story'), 'real-story'],
  ['7', 'request', 'a script that asks when a row opens', [['</body>', "<script>addEventListener('click', () => { fetch('http://127.0.0.1:9/issue').catch(() => {}); });</script></body>"]], quietAt('real-work'), 'real-work'],
  ['8', 'host', 'the file opens at Today on a phone', [['"start":"survey"', '"start":"today"', 'raw']], realFile(), 'frame'],
  ['8', 'host', 'the grid does not open on a wide window', [['"startWide":"ten"', '"startWide":"one"', 'raw']], realFile({ width: 1440, height: 900 }), 'frame'],
  ['8', 'host', 'a picture without its text', [['alt="${esc(p.alt)}"', 'alt=""', 'raw']], realFile(), 'frame'],
  ['8', 'host', 'a picture without its line', [['<p>${esc(p.line)}</p>', '', 'raw']], realFile(), 'frame'],
  ['8', 'host', 'a state that keeps the reading place', [['if ((data.pictures || data.others) && change.d && change.d !== state.d) toTop();', '', 'raw']], realFile(), 'frame'],
  ['8', 'host', 'a touch that does not work in a frame', [[LIFT, '']], realFile(), 'frame'],
  ['8', 'host', 'a row that opens no sheet in the sandboxed host', [['el.showModal();', '']], realFile({ sandbox: true }), 'artifact'],
  ['9.1', 'units-count', 'a square with the mark of another state', [['(it.state === state ? square(i)', "((i === 700 ? 'stopped' : it.state) === state ? square(i)"]], unitAt(unitsRead), 'real-grid'],
  ['9.1', 'units-count', 'a square that is missing', [['(it.state === state ? square(i)', '(it.state === state && i !== 700 ? square(i)']], unitAt(unitsRead), 'real-grid'],
  ['9.1', 'units-order', 'two squares in the other order', [['(it.state === state ? square(i)', `(it.state === state ? square(i === ${SWAP} ? i + 1 : i === ${SWAP + 1} ? i - 1 : i)`]], unitAt(unitsRead), 'real-grid'],
  ['9.1', 'units-count', 'a count in the key that differs from its squares', [["h('b', '', count)", "h('b', '', count - (state === 'review'))"]], unitAt(unitsRead), 'real-grid'],
  ['9.2', 'units-geometry', 'squares that are 1 px too wide', [['h${side}v${side}h${-side}z', 'h${side + 1}v${side}h${-side - 1}z']], unitAt(unitsRead), 'real-grid'],
  ['9.2', 'units-geometry', 'a grid that is too high', [["el.clientWidth < 600 ? 260 : 130", "el.clientWidth < 600 ? 330 : 130"]], unitAt(unitsRead), 'real-grid'],
  ['9.3', 'units-marks', 'a ring drawn as a full square', [['.unit { fill: var(--fill);', '.unit { fill: var(--unit);']], unitAt(unitsRead), 'real-grid'],
  ['9.3', 'units-marks', 'C with the hues of B', [['[data-units="open"] {', '[data-units="none"] {']], unitAt(unitsRead, { state: 'C' }), 'real-grid'],
  ['9.4', 'units-touch', 'a touch that answers with the square beside it', [['i = hold(x, end) * rows + hold(y, rows - 1);', 'i = hold(x, end) * rows + hold(y + 1, rows - 1);']], unitAt(unitsTouch), 'real-grid'],
  ['9.4', 'units-touch', 'a sideways drag that does nothing', [['if (touch.drag) nearest(e);', '']], unitAt(unitsTouch), 'real-grid'],
  ['9.4', 'units-touch', 'an answer that goes when the finger lifts', [['if (!stays) timer = ', 'timer = ']], unitAt(unitsTouch), 'real-grid'],
  ['9.4', 'units-height', 'an answer as high as its title', [['grid-template: 24px 44px 44px 44px / 1fr auto', 'grid-template: 24px auto 44px 44px / 1fr auto']], unitAt(unitsTouch), 'real-grid'],
  ['9.5', 'units-keys', 'Right goes on by one square', [['ArrowRight: rows, ArrowLeft', 'ArrowRight: 1, ArrowLeft']], unitAt(unitsKeys), 'real-grid'],
  ['9.6', 'units-key', 'a press on the key that fades the wrong state', [["toggleAttribute('data-off', only && state !== only)", "toggleAttribute('data-off', only && state === only)"]], unitAt(unitsKey), 'real-grid'],
  ['9.7', 'units-motion', 'a draw that ends 1 px off', [['[data-motion="plotted"] {', '[data-motion="plotted"] .chart-marks { translate: 1px 0; }\n[data-motion="plotted"] {']], unitAt(unitsMotion), 'real-grid'],
  ['9.7', 'units-motion', 'a draw of 1,500 ms', [["$('.chart-marks', svg), T.draw, t0, PEN)", "$('.chart-marks', svg), 1500, t0, PEN)"]], unitAt(unitsMotion), 'real-grid'],
  ['9.7', 'units-speed', 'a square that costs 60 ms', [['units.paint = () => {', 'units.paint = () => { for (const end = performance.now() + 60; performance.now() < end;);']], unitAt(unitsSpeed), 'real-grid'],
  ['9.8', 'units-plain', 'a line of the fold without its link', [['<a href="https://jomcgi.dev/factory/issues/HOME-1244" target="_blank" rel="noopener">HOME-1244</a>', 'HOME-1244']], unitAt(unitsPlain), 'real-grid'],
  ['9.8', 'units-plain', 'a line of the fold without its state', [['HOME-1244</a> <b>Shipped</b>', 'HOME-1244</a>']], unitAt(unitsPlain), 'real-grid'],
  ['9.8', 'units-plain', 'a fold as long as its list', [['.units ol { max-height: 420px; ', '.units ol { ']], unitAt(unitsPlain), 'real-grid'],
  ['9.8', 'units-plain', 'a line of the fold under 44 px', [['min-height: 44px; padding-block: 8px;', 'padding-block: 8px;']], unitAt(unitsPlain), 'real-grid'],
  ['9.8', 'units-plain', 'a link that does not fill its line', [['.units a::after { content: ""; position: absolute; inset: 0; }', '']], unitAt(unitsPlain), 'real-grid'],
  ['9.8', 'units-plain', 'an answer in print', [['.scroll-cue, .unit-answer, .unit-row { display: none; }', '.scroll-cue, .unit-row { display: none; }']], unitAt(unitsPlain), 'real-grid'],
  ['9.9', 'host', 'the round file opens at A', [['"start":"grid"', '"start":"bars"', 'raw']], unitFile(), 'frame7'],
  ['9.9', 'host', 'an entry that shows the page of A', [['data.others?.[d.pages?.[page.id]] ?? page;', 'page;', 'raw']], unitFile({ width: 1440, height: 900 }), 'frame7'],
  ['9.9', 'host', 'a state that keeps the reading place', [['if ((data.pictures || data.others) && change.d && change.d !== state.d) toTop();', '', 'raw']], unitFile(), 'frame7'],
  ['9.9', 'host', 'a page that still moves gives its place to the next page', [["state.v === 'one' && !item.past && !item.box", "state.v === 'one' && !item.box", 'raw']], unitFile(), 'frame7'],
  ['9.9', 'host', 'a touch that does not work in the sandboxed host', [[LIFT, '']], unitFile({ sandbox: true }), 'artifact7'],
  ['10.1', 'units-bound', 'a floor that does not hold', [['while (flow && pitch > 7)', 'while (flow && pitch > 3)']], unitAt(unitsBound, { state: 'D' }), 'real-grid'],
  ['10.1', 'units-bound', 'a grid that gets taller with its list', [['rows = Math.floor((sw.units + 1) / pitch);', 'rows = Math.floor((sw.units + 1 + last / 200) / pitch);']], unitAt(unitsBound, { state: 'B' }), 'real-grid'],
  ['10.1', 'units-bound', 'a grid that scrolls when it can be whole', [['* pitch - 1 > sw.units; while', '* pitch + 9 > sw.units; while']], unitAt(unitsBound, { state: 'B' }), 'real-grid'],
  ['10.3', 'units-flow', 'a grid that opens at its oldest end', [['go(room - (units.toEnd ?? 0));', 'go(0);']], unitAt(unitsFlow, { state: 'D' }), 'real-grid'],
  ['10.3', 'units-flow', 'a left key that does not follow the scroll', [['first.textContent = items[from * rows].key;', 'first.textContent ||= items[from * rows].key;']], unitAt(unitsFlow, { state: 'D' }), 'real-grid'],
  ['10.3', 'units-flow', 'Older does nothing', [['older.onclick = turn(1 - cols);', '']], unitAt(unitsFlow, { state: 'D' }), 'real-grid'],
  ['10.3', 'units-bound', 'a press on Older that goes over a column', [['older.onclick = turn(1 - cols);', 'older.onclick = turn(-1 - cols);']], unitAt(unitsBound, { state: 'D' }), 'real-grid'],
  ['10.3', 'units-flow', 'Newer stays on at the newest end', [['newer.disabled = to > end;', '']], unitAt(unitsFlow, { state: 'D' }), 'real-grid'],
  ['10.3', 'units-flow', 'buttons of 30 px', [['.unit-row .btn { padding: 0 8px; }', '.unit-row .btn { padding: 0 8px; height: 30px !important; min-height: 0 !important; }']], unitAt(unitsFlow, { state: 'D' }), 'real-grid'],
  ['10.4', 'units-pull', 'a tap that ignores the scroll place', [['(Math.max(v.left, Math.min(cx, v.right - 1)) - r.left) / pitch', '(Math.max(v.left, Math.min(cx, v.right - 1)) - v.left) / pitch']], unitAt(unitsPull, { state: 'D' }), 'real-grid'],
  ['10.4', 'units-pull', 'a slide that reads in the grid that scrolls', [['touch.drag = !units?.keep;', 'touch.drag = true;']], unitAt(unitsPull, { state: 'D' }), 'real-grid'],
  ['10.4', 'units-pull', 'a grid that a finger cannot pull', [['.unit-view { overflow: auto hidden;', '.unit-view { overflow: hidden;']], unitAt(unitsPull, { state: 'D' }), 'real-grid'],
  ['10.4', 'units-pull', 'a ring that the edge of the view cuts', [["nearest(e, stays); units?.keep?.(at, 'auto'); letGo();", 'nearest(e, stays); letGo();']], unitAt(unitsPull, { state: 'D' }), 'real-grid'],
  ['10.5', 'units-keys', 'a square that a key takes out of the view', [['units?.keep?.(to);', '']], unitAt(unitsKeys, { state: 'D' }), 'real-grid'],
  ['10.7', 'units-motion', 'a draw of the whole list, not of the part in view', [["svg.closest('.unit-view') ?? ", '']], unitAt(unitsMotion, { state: 'D' }), 'real-grid'],
  ['10.8', 'units-sight', 'an answer that stays out of sight', [['if (by) scrollBy(', 'if (!by) scrollBy(']], sightAt(), 'real-grid'],
  ['10.8', 'units-sight', 'a page that moves with the answer in view', [['Math.max(0, Math.ceil(bottom - innerHeight))', 'Math.ceil(bottom - innerHeight)']], sightAt(), 'real-grid'],
  ['10.8', 'units-sight', 'a page that moves under a finger', [['if (at === null || touch) return;', 'if (at === null) return;'], ['if (touch.drag) nearest(e);', 'if (touch.drag) { nearest(e); see(); }']], sightAt(), 'real-grid'],
  ['10.8', 'units-sight', 'a smooth move with reduced motion', [["behavior: rank > 1 ? 'smooth' : 'instant'", "behavior: 'smooth'"]], sightAt({ features: REDUCED }), 'real-grid'],
  ['10.9', 'units-plain', 'a grid that is cut in print', [['.unit-view, .unit-view > svg { width: 100% !important;', '.unit-view, .unit-view > svg { width: auto;']], unitAt(unitsPlain, { state: 'D' }), 'real-grid'],
  ['10.9', 'units-plain', 'the buttons in print', [['.scroll-cue, .unit-answer, .unit-row { display: none; }', '.scroll-cue, .unit-answer { display: none; }']], unitAt(unitsPlain, { state: 'D' }), 'real-grid'],
  ['10.10', 'units-load', 'a scroll that costs 60 ms', [['view.onscroll = () => {', 'view.onscroll = () => { for (const end = performance.now() + 60; performance.now() < end;);']], (id, html, bad) => unitsLoad(id, { ...UNIT_STATES.D, size: '390x844', level: 'quiet', html }, bad), 'real-grid'],
  ['10.11', 'host', 'the round file opens at D', [['"start":"grid"', '"start":"dense"', 'raw']], unitFile(), 'frame7'],
  ['10.11', 'host', 'first screens that are too narrow', [['"gap":10', '"gap":24', 'raw']], unitFile({ width: 1280, height: 720 }), 'frame7'],
  ['11.1', 'units-hold', 'a mouse that moves the answer while a square is held', [['return held || nearest(e);', 'return nearest(e);']], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.1', 'units-hold', 'a link in the answer that goes to the square under the mouse', [['if (!finger(e)) return held || nearest(e);', "if (!finger(e) && held) $('a', stays).href = $('a', units.items[where(e)].li).href; if (!finger(e)) return held || nearest(e);"]], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.1', 'units-hold', 'a peek that stays after the mouse leaves', [["on('pointerleave', (e) => { if (!finger(e) && !held) leave(); });", '']], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.1', 'units-release', 'a control to release of 40 px', [['.unit-clear { grid-area: 1 / 2;', '.unit-clear { height: 40px; min-height: 0 !important; grid-area: 1 / 2;']], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.1', 'units-release', 'a click on the held square that does nothing', [['if (held && !drag && where(e) === at) return leave();', '']], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.1', 'units-release', 'an Escape that does nothing', [["if (key === 'Escape' && at !== null) { e.preventDefault(); leave(); }", ''], ["hear(document, 'keydown', (e) => { if (e.key === 'Escape' && at !== null) press(e); });", '']], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.1', 'units-release', 'a control that loses the focus', [['area.focus({ preventScroll: true });', '']], unitAt(unitsMouse, UNIT_WIDE), 'real-grid'],
  ['11.2', 'units-release', 'a tap outside that does nothing', [["hear(document, 'pointerup', (e) => { if (!owner.contains(e.target)) leave(); }, true);", '']], unitAt(unitsTap), 'real-grid'],
  ['11.3', 'units-links', 'a ring on a square with no link', [["put('ring', (held ? all : near)", "put('ring', [...(held ? all : near), now + 3]"]], unitAt(unitsThread), 'real-grid'],
  ['11.3', 'units-links', 'a link that is read in one direction only', [['links.add(to) && items[to].links.add(i)', 'links.add(to)']], unitAt(unitsThread), 'real-grid'],
  ['11.3', 'units-links', 'a line of the list that lacks a link', [['data-links="HOME-879 HOME-898 HOME-904 HOME-907"', 'data-links="HOME-879 HOME-898 HOME-904"']], unitAt(unitsThread), 'real-grid'],
  ['11.4', 'units-lines', 'a line that ends in the wrong square', [["put('line', `M${mid(now)}L${mid(i)}`)", "put('line', `M${mid(now)}L${mid(i + 1)}`)"]], unitAt(unitsThread), 'real-grid'],
  ['11.4', 'units-lines', 'a line that goes over its rings', [['.unit-now, .unit-ring, .unit-line { fill: var(--chart-paper, var(--ground));', '.unit-now, .unit-ring, .unit-line { fill: none;']], unitAt(unitsThread), 'real-grid'],
  ['11.5', 'units-focus', 'a fade in a peek', [["toggleAttribute('data-thread', held && near.length > 0)", "toggleAttribute('data-thread', near.length > 0)"]], unitAt(unitsThread), 'real-grid'],
  ['11.5', 'units-focus', 'a fade for an item with no link', [["toggleAttribute('data-thread', held && near.length > 0)", "toggleAttribute('data-thread', !!held)"]], unitAt(unitsThread), 'real-grid'],
  ['11.5', 'units-focus', 'no fade for an item whose one link is the first item', [["toggleAttribute('data-thread', held && near.length > 0)", "toggleAttribute('data-thread', held && !!near[0])"]], unitAt(unitsThread), 'real-grid'],
  ['11.5', 'units-focus', 'a figure that differs from rest after a release', [['      p.front.replaceChildren();\n', "      p.front.replaceChildren();\n      if (now < 0 && units.was) S(p.front, 'path', { d: square(5, -1, pitch) });\n      units.was = now >= 0;\n"]], unitAt(unitsThread), 'real-grid'],
  ['11.6', 'units-height', 'an answer place that grows with the row', [['grid-template: 24px 44px 44px 44px / 1fr auto', 'grid-template: 24px 44px 44px auto / 1fr auto']], unitAt(unitsThread), 'real-grid'],
  ['11.6', 'units-row', 'a row that wraps', [['.unit-links { position: relative; display: flex;', '.unit-links { position: relative; display: flex; flex-wrap: wrap;']], unitAt(unitsThread), 'real-grid'],
  ['11.6', 'units-row', 'a press in the row that leaves its square out of view', [['units?.keep?.(to);', '']], unitAt(unitsThread, { state: 'D' }), 'real-grid'],
  ['11.7', 'units-bound', 'a plot that draws forty lines', [['.slice(0, 12)', '']], unitAt(unitsForty), 'real-grid'],
  ['11.7', 'units-bound', 'an answer that does not say what the plot leaves out', [['n > 12 ? `12 of ${n} linked` : \'\'', "''"]], unitAt(unitsForty), 'real-grid'],
  ['11.9', 'units-moves', 'lines that draw at Still', [['if (held && rank > 1) {', 'if (held) {']], unitAt(unitsHeld, { level: 'still' }), 'real-grid'],
  ['11.9', 'units-moves', 'lines that take 600 ms', [['strokeDashoffset: [1, 0] }, 240)', 'strokeDashoffset: [1, 0] }, 600)']], unitAt(unitsHeld), 'real-grid'],
  ['11.9', 'units-moves', 'old lines that stay after a release', [['() => old.forEach((el) => el.remove())', '() => {}']], unitAt(unitsHeld, { level: 'quiet' }), 'real-grid'],
  ['11.10', 'units-contrast', 'a thread in the grey of the hollow squares', [['.unit-line { fill: var(--chart-paper, var(--ground)); stroke: var(--ink); }', '.unit-line { fill: var(--chart-paper, var(--ground)); stroke: var(--line); }']], unitAt(unitsThread), 'real-grid'],
  ['11.12', 'units-plain', 'a fade in print', [['.unit[data-off], [data-thread] { opacity: 1; transition: none !important; }', '.unit[data-off] { opacity: 1; }']], unitAt(unitsPlain), 'real-grid'],
  ['11.13', 'host', 'a cross that does nothing in a frame', [["hear(stays, 'click', (e) => press(e.target.closest('button')));", '']], unitFile(), 'frame7'],
  ['11.13', 'host', 'the same in the sandboxed host', [["hear(stays, 'click', (e) => press(e.target.closest('button')));", '']], unitFile({ sandbox: true }), 'artifact7'],
];

/* ---- Data states ------------------------------------------------------- */

const ROUND8 = JSON.parse(await readFile(path.join(ROOT, 'round8.json'), 'utf8').catch(() => '{}'));
const CASES = JSON.parse(await readFile(path.join(ROOT, 'cases.json'), 'utf8').catch(() => '{}'));
const FILL_LEVELS = ['still', 'quiet', 'plotted', 'lively'];
/** When the data of each part comes, in ms, in one case. */
const plan = (page, name) => Object.fromEntries(Object.entries(CASES[page].cases[name].parts).map(([part, [step]]) => [part, step.after ?? 0]));

/** Runs before the page. It reads the parts as a reader sees them. */
function stateTools() {
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];
  const ctx = Object.assign(document.createElement('canvas'), { width: 1, height: 1 }).getContext('2d', { willReadFrequently: true });
  const rgb = (css) => { ctx.clearRect(0, 0, 1, 1); ctx.fillStyle = css; ctx.fillRect(0, 0, 1, 1); return [...ctx.getImageData(0, 0, 1, 1).data]; };
  const lum = (c) => c.slice(0, 3).map((v) => (v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4).reduce((s, v, i) => s + v * [0.2126, 0.7152, 0.0722][i], 0);
  const ratio = (a, b) => { const [x, y] = [lum(rgb(a)), lum(rgb(b))].sort((m, n) => n - m); return (x + 0.05) / (y + 0.05); };
  const ground = (el) => { for (let e = el; e; e = e.parentElement) { const css = getComputedStyle(e).backgroundColor; if (rgb(css)[3] > 252) return css; } return 'white'; };
  const shown = (el) => !!el && el.checkVisibility({ visibilityProperty: true, opacityProperty: true });
  /** The words that a sighted reader gets. */
  const seen = (el) => { const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT), out = []; while (walk.nextNode()) if (!walk.currentNode.parentElement.closest('.vh') && shown(walk.currentNode.parentElement)) out.push(walk.currentNode.data); return out.join(' ').replace(/\s+/g, ' ').trim(); };
  const tone = (name) => { const probe = document.body.appendChild(document.createElement('i')); probe.style.color = `var(--${name})`; const css = getComputedStyle(probe).color; probe.remove(); return rgb(css).join(); };
  /** The mark before the words: its colour, or null. */
  const mark = (el) => {
    const own = el.matches('.sync-mark'), cs = getComputedStyle(el, own ? null : '::before');
    if ((!own && cs.content === 'none') || cs.display === 'none' || !shown(el)) return null;
    const css = parseFloat(cs.borderTopWidth) ? cs.borderTopColor : cs.backgroundColor;
    return { rgb: rgb(css).join(), shape: cs.maskImage === 'none' ? cs.borderRadius : cs.maskImage.slice(0, 400), ratio: ratio(css, ground(own ? el.parentElement : el)), loops: el.getAnimations({ subtree: true }).some((a) => a.effect.getComputedTiming().iterations === Infinity) };
  };
  const places = () => $$('.load, time + .state, [data-state].state:not(.row *, .meta *, [data-part] *)');
  const read = () => Object.fromEntries([...new Set($$('[data-part]').map((e) => e.dataset.part))].map((name) => {
    const boxes = $$(`[data-part="${name}"]`), place = boxes.map((b) => b.querySelector('.load')).find(Boolean);
    const fail = boxes.map((b) => b.querySelector('.fail')).find(Boolean), btn = fail?.querySelector('button'), r = btn?.getBoundingClientRect();
    return [name, {
      load: boxes.map((b) => b.dataset.load ?? '').join(), busy: boxes.every((b) => b.ariaBusy === 'true'), idle: boxes.every((b) => b.ariaBusy !== 'true'), places: boxes.flatMap((b) => $$('.load', b)).length,
      state: place?.dataset.state ?? '', words: place ? seen(place) : '', voice: place?.textContent ?? '', mark: place ? mark(place) : null, role: place?.role, inside: !!place && place.getBoundingClientRect().bottom > 0 && place.getBoundingClientRect().top < innerHeight,
      one: place ? place.getClientRects().length === 1 && place.scrollWidth <= place.clientWidth + 1 : false,
      cause: fail ? seen(fail.querySelector('p')) : '', button: btn ? { name: btn.textContent, voice: btn.ariaLabel ?? '', width: r.width, height: r.height } : null,
      blank: boxes.flatMap((b) => $$('.value, .count', b)).some((e) => getComputedStyle(e, '::after').content !== 'none'),
    }];
  }));
  const sync = () => { const el = document.querySelector('.sync'), r = el.getBoundingClientRect(); return { words: seen(el), left: r.left, top: r.top, right: r.right, bottom: r.bottom, wide: document.documentElement.clientWidth, whole: el.scrollWidth <= el.clientWidth + 1, mark: mark(el.querySelector('.sync-mark')) }; };
  const warned = () => { const warn = tone('warn'); return [...$$('.load, time + .state'), ...$$('.sync-mark')].filter((e) => mark(e)?.rgb === warn).map((e) => e.className); };
  /** The box of each block in the layout, without its moves. At Still it is the
      exact box. A move makes its element an offset parent, and the sum of the
      offsets can then differ by one pixel of rounding. */
  const boxes = (exact) => {
    const at = (el) => { if (exact) { const r = el.getBoundingClientRect(); return [r.left, r.top + scrollY, r.width, r.height].map((v) => +v.toFixed(2)); } let x = 0, y = 0; for (let e = el; e; e = e.offsetParent) { x += e.offsetLeft; y += e.offsetTop; } return [x, y, el.offsetWidth, el.offsetHeight]; };
    const list = document.querySelector('[data-tabs][data-part]'), after = (el) => !!list && (list.contains(el) || !!(list.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING));
    const kinds = '.hero, .lede, .section-head, .live-head, [data-part], .claim, .chart, .chart-plot, .meter-cells, .meter-label, .stat, .source, .tabs, .filterbar, .readout, .foot';
    return $$(kinds).map((el, i) => ({ key: `${i} ${el.className || el.tagName}${el.dataset.part ? ` of ${el.dataset.part}` : ''}`, box: at(el).join(), under: after(el) && !el.matches('.tabs, .filterbar, .readout, [data-tabs]') }));
  };
  let shift = 0;
  try { new PerformanceObserver((l) => { for (const e of l.getEntries()) shift += e.value; }).observe({ type: 'layout-shift', buffered: true }); } catch { /* not here */ }
  window.states = { $$, read, sync, warned, boxes, shown, seen, mark, tone, ratio, ground, places, shift: () => shift };
}

const stateUrl = (id, o) => `${o.html ?? pathToFileURL(path.join(ROOT, 'dist', `${id}-${o.page ?? 'states-console'}.html`))}?${new URLSearchParams({ motion: o.level ?? 'still', theme: o.theme ?? 'light', ...(o.case ? { case: o.case } : {}), ...o.query })}`;
/** Opens a page with a clock that the check turns, or with the clock of the device. */
async function openState(id, o) {
  const tab = await browser.newPage(), errors = [];
  tab.on('pageerror', (e) => errors.push(String(e)));
  tab.on('request', (r) => { if (/^https?:/.test(r.url())) errors.push(`a request to ${r.url()}`); });
  await tab.setViewport({ deviceScaleFactor: 1, ...VIEWPORTS[o.size ?? 390] });
  await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: o.theme ?? 'light' }, ...(o.features ?? [])]);
  if (o.script === false) await tab.setJavaScriptEnabled(false);
  else {
    if (!o.real) await tab.evaluateOnNewDocument(clockwork);
    await tab.evaluateOnNewDocument(stateTools);
  }
  await tab.goto(stateUrl(id, o), { waitUntil: 'load' });
  if (o.script !== false) await tab.waitForFunction(() => !document.documentElement.dataset.fonts, { polling: 20 });
  const run = (ms, step) => tab.evaluate((t, s) => window.clockwork.run(t, s), ms, step);
  return { tab, errors, run, to: (ms, step = 50) => tab.evaluate((t, s) => window.clockwork.run(t - window.clockwork.now, s), ms, step), read: () => tab.evaluate(() => window.states.read()) };
}
const closeState = async ({ tab, errors }, bad) => { errors.forEach((e) => bad('script', e)); await tab.close(); };
/** The whole page, with no focus and no pointer on it. */
async function restPicture(tab) {
  await tab.mouse.move(0, 0);
  await tab.evaluate(() => { document.activeElement?.blur(); scrollTo({ top: 0, behavior: 'instant' }); });
  await sleep(120);
  return full(tab);
}
const freshPage = {};
/** The page with no case, at Still. */
async function freshPicture(id, o) {
  const key = [o.page, o.size, o.theme].join();
  if (!freshPage[key]) {
    const s = await openState(id, { page: o.page, size: o.size, theme: o.theme, level: 'still', case: 'none' });
    await s.run(1200, 100);
    freshPage[key] = await restPicture(s.tab);
    await s.tab.close();
  }
  return freshPage[key];
}
async function sameEnd(id, s, o, bad) {
  const was = await freshPicture(id, o), is = await restPicture(s.tab), diff = await pixels(was, is);
  if (!diff.count && !diff.size) return;
  bad('state-end', `${diff.count} pixels differ from the fresh page ${diff.size ?? ''}`);
  // SHOWCASE_SHOTS=<folder> keeps the two pictures of a difference.
  if (process.env.SHOWCASE_SHOTS) for (const [name, data] of [['fresh', was], ['end', is]]) await writeFile(path.join(process.env.SHOWCASE_SHOTS, `state-end-${o.size}-${o.theme}-${o.level}-${name}.png`), Buffer.from(data, 'base64'));
}

/** Checks 1 to 4, and 12: a page fills, and each step of its clock is read. */
async function statesFill(id, o, bad) {
  const page = o.page ?? 'states-console', times = plan(page, 'loads'), s = await openState(id, { ...o, page, case: 'loads' }), { tab } = s;
  const last = Math.max(...Object.values(times));
  const exact = o.level === 'still';
  const first = await tab.evaluate((ex) => { const all = window.states.boxes(ex); window.film = []; window.clockwork.each = (now) => window.film.push({ now, boxes: window.states.boxes(ex), read: window.states.read(), text: window.states.$$('[data-part] :is(.value, .claim)').map((e) => e.textContent) }); return { boxes: all, read: window.states.read() }; }, exact);
  for (const [part, p] of Object.entries(first.read)) if (!/loading/.test(p.load)) bad('state-words', `${part} does not wait in the first picture`);
  await s.to(last + 1400, 10);
  const got = await tab.evaluate((starts, room) => {
    const out = { moved: {}, under: {}, flash: [], quiet: {}, idle: {}, came: {}, shift: window.states.shift() };
    const home = Object.fromEntries(starts.map((b) => [b.key, b.box]));
    for (const { now, boxes, read } of window.film) {
      for (const b of boxes) if (b.box !== home[b.key] && (!room || b.box.split(',').some((v, i) => Math.abs(v - home[b.key].split(',')[i]) > room))) { if (b.under) (out.under[b.key] ??= new Set([home[b.key]])).add(b.box); else out.moved[b.key] ??= `${home[b.key]} to ${b.box} at ${now} ms`; }
      for (const [part, p] of Object.entries(read)) {
        const waits = /loading/.test(p.load), says = /Loading/.test(p.voice) && p.state === 'loading' && (!p.inside || (p.words && p.mark));
        if (says) out.came[part] ??= now;
        if (waits && !p.busy) out.quiet[part] ??= now;
        if (!waits) { out.idle[part] ??= now; if (!p.idle) out.quiet[part] ??= now; }
      }
    }
    out.under = Object.fromEntries(Object.entries(out.under).map(([k, v]) => [k, v.size - 1]));
    return out;
  }, first.boxes, exact ? 0 : 1);
  for (const [key, how] of Object.entries(got.moved)) bad('state-place', `${key} goes from ${how}`);
  for (const [key, n] of Object.entries(got.under)) if (n > 1) bad('state-place', `${key} under the list moves ${n} times`);
  if (got.shift) bad('state-place', `the layout shift of the first screen is ${got.shift.toFixed(4)}`);
  for (const [part, at] of Object.entries(times)) {
    const came = got.came[part];
    if (at < 400 && came !== undefined) bad('state-flash', `${part} says Loading at ${came} ms, and its data comes at ${at} ms`);
    if (at > 450 && !(came <= 450)) bad('state-words', `${part} says Loading at ${came} ms`);
    if (at > 450 && came < 390) bad('state-flash', `${part} says Loading at ${came} ms`);
    if (got.quiet[part] !== undefined) bad('state-words', `${part} has the wrong aria-busy at ${got.quiet[part]} ms`);
    if (Math.abs(got.idle[part] - at) > 20) bad('state-words', `${part} has its data at ${got.idle[part]} ms, not ${at}`);
  }
  await tab.evaluate(async () => { window.clockwork.each = null; for (let y = 0; y < document.documentElement.scrollHeight; y += 400) { scrollTo({ top: y, behavior: 'instant' }); await window.clockwork.run(120, 40); } await window.clockwork.run(3000, 50); });
  await sameEnd(id, s, { ...o, page }, bad);
  await closeState(s, bad);
  return `${Object.keys(times).length} parts`;
}

/** Check 12: each chart of the report draws when its data comes. */
async function statesDraw(id, o, bad) {
  const times = plan('states-report', 'loads'), drawn = [];
  for (const [part, at] of Object.entries(times)) {
    const s = await openState(id, { ...o, page: 'states-report', case: 'loads', level: 'plotted' }), { tab } = s;
    await tab.evaluate((name) => document.querySelector(`[data-part="${name}"]`).scrollIntoView({ block: 'center', behavior: 'instant' }), part);
    await sleep(80);
    await s.to(at - 10, 50);
    const moves = () => tab.evaluate((name) => { const box = document.querySelector(`[data-part="${name}"]`); return { draws: document.getAnimations().filter((a) => a.playState !== 'finished' && box.contains(a.effect.target) && a.effect.target.closest('.chart') && !a.effect.target.matches('.load, .load *, .point')).length, last: document.getAnimations().filter((a) => a.playState !== 'finished' && box.contains(a.effect.target) && a.effect.target.matches('.point')).length, text: window.states.$$('.value', box).map((e) => window.states.seen(e)).join('|'), claim: +getComputedStyle(box).getPropertyValue('--data'), late: document.getAnimations().filter((a) => a.playState !== 'finished').map((a) => a.effect.target).filter((e) => box.contains(e) && e.matches('text') && e.textContent.trim()).map((e) => e.textContent.trim()) }; }, part);
    if ((await moves()).draws) bad('state-draw', `${part} draws before its data`);
    await s.to(at + 16, 16);
    const start = await moves();
    await s.to(at + 350, 10);
    const read = await moves();
    if (read.claim < 1 || read.late.length) bad('state-draw', `the text of ${part} is not whole after 350 ms: ${read.late.join(', ')}`);
    await s.to(at + 712, 10);
    const later = await moves();
    await s.to(at + 870, 10);
    // The last point of a line lands when the pen is there, in 160 ms more.
    if ((await moves()).last) bad('state-draw', `a point of ${part} still moves 870 ms after its data`);
    await s.to(at + 1000, 10);
    const end = await moves();
    await s.to(at + 2500, 50);
    const rest = await moves();
    if (part === 'numbers') { if (end.text !== rest.text) bad('state-draw', `the numbers say ${end.text} after 1 s, and ${rest.text} at rest`); }
    else {
      if (!start.draws) bad('state-draw', `${part} starts no draw in the frame after its data`);
      if (later.draws) bad('state-draw', `${part} still draws 700 ms after its data`);
      drawn.push(part);
    }
    await closeState(s, bad);
  }
  return `${drawn.length} charts`;
}

/** A state place that is empty moves nothing: each box has the place across and the size
    of the page with no parts. Only a source line can be a line longer, for the room of the place. */
async function statesFresh(id, o, bad) {
  const file = path.join(ROOT, 'dist', `${id}-${o.page}.html`), plain = path.join(tmpdir(), `showcase-fresh-${process.pid}.html`);
  await writeFile(plain, (await readFile(o.html ? fileURLToPath(o.html) : file, 'utf8')).replace(/ data-part="[a-z]+"/g, ''));
  const boxes = async (html) => {
    const s = await openState(id, { ...o, level: 'still', html, case: 'none' });
    await s.run(1200, 100);
    const all = await s.tab.evaluate(() => {
      document.querySelectorAll('.why').forEach((e) => e.remove());
      return [...document.querySelectorAll('main *')].filter((e) => !e.closest('svg, .load, .source') && e.getClientRects().length).map((e) => {
        const r = e.getBoundingClientRect(), round = (n) => Math.round(n * 2) / 2;
        return `${e.tagName.toLowerCase()}.${e.classList[0] ?? ''} "${e.textContent.trim().slice(0, 20)}" at ${round(r.left)}, ${round(r.width)} wide${e.querySelector('.source') ? '' : `, ${round(r.height)} high`}`;
      });
    });
    await closeState(s, bad);
    return all;
  };
  const without = await boxes(String(pathToFileURL(plain))), ours = await boxes(o.html), off = ours.filter((b, i) => b !== without[i]);
  if (ours.length !== without.length || off.length) bad('state-fresh', `${off.length} boxes differ from the page with no parts: ${off[0]}, and there ${without[ours.indexOf(off[0])]}`);
  await rm(plain, { force: true });
}

/** Check 5. */
async function statesLimit(id, o, bad) {
  const s = await openState(id, { ...o, case: 'silent' });
  await s.to(9950, 50);
  if (!/loading/.test((await s.read()).trend.load)) bad('state-limit', 'the load ends before 10 s');
  await s.to(10100, 50);
  const { trend } = await s.read();
  if (trend.words !== 'Did not load' || trend.cause !== 'No answer in 10 s.') bad('state-limit', `at 10 s the part says "${trend.words}" and "${trend.cause}"`);
  await closeState(s, bad);
}

/** The pictures of each plot and each row, as drawn. */
async function dataPictures(tab) {
  const clips = await tab.evaluate(() => { scrollTo({ top: 0, behavior: 'instant' }); return ['.lede', '.meter-cells', '.stats', '.chart-plot', '[role=tabpanel]:not([hidden]) ul, [role=tabpanel]:not([hidden]) .rows', '.actlog'].map((sel) => { const r = document.querySelector(sel).getBoundingClientRect(); return { sel, clip: { x: Math.floor(r.left), y: Math.floor(r.top + scrollY), width: Math.ceil(r.width), height: Math.ceil(r.height) } }; }); });
  await sleep(120);
  const out = {};
  for (const { sel, clip } of clips) out[sel] = await tab.screenshot({ type: 'png', encoding: 'base64', clip, captureBeyondViewport: true });
  return out;
}
async function dataStays(id, s, o, bad) {
  const f = await openState(id, { size: o.size, theme: o.theme, level: 'still', case: 'none' });
  await f.run(1000, 100);
  const [was, is] = [await dataPictures(f.tab), await dataPictures(s.tab)];
  await f.tab.close();
  for (const sel of Object.keys(was)) { const diff = await pixels(was[sel], is[sel]); if (diff.count || diff.size) bad('state-stays', `${sel} differs from the fresh page by ${diff.count} pixels ${diff.size ?? ''}`); }
}

/** Checks 6 and 7. */
async function statesLate(id, o, bad) {
  const s = await openState(id, { ...o, case: 'late' }), warn = await s.tab.evaluate(() => window.states.tone('warn'));
  const look = async (minutes) => {
    const all = await s.read(), { work } = all;
    if (work.words !== `${minutes} min old` || work.voice !== `${minutes} min old, last update 09:08`) bad('state-late', `the part says "${work.voice}", and its data is ${minutes} min old`);
    if (work.state !== 'blocked' || work.mark?.rgb !== warn) bad('state-late', `the mark is ${JSON.stringify(work.mark)}`);
    if (work.load.split(',')[0] !== 'late' || work.role !== 'status' || !work.one) bad('state-late', `the state is "${work.load}", its role ${work.role}`);
    for (const [name, p] of Object.entries(all)) if (name !== 'work' && (p.words || p.mark || p.load.replaceAll(',', ''))) bad('state-late', `${name} is fresh and says "${p.words}"`);
    const marks = await s.tab.evaluate(() => window.states.warned());
    if (marks.length !== 1) bad('state-late', `${marks.length} marks have the warn colour`);
  };
  await s.to(1200, 50);
  await look(12);
  if (!o.quick) await dataStays(id, s, o, bad);
  await s.to(61_000, 500);
  await look(13);
  await closeState(s, bad);
}

/** Checks 6 and 8. */
async function statesOffline(id, o, bad) {
  const s = await openState(id, { ...o, case: 'offline' }), { tab } = s;
  await s.to(1200, 50);
  const all = await s.read(), home = await tab.evaluate(() => window.states.sync()), marks = await tab.evaluate(() => window.states.warned());
  if (!/^Offline since 09:08, nothing waits$/.test(home.words)) bad('state-offline', `the line says "${home.words}"`);
  for (const [name, p] of Object.entries(all)) if (p.words !== '12 min old' || p.mark || p.load.includes('late')) bad('state-offline', `${name} says "${p.words}" with ${p.mark ? 'a' : 'no'} mark`);
  if (marks.length !== 1 || !/sync/.test(marks[0])) bad('state-offline', `the warn colour is on ${marks.join(', ') || 'nothing'}`);
  await dataStays(id, s, o, bad);
  await tab.evaluate(() => { const r = document.querySelector('.live').getBoundingClientRect(); scrollTo({ top: r.top + scrollY + r.height / 2 - innerHeight / 2, behavior: 'instant' }); });
  await sleep(150);
  const line = await tab.evaluate(() => window.states.sync());
  if (Math.abs(line.top) > 0.5 || line.left > 0.5 || line.right < line.wide - 0.5 || line.bottom - line.top > 40.5 || !line.whole || line.words !== home.words) bad('state-offline', `in the middle of the section the line is at ${Math.round(line.top)} to ${Math.round(line.bottom)} px, "${line.words}"`);
  // A control that gets the focus stands clear of the line, also upward.
  const covered = await tab.evaluate(async () => {
    const out = [], all = window.states.$$('.live :is(button, input, summary, a)').filter((e) => window.states.shown(e) && !e.closest('.sync')).reverse();
    for (const e of all) {
      e.focus();
      e.scrollIntoView({ block: 'nearest', behavior: 'instant' });
      await new Promise((r) => { requestAnimationFrame(() => requestAnimationFrame(r)); });
      const r = (e.closest('label') ?? e).getBoundingClientRect(), l = document.querySelector('.sync').getBoundingClientRect();
      if (document.querySelector('[data-pin]') && r.top < l.bottom - 0.5 && r.bottom > l.top) out.push(`${e.tagName} ${e.textContent.trim().slice(0, 20)} at ${Math.round(r.top)}`);
    }
    return out;
  });
  if (covered.length) bad('state-offline', `the line covers ${covered[0]} and ${covered.length - 1} more`);
  // Back: the line says Live at the top edge, and goes to its place 2 s later.
  await tab.evaluate(() => { document.activeElement.blur(); const r = document.querySelector('.live').getBoundingClientRect(); scrollTo({ top: r.top + scrollY + r.height / 2 - innerHeight / 2, behavior: 'instant' }); });
  await sleep(150);
  await tab.evaluate(() => window.Pieces.setConnection('live'));
  await s.run(1000, 25);
  const said = await tab.evaluate(() => ({ ...window.states.sync(), pin: !!document.querySelector('[data-pin]') }));
  if (!said.pin || !/^Live/.test(said.words) || Math.abs(said.top) > 0.5) bad('state-offline', `1 s after the connection is back the line says "${said.words}" at ${Math.round(said.top)} px${said.pin ? '' : ', not at the top edge'}`);
  await s.run(1500, 25);
  const back = await tab.evaluate(() => { const pin = !!document.querySelector('[data-pin]'); scrollTo({ top: 0, behavior: 'instant' }); return { ...window.states.sync(), pin }; });
  if (back.pin || !/^Live/.test(back.words) || Math.abs(back.top - home.top) > 0.5) bad('state-offline', `2.5 s after the connection is back the line ${back.pin ? 'is still at the top edge and ' : ''}says "${back.words}" at ${back.top} px, not ${home.top}`);
  await sameEnd(id, s, o, bad);
  await closeState(s, bad);
}

/** Check 9, and 2 for the page that failed. */
async function statesFailed(id, o, bad) {
  const s = await openState(id, { ...o, case: 'failed' }), { tab } = s, badTone = await tab.evaluate(() => window.states.tone('bad'));
  await s.to(1500, 25);
  const says = (name, p, words) => {
    if (p.words !== words || p.state !== 'failed' || p.mark?.rgb !== badTone || !p.one) bad('state-failed', `${name} says "${p.words}" with the mark ${JSON.stringify(p.mark)}`);
    if (!/\S+ \S+.*\.$/.test(p.cause)) bad('state-failed', `${name} gives the cause "${p.cause}"`);
    if (p.button?.name !== 'Try again' || p.button.height < 43.9 || p.button.width < 43.9) bad('state-failed', `the button of ${name} is ${JSON.stringify(p.button)}`);
    else if (p.button.voice.length < 'Try again: '.length + 3) bad('state-failed', `the button of ${name} has the name "${p.button.voice}"`);
  };
  /** A press, and the form in the frame that comes next. */
  const press = async (name) => {
    const at = await tab.evaluate((n) => {
      const btn = document.querySelector(`[data-part="${n}"] .fail button`);
      btn.scrollIntoView({ block: 'center', behavior: 'instant' });
      btn.addEventListener('click', () => requestAnimationFrame(() => { window.pressed = { ...window.states.read()[n], focus: document.activeElement?.closest('[data-part]')?.dataset.part ?? document.activeElement?.tagName }; }), { capture: true, once: true });
      const r = btn.getBoundingClientRect();
      return [r.left + r.width / 2, r.top + r.height / 2];
    }, name);
    await sleep(80);
    if (VIEWPORTS[o.size ?? 390].hasTouch) await tab.touchscreen.tap(...at); else await tab.mouse.click(...at);
    await sleep(80);
    const got = await tab.evaluate(() => window.pressed);
    if (!got || !/loading/.test(got.load) || got.button || !got.busy) bad('state-press', `in the frame after the press ${name} is "${got?.load}"`);
    if (got?.focus !== name) bad('state-focus', `after the press the focus is on ${got?.focus}`);
  };
  const first = await s.read();
  says('trend', first.trend, 'Did not load');
  says('log', first.log, 'Did not load');
  for (const name of ['floor', 'work']) if (first[name].words || first[name].load.replaceAll(',', '')) bad('state-failed', `${name} works and says "${first[name].words}"`);
  await press('log');
  await s.run(1010, 25);
  await s.run(400, 25);
  says('log', (await s.read()).log, 'Did not load, 2 tries');
  await press('log');
  await s.run(1500, 25);
  await press('trend');
  await s.run(2600, 25);
  const end = await s.read();
  for (const [name, p] of Object.entries(end)) if (p.load.replaceAll(',', '') || p.words || p.button) bad('state-failed', `${name} says "${p.words}" after its data came`);
  await sameEnd(id, s, o, bad);
  await closeState(s, bad);
}

/** Where the chart of the console stands, and where the part under it starts. */
const chartPlace = () => ['[data-part="trend"]', '[data-part="trend"] .chart', '.board'].map((q, i) => { const r = document.querySelector(q).getBoundingClientRect(); return `${Math.round(r.top + scrollY)}${i < 2 ? ` + ${Math.round(r.height)}` : ''}`; }).join(', ');

/** Checks 10 and 11. */
async function statesEmpty(id, o, bad) {
  const s = await openState(id, { ...o, case: 'empty' }), { tab } = s;
  await s.to(1500, 25);
  const place = await tab.evaluate(chartPlace);
  const got = await tab.evaluate(async () => {
    const { $$, shown, seen } = window.states, out = [];
    // A sentence in the frame of a chart is as high as the frame: chartPlace has that one.
    const take = (name, el) => { const r = el?.getBoundingClientRect(); out.push({ name, words: shown(el) ? seen(el) : '', high: el?.closest('.chart') ? 0 : r?.height ?? 0 }); };
    for (const name of ['trend', 'log']) take(name, document.querySelector(`[data-part="${name}"] .why`));
    for (const tab of $$('[role=tab]')) { tab.click(); await window.clockwork.run(500, 50); take(tab.textContent.replace(/\d+/g, '').trim(), document.querySelector('[role=tabpanel]:not([hidden]) .why')); }
    const cells = $$('.meter-cells i');
    return { out, cells: cells.length, on: cells.filter((c) => 'on' in c.dataset).length, edge: cells.filter((c) => parseFloat(getComputedStyle(c).borderTopWidth) + parseFloat(getComputedStyle(c).outlineWidth) > 0 || getComputedStyle(c).boxShadow !== 'none').length, frame: getComputedStyle(document.querySelector('.meter-cells')).borderTopWidth, label: seen(document.querySelector('.meter-label')), meter: document.querySelector('.meter [role=meter], .meter[role=meter]')?.getAttribute('aria-valuenow') ?? document.querySelector('.meter').dataset.value, values: $$('.stat').map(seen), blank: Object.entries(window.states.read()).filter(([, p]) => p.blank).map(([n]) => n), marks: Object.values(window.states.read()).filter((p) => p.mark || p.words).length };
  });
  const said = new Map();
  for (const { name, words, high } of got.out) {
    if (!/^\S+( \S+){3,}\.$/.test(words)) bad('state-empty', `${name} says "${words}"`);
    if (said.has(words)) bad('state-empty', `${name} says the same as ${said.get(words)}`);
    said.set(words, name);
    if (high > 175) bad('state-empty', `the message of ${name} is ${Math.round(high)} px high`);
  }
  if (got.cells !== 30 || got.on || !/^0 of 30/.test(got.label) || got.meter !== '0') bad('state-zero', `the meter says "${got.label}" with ${got.on} of ${got.cells} cells full`);
  if (!got.values.some((v) => /Median wait/.test(v) && /\bnone\b/.test(v))) bad('state-zero', `the numbers say ${got.values.join(', ')}`);
  if (got.blank.length) bad('state-zero', `a ruled blank stands in ${got.blank.join(', ')}`);
  if (got.marks) bad('state-empty', `${got.marks} parts have a mark or words in the state place`);
  await closeState(s, bad);
  // The filter that finds nothing, on the fresh page.
  const f = await openState(id, { ...o, case: 'none' });
  await f.run(1000, 100);
  // An empty chart keeps its frame: nothing under it moves when the data comes.
  const full = await f.tab.evaluate(chartPlace);
  if (place !== full) bad('state-empty', `the empty chart and the part under it stand at ${place}, and with data at ${full}`);
  await f.tab.focus('input[type=search], .filterbar input:not([type=checkbox])');
  await f.tab.keyboard.type('xyzxyz');
  await f.run(400, 50);
  const filter = () => f.tab.evaluate(() => { const box = document.querySelector('.empty:not([hidden])'), b = box?.querySelector('button'), r = b?.getBoundingClientRect(); return { words: box && window.states.shown(box) ? window.states.seen(box) : '', high: box?.getBoundingClientRect().height, name: b?.textContent, size: r?.height, rows: window.states.$$('[role=tabpanel]:not([hidden]) .row').filter(window.states.shown).length, text: document.querySelector('.filterbar input:not([type=checkbox])').value, focus: document.activeElement?.tagName, blank: Object.values(window.states.read()).some((p) => p.blank) }; });
  const none = await filter();
  if (none.rows || none.name !== 'Clear filter' || none.size < 43.9 || none.high > 175 || none.blank) bad('state-filter', `an empty filter shows ${JSON.stringify(none)}`);
  await f.tab.evaluate(() => document.querySelector('.empty:not([hidden]) button')?.click());
  await f.run(400, 50);
  const clear = await filter();
  if (clear.text || !clear.rows || clear.words || clear.focus === 'BODY') bad('state-filter', `after the press on Clear filter: ${JSON.stringify(clear)}`);
  await closeState(f, bad);
}

/** Check 13. */
async function statesStatic(id, o, bad) {
  const look = async (now, words, warned) => {
    const s = await openState(id, { ...o, page: 'states-static', query: { now }, case: 'aged' });
    await s.to(1500, 50);
    const got = await s.tab.evaluate(() => {
      const { $$, seen, mark, tone, shown } = window.states;
      const part = (sel) => { const box = document.querySelector(sel); return box && { words: [...box.children].filter((e) => !e.matches('.source')).map(seen).join(' ').trim(), button: !!box.querySelector('button'), mark: box.querySelector('.state') && mark(box.querySelector('.state'))?.rgb, plot: !!box.querySelector('.chart, table') }; };
      return { warn: tone('warn'), bad: tone('bad'), ages: $$('time[data-fresh]').map((t) => { const w = t.nextElementSibling; return { place: t.closest('.hero') ? 'hero' : t.closest('.foot') ? 'foot' : 'page', words: w && shown(w) ? seen(w) : '', mark: w && mark(w) }; }), failed: part('[data-load="failed"]'), empty: part('[data-load="empty"]'), gap: $$('.chart text').some((t) => t.textContent.trim() === 'no data') };
    });
    if (got.ages.map((a) => a.place).join() !== 'hero,foot') bad('state-static', `the age stands in ${got.ages.map((a) => a.place).join() || 'no place'}`);
    for (const a of got.ages) if (a.words !== words || (warned ? a.mark?.rgb !== got.warn : a.mark)) bad('state-static', `the ${a.place} says "${a.words}" with ${a.mark ? 'a' : 'no'} mark, not "${words}"`);
    if (!/^No data .+\.$/.test(got.failed?.words) || got.failed.button || got.failed.mark !== got.bad || got.failed.plot) bad('state-static', `the figure with no data is ${JSON.stringify(got.failed)}`);
    if (!/^No \S+ .+\.$/.test(got.empty?.words) || got.empty.button) bad('state-static', `the empty part is ${JSON.stringify(got.empty)}`);
    if (!got.gap) bad('state-static', 'the gap in the line has no label');
    await closeState(s, bad);
  };
  await look('2027-01-03T08:00Z', '12 days old', true);
  await look('2026-12-24T09:00Z', '2 days old', false);
  await look('2026-12-22T20:00Z', '', false);
}

/** Check 14, with no script. */
async function statesPlain(id, o, bad) {
  for (const page of ['states-console', 'states-report', 'states-static']) {
    const s = await openState(id, { ...o, page, script: false, case: 'loads' });
    // The page has no script, so the browser reads it through its own bridge.
    const cdp = await s.tab.createCDPSession();
    const { result } = await cdp.send('Runtime.evaluate', { returnByValue: true, expression: `(() => { const shown = (e) => e.checkVisibility({ visibilityProperty: true, opacityProperty: true }); const all = (q) => [...document.querySelectorAll(q)]; return { parts: all('[data-part], figure, .stats').length, hidden: all('.claim, .value, .lede, figure table, .meter-label, time, .source').filter((e) => !shown(e) && !e.closest('[hidden]')).map((e) => e.className || e.tagName), cells: all('[data-part] td, .state, .why').filter(shown).length, words: document.body.innerText, wait: !!document.querySelector('[data-load="loading"]') }; })()` }).catch((e) => ({ result: { value: { hidden: [String(e)], words: '' } } }));
    const got = result.value;
    if (got.hidden.length) bad('state-plain', `${page} without script hides ${got.hidden.slice(0, 3).join(', ')}`);
    if (page === 'states-static' && (!/22 Dec, 08:00 UTC/.test(got.words) || !/No data/.test(got.words) || !/No rollback/.test(got.words) || /days old/.test(got.words))) bad('state-plain', 'the report without script does not say its date and its missing parts');
    await s.tab.close();
  }
}
/** Check 14, in print. */
async function statesPrint(id, o, bad) {
  for (const name of ['loads', 'offline', 'failed']) {
    const s = await openState(id, { ...o, case: name, level: 'quiet' });
    await s.to(name === 'loads' ? 700 : 1600, 25);
    if (name === 'offline') await s.tab.evaluate(() => scrollTo({ top: 900, behavior: 'instant' }));
    await sleep(80);
    await s.tab.emulateMediaType('print');
    await sleep(80);
    const got = await s.tab.evaluate(() => ({ loading: window.states.$$('.load').some((e) => window.states.seen(e) === 'Loading'), buttons: window.states.$$('.fail .btn').filter(window.states.shown).length, place: getComputedStyle(document.querySelector('.sync')).position }));
    if (got.loading) bad('state-plain', 'the word Loading stands in print');
    if (got.buttons) bad('state-plain', 'a button Try again stands in print');
    if (got.place === 'fixed') bad('state-plain', 'the Sync line stands at the top edge in print');
    await closeState(s, bad);
  }
}
/** Check 14, at Still and with reduced motion. */
async function statesCut(id, o, bad) {
  for (const more of [{ level: 'still' }, { level: 'plotted', features: REDUCED }]) for (const page of ['states-console', 'states-report']) {
    const s = await openState(id, { ...o, ...more, page, case: 'loads' });
    const at = Object.values(plan(page, 'loads'));
    await s.tab.evaluate(() => { window.moves = []; window.clockwork.each = (now) => { const all = document.getAnimations(); if (all.length) window.moves.push(`${all[0].effect.target.className} at ${now} ms`); }; });
    await s.to(Math.max(...at) + 300, 10);
    const moves = await s.tab.evaluate(() => window.moves);
    if (moves.length) bad('state-cut', `with ${more.features ? 'reduced motion' : 'Still'} there is a move: ${moves[0]}`);
    await closeState(s, bad);
  }
}

/** Check 15. */
async function statesContrast(id, o, bad) {
  let least = [99, 99];
  for (const [page, name, at] of [['states-console', 'loads', 700], ['states-console', 'late', 700], ['states-console', 'offline', 700], ['states-console', 'failed', 1600], ['states-static', 'aged', 700]]) {
    const s = await openState(id, { ...o, page, case: name });
    await s.to(at, 50);
    const got = await s.tab.evaluate(() => {
      const { $$, shown, seen, mark, ratio, ground } = window.states;
      return [...$$('.load, time + .state, [data-load="failed"] > .state, .sync-mark, .sync-word, .sync-detail, .fail p, .why')].filter((e) => shown(e) && (seen(e) || e.matches('.sync-mark'))).map((e) => ({ name: e.className, words: e.matches('.sync-mark') ? 99 : ratio(getComputedStyle(e).color, ground(e)), mark: e.matches('.state, .sync-mark') ? mark(e)?.ratio ?? 99 : 99 }));
    });
    for (const g of got) {
      least = [Math.min(least[0], g.mark), Math.min(least[1], g.words)];
      if (g.mark < 3) bad('state-contrast', `a mark of ${g.name} has ${g.mark.toFixed(2)}:1 in ${name}`);
      if (g.words < 4.5) bad('state-contrast', `the words of ${g.name} have ${g.words.toFixed(2)}:1 in ${name}`);
    }
    await closeState(s, bad);
  }
  return `marks ${least[0].toFixed(1)}:1 and words ${least[1].toFixed(1)}:1 at least`;
}

/** Check 16. The best of three: another job on the machine is not a task of the page. */
async function statesLoad(id, o, bad) {
  let best = Infinity;
  for (let i = 0; i < 3 && best > 50; i++) {
    const s = await openState(id, { ...o, real: true, case: 'loads' }), last = Math.max(...Object.values(plan(o.page, 'loads')));
    const cdp = await s.tab.createCDPSession();
    await cdp.send('Emulation.setCPUThrottlingRate', { rate: 4 });
    await sleep(150);
    await s.tab.evaluate(() => { window.tasks = [0]; new PerformanceObserver((l) => window.tasks.push(...l.getEntries().map((e) => e.duration))).observe({ type: 'longtask' }); window.Motion.replay(); });
    await sleep(last + 900);
    best = Math.min(best, await s.tab.evaluate(() => Math.max(...window.tasks)));
    await closeState(s, bad);
  }
  if (best > 50) bad('state-load', `a task of ${Math.round(best)} ms while the parts come, with a CPU four times slower`);
  return best ? `longest task ${Math.round(best)} ms` : 'no task over 50 ms';
}

/** Check 17: the file of round eight, as a person uses it. */
async function statesHost(o, bad) {
  const body = await readFile(o.file ?? path.join(ROOT, '..', 'survey-round-8.html'));
  const server = createServer((req, res) => {
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(req.url === '/host' ? '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>body{margin:0}iframe{display:block;border:0;width:390px;height:700px}</style><iframe id="host" src="/" sandbox="allow-scripts"></iframe>' : req.url === '/' ? body : '');
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  const base = `http://127.0.0.1:${server.address().port}`, tab = await browser.newPage(), errors = [], phone = o.width < 760, say = (detail) => bad('state-host', detail);
  try {
    tab.on('pageerror', (e) => errors.push(String(e)));
    tab.on('console', (m) => m.type() === 'error' && !/favicon/.test(m.text() + m.location().url) && errors.push(m.text()));
    tab.on('request', (r) => { if (/^https?:/.test(r.url()) && !r.url().startsWith(base)) errors.push(`a request to ${r.url()}`); });
    await tab.evaluateOnNewDocument(stateTools);
    await tab.setViewport({ deviceScaleFactor: 1, width: o.width, height: o.height, ...(phone ? { isMobile: true, hasTouch: true } : {}) });
    await tab.goto(`${base}${o.sandbox ? '/host' : '/'}`, { waitUntil: 'load' });
    const top = o.sandbox ? await (await tab.$('#host')).contentFrame() : tab.mainFrame();
    const ready = async (n = 1) => { await top.waitForFunction((k) => document.querySelectorAll('.frame iframe[data-state="ready"]').length >= k && !document.querySelector('.set[data-pending]'), { timeout: 25000, polling: 50 }, n); };
    const now = () => top.evaluate(() => ({ name: document.getElementById('pick-name').textContent, pages: !!document.querySelector('.pages').offsetHeight, ...Object.fromEntries([...document.querySelectorAll('.seg')].map((s) => [s.dataset.key, s.querySelector('[aria-pressed="true"]')?.value])) }));
    const frames = async () => Promise.all((await top.$$('.frame iframe')).map(async (handle) => ({ handle, inner: await handle.contentFrame() })));
    const about = ({ inner }) => inner.evaluate(() => ({ ...document.documentElement.dataset }));
    const press = async ({ handle }, x, y) => {
      const box = await handle.evaluate((e) => { const r = e.getBoundingClientRect(); return { x: r.left, y: r.top, scale: r.width / e.offsetWidth }; });
      const off = o.sandbox ? await tab.$eval('#host', (e) => { const r = e.getBoundingClientRect(); return [r.left, r.top]; }) : [0, 0];
      const at = [off[0] + box.x + x * box.scale, off[1] + box.y + y * box.scale];
      await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at));
    };
    const step = async (id) => { await top.$eval(id, (e) => e.click()); await sleep(200); await ready(); };
    await ready(phone ? 1 : 6);
    let [frame] = await frames();
    const start = await now(), list = ROUND8.variants;
    if (!/^A /.test(start.name) || start.a !== 'states-console' || !start.pages) say(`it opens at ${start.name}, ${start.a}`);
    if (phone) {
      if (start.v !== 'one' || (await frames()).length !== 1) say(`it opens in view ${start.v}`);
      const d = await about(frame);
      if (d.page !== 'states-console' || d.case !== 'loads' || d.motion !== 'quiet') say(`it opens with ${d.page}, ${d.case}, ${d.motion}`);
    } else {
      const all = await frames(), cells = await Promise.all(all.map(({ handle }) => handle.evaluate((e) => { const r = e.closest('.frame').getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom]; })));
      if (start.v !== 'ten' || all.length !== 6) say(`it opens in view ${start.v} with ${all.length} frames`);
      const seen = await Promise.all(all.map(about));
      seen.forEach((d, i) => { if (d.case !== list[i].attrs['data-case']) say(`frame ${i + 1} shows the case ${d.case}`); });
      const narrow = Math.min(...cells.map(([l, , r]) => r - l)), low = Math.max(...cells.map((x) => x[3])), right = Math.max(...cells.map((x) => x[2]));
      if (narrow < 300 || low > o.height || right > o.width) say(`the first screens are ${Math.round(narrow)} px wide and end at ${Math.round(low)} of ${o.height} px`);
      o.note?.(`first screens ${Math.round(narrow)} px wide, end at ${Math.round(low)} px`);
      await top.$eval('.seg[data-key="v"] button[value="one"]', (e) => e.click());
      await sleep(200);
      await ready();
      [frame] = await frames();
    }
    // Replay: the chart waits again.
    await sleep(3200);
    const trend = (f) => f.inner.evaluate(() => window.states.read().trend);
    if ((await trend(frame)).load) say(`the chart of A does not come: "${(await trend(frame)).load}"`);
    await top.$eval(phone ? '#replay-quick' : '#replay', (e) => e.click());
    await sleep(250);
    if (!/loading/.test((await trend(frame)).load)) say('Replay does not play the case again');
    // The arrows go through the six states, and only A has a choice of a page.
    for (const v of [...list.slice(1), list[0]]) {
      await step('#next');
      const got = await now(), d = await about((await frames())[0]);
      if (got.name !== `${v.number} ${v.name}` || d.case !== v.attrs['data-case']) say(`an arrow gives ${got.name} with the case ${d.case}, not ${v.name}`);
      if (got.pages !== (v.id === 'loads')) say(`the page tabs of ${v.name} are ${got.pages ? 'shown' : 'hidden'}`);
      if (got.c !== (v.c ?? 'live')) say(`${v.name} has the connection ${got.c}`);
      if (v.id !== 'offline') continue;
      // A new theme keeps the case, and Live ends it.
      await sleep(400);
      await top.evaluate(() => document.querySelector('.seg[data-key="t"] [value="dark"]').click());
      await sleep(400);
      const line = async () => (await frames())[0].inner.evaluate(() => window.states.sync().words);
      if (!/^Offline since 09:08/.test(await line())) say(`with another theme the line of D says "${await line()}"`);
      await top.evaluate(() => document.querySelector('.seg[data-key="c"] [value="live"]').click());
      await sleep(1500);
      if (!/^Live/.test(await line())) say(`after Live the line of D says "${await line()}"`);
      await top.evaluate(() => document.querySelector('.seg[data-key="t"] [value="light"]').click());
    }
    // Try again, with a finger or a pointer.
    for (let i = 0; i < 4; i++) await step('#next');
    await sleep(2200);
    [frame] = await frames();
    const at = await frame.inner.evaluate(() => { const b = document.querySelector('[data-part="trend"] .fail button'); b?.scrollIntoView({ block: 'center', behavior: 'instant' }); const r = b?.getBoundingClientRect(); return r && [r.left + r.width / 2, r.top + r.height / 2]; });
    if (!at) say('state E shows no button');
    else {
      await sleep(200);
      await press(frame, ...at);
      await sleep(200);
      if (!/loading/.test((await trend(frame)).load)) say('Try again does nothing in the frame');
      await sleep(1700);
      if ((await trend(frame)).load) say('Try again does not bring the chart');
    }
    errors.forEach((e) => bad('script', e));
  } finally { await tab.close(); server.close(); }
}

/** Two pieces that the console does not have. Any piece gets the general form. */
const MORE_PIECES = `
<section class="section"><div class="section-body">
<figure class="figure" data-part="table" data-fresh="PT2M"><figcaption class="claim">Lock-file conflicts cost the most queue time</figcaption>
<div class="table-wrap"><table class="table"><caption>Queue hours lost, by cause</caption><thead><tr><th scope="col">Cause</th><th scope="col" class="num">Hours</th></tr></thead><tbody>
<tr><th scope="row">Lock-file conflicts</th><td class="num">6.2</td></tr><tr><th scope="row">Flaky test</th><td class="num">3.1</td></tr><tr><th scope="row">Rebase needed</th><td class="num">2.1</td></tr></tbody></table></div>
<p class="why">No queue time was lost in this week.</p><p class="source">Source: merge queue events</p></figure>
<figure class="figure" data-part="flow" data-fresh="PT2M"><figcaption class="claim">The guard reads each diff before it leaves the sandbox</figcaption>
<ol class="flow"><li class="node" data-role="plain"><span class="node-name">Coder</span></li><li class="edge" data-role="focal"><span>pushes through</span></li><li class="node" data-role="focal"><span class="node-name">Push guard</span></li><li class="edge"><span>opens</span></li><li class="node" data-role="plain"><span class="node-name">Pull request</span></li></ol>
<p class="why">No route is set. Add one in the settings of the project.</p><p class="source">Source: factory settings</p></figure>
</div></section>`;
/** One row for each piece and one column for each state, as crops. */
async function piecesSheet(id) {
  const file = path.join(EVIDENCE, `${id}-states-pieces.webp`), broken = path.join(tmpdir(), `showcase-pieces-${process.pid}.html`);
  let html = await readFile(path.join(ROOT, 'dist', `${id}-states-console.html`), 'utf8');
  const parts = ['floor', 'trend', 'work', 'log', 'table', 'flow'], each = (step) => ({ parts: Object.fromEntries(parts.map((p) => [p, [step]])) });
  const cause = 'The server gave an error (502).', { html: zeros, data } = CASES['states-console'].cases.empty;
  const cases = { 'states-console': { clock: CASES['states-console'].clock, cases: { loading: each({ after: 5000 }), empty: { html: zeros, data, ...each({ after: 1, none: true }) }, late: each({ at: '08:58', late: true }), failed: each({ after: 1, fail: cause }) } } };
  const [before] = html.match(/const CASES = .*;\n/);
  html = html.replace(before, () => `const CASES = ${JSON.stringify(cases)};\n`).replace(/<footer class="foot"/, (s) => MORE_PIECES + s);
  if (!html.includes(MORE_PIECES)) throw new Error('the console has no place for the two pieces');
  await writeFile(broken, html);
  const rows = [['Stats', '.stats'], ['Meter', '.meter'], ['Chart', '[data-part="trend"]'], ['Table', '[data-part="table"]'], ['Rows', '.readout', '[role=tabpanel]:not([hidden])'], ['Tabs', '.tabs'], ['Action log', '[data-part="log"]'], ['Flow', '[data-part="flow"]']];
  // Zero is a value: these two are never empty.
  const none = new Set(['Stats empty', 'Meter empty']), shots = {};
  for (const [name, at] of [['loading', 1000], ['empty', 600], ['late', 600], ['failed', 600]]) {
    const s = await openState(id, { html: String(pathToFileURL(broken)), case: name });
    await s.to(at, 50);
    await s.tab.setViewport({ ...VIEWPORTS[390], deviceScaleFactor: 2 });
    for (const [row, from, to = from] of rows) {
      if (none.has(`${row} ${name}`)) continue;
      const clip = await s.tab.evaluate((a, b) => { const [p, q] = [a, b].map((x) => document.querySelector(x).getBoundingClientRect()); return { x: 0, y: Math.floor(p.top + scrollY) - 8, width: 390, height: Math.min(420, Math.ceil(q.bottom - p.top) + 10) }; }, from, to);
      shots[`${row} ${name}`] = { height: clip.height, data: await s.tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64', clip, captureBeyondViewport: true }) };
    }
    await s.tab.close();
  }
  await rm(broken, { force: true });
  const names = ['loading', 'empty', 'late', 'failed'], tab = await browser.newPage(), scale = 0.8;
  await tab.setContent(`<!doctype html><style>body{margin:0;padding:16px;display:inline-grid;grid-template-columns:80px repeat(4,${390 * scale}px);gap:14px;background:#808080;font:600 14px system-ui;color:#fff;align-items:start}img{display:block;width:100%}</style><i></i>${names.map((n) => `<b>${n}</b>`).join('')}${rows.map(([row]) => `<b>${row}</b>${names.map((n) => (shots[`${row} ${n}`] ? `<img src="data:image/webp;base64,${shots[`${row} ${n}`].data}">` : '<span>none</span>')).join('')}`).join('')}`);
  await tab.evaluate(() => Promise.all([...document.images].map((i) => i.decode())));
  const box = await tab.evaluate(() => { const r = document.body.getBoundingClientRect(); return { width: Math.ceil(r.width), height: Math.ceil(r.height) }; });
  await tab.setViewport(box);
  const bytes = await tab.screenshot({ type: 'webp', quality: 82 });
  await writeFile(file, bytes);
  await tab.close();
  console.log(`evidence/${path.basename(file)} ${(bytes.length / 1000).toFixed(0)} kB`);
}
/** The first screens of the states, and the grey box of today beside state E. */
async function stateSheets(id) {
  // The age of state C stands 1,212 px down the page.
  const clip = { x: 0, y: 0, width: 390, height: 1300 };
  const shoot = async (label, page, name, at, theme = 'light', high = clip.height) => {
    const s = await openState(id, { page, case: name, theme });
    await s.to(at, 25);
    await s.tab.setViewport({ ...VIEWPORTS[390], deviceScaleFactor: 2 });
    await sleep(150);
    const data = await s.tab.screenshot({ type: 'webp', quality: 92, encoding: 'base64', clip: { ...clip, height: high }, captureBeyondViewport: true });
    await s.tab.close();
    return { label, width: 390, data };
  };
  const console8 = 'states-console', shots = [];
  for (const [label, page, name, at, theme] of [['Fresh', console8, 'none', 1200], ['A Loads, at 600 ms', console8, 'loads', 600], ['B Empty', console8, 'empty', 1500], ['C Late', console8, 'late', 1200], ['D Offline', console8, 'offline', 1200], ['E Failed', console8, 'failed', 1600], ['F No host', 'states-static', 'aged', 1200], ['A Loads, at 600 ms, dark', console8, 'loads', 600, 'dark'], ['E Failed, dark', console8, 'failed', 1600, 'dark']]) shots.push(await shoot(label, page, name, at, theme));
  await sheet(path.join(EVIDENCE, `${id}-states.webp`), shots, 0.75, 600_000);
  const today = await readFile(path.join(EVIDENCE, 'factory-unavailable-390-light.webp')).catch(() => null);
  if (today) await sheet(path.join(EVIDENCE, `${id}-states-before-after.webp`), [{ label: 'Today: one part fails, and the page is empty', width: 390, data: today.toString('base64') }, await shoot('State E: one part fails, and the page works', console8, 'failed', 1600, 'light')], 0.9, 300_000);
  await piecesSheet(id);
}

/** Every check of the data states. */
async function checkStates(id) {
  const from = failures.length;
  const run = async (what, where, job) => {
    if (ONLY && !ONLY.test(`${what} ${where.width} ${where.theme ?? ''}`)) return;
    states++;
    const n = failures.length;
    const more = await job((check, detail) => fail({ direction: id, page: 'states', level: what, ...where }, check, detail)).catch((e) => fail({ direction: id, page: 'states', level: what, ...where }, 'script', String(e)));
    console.log(`${id} states ${where.width} ${where.theme ?? ''} ${what}: ${typeof more === 'string' ? `${more}, ` : ''}${failures.length - n} failures`);
  };
  for (const size of [390, 1360]) for (const theme of THEMES) {
    const where = { width: size, theme }, o = { size, theme };
    for (const page of ['states-console', 'states-report']) for (const level of FILL_LEVELS) await run(`${page.slice(7)} loads, ${level}`, where, (bad) => statesFill(id, { ...o, page, level }, bad));
    for (const page of ['states-console', 'states-report']) await run(`${page.slice(7)} fresh`, where, (bad) => statesFresh(id, { ...o, page }, bad));
    await run('report draws', where, (bad) => statesDraw(id, o, bad));
    await run('silent', where, (bad) => statesLimit(id, o, bad));
    await run('late', where, (bad) => statesLate(id, { ...o, level: 'quiet' }, bad));
    for (const level of ['still', 'quiet', 'plotted']) {
      await run(`offline, ${level}`, where, (bad) => statesOffline(id, { ...o, level }, bad));
      await run(`failed, ${level}`, where, (bad) => statesFailed(id, { ...o, level }, bad));
    }
    await run('empty', where, (bad) => statesEmpty(id, { ...o, level: 'quiet' }, bad));
    await run('no host', where, (bad) => statesStatic(id, o, bad));
    await run('no script', where, (bad) => statesPlain(id, o, bad));
    await run('print', where, (bad) => statesPrint(id, o, bad));
    await run('cut', where, (bad) => statesCut(id, o, bad));
    await run('contrast', where, (bad) => statesContrast(id, o, bad));
  }
  for (const [page, level] of [['states-console', 'quiet'], ['states-report', 'plotted']]) for (const size of [390, 1360]) await run(`${page.slice(7)} slow CPU`, { width: size }, (bad) => statesLoad(id, { page, level, size }, bad));
  if (id === 'survey') {
    for (const [width, height] of [[390, 844], [1440, 900], [1280, 720]]) await run('round file', { width: `${width}x${height}` }, async (bad) => { let note; await statesHost({ width, height, note: (s) => { note = s; } }, bad); return note; });
    await run('round file, sandboxed host', { width: '390x700' }, (bad) => statesHost({ width: 390, height: 844, sandbox: true, file: path.join(ROOT, 'dist', 'survey-round-8-artifact.html') }, bad));
  }
  if (!flags.has('--no-sheets') && !ONLY) await stateSheets(id);
  console.log(`${id} states: ${failures.length - from} failures`);
}

const stateAt = (job, more) => (id, html, bad) => job(id, { size: 390, theme: 'light', level: 'quiet', html, ...more }, bad);
const stateFile = (o) => (id, html, bad, file) => statesHost({ width: 390, height: 844, file, ...o }, bad);
/** One fault for each check of the states, as BREAKS is for the sheet. */
const STATE_BREAKS = [
  ['1', 'state-place', 'a chart that moves 4 px when its data comes', [['</body>', '<style>[data-part="trend"]:not([data-load]) .chart { position: relative; top: 4px; }</style></body>']], stateAt(statesFill)],
  ['1', 'state-place', 'a list that moves the page two times', [['</body>', '<style>[data-part="work"]:not([data-load]) { padding-bottom: 9px; } [data-part="log"]:not([data-load]) { margin-top: 7px; }</style></body>']], stateAt(statesFill)],
  ['2', 'state-end', 'an end page that keeps its message', [['      note.remove();\n', '']], stateAt(statesFailed)],
  ['2', 'state-end', 'an end page 1 px longer at each part', [["put(box, 'load', held ? status : empty ? 'empty' : late && 'late');", "put(box, 'load', held ? status : empty ? 'empty' : late && 'late'); if (held) box.held = true; else if (box.held) box.style.marginBottom = '1px';"]], stateAt(statesFill, { page: 'states-report', level: 'plotted' }), 'states-report'],
  ['1', 'state-fresh', 'a state place that takes room when it is empty', [['.section-head > .load { position: absolute;', '.section-head > .load:not(:empty) { position: absolute;']], stateAt(statesFresh, { page: 'states-report' }), 'states-report'],
  ['3', 'state-flash', 'Loading that shows at once', [['WAIT_MS = 400', 'WAIT_MS = 0']], stateAt(statesFill)],
  ['4', 'state-words', 'a part that waits with no word', [["setTimeout(say, WAIT_MS, place, status, 'Loading')", '0']], stateAt(statesFill)],
  ['4', 'state-words', 'a part that waits and is not busy', [["box.ariaBusy = status === 'loading' || null;", '']], stateAt(statesFill)],
  ['5', 'state-limit', 'a load with no time limit', [['if (after < LIMIT) later(after, give);', 'if (after) later(after, give);']], stateAt(statesLimit)],
  ['6', 'state-stays', 'rows that go blank while late', [['[data-load="loading"], [data-part][data-load="failed"] { --held: hidden; }', '[data-load="loading"], [data-part][data-load="failed"], [data-load="late"] { --held: hidden; }']], stateAt(statesLate)],
  ['6', 'state-stays', 'a plot that goes blank while the connection is off', [['</body>', '<style>[data-part="trend"]:has(.load:not(:empty)) .chart-svg { visibility: hidden; }</style></body>']], stateAt(statesOffline)],
  ['7', 'state-late', 'a late part with no age', [['(at && (late || off) ?', '(at && off ?']], stateAt(statesLate, { quick: true })],
  ['7', 'state-late', 'an age that is 2 min wrong', [['const m = Math.floor(ms / MIN);', 'const m = Math.floor(ms / MIN) + 2;']], stateAt(statesLate, { quick: true })],
  ['7', 'state-late', 'an age that does not grow', [['timer = setTimeout(render, MIN - (old % MIN) + 1);', '{}']], stateAt(statesLate, { quick: true })],
  ['8', 'state-offline', 'an offline page where each part has a triangle', [['(off ? connection.since - at : old) >= fresh', 'off']], stateAt(statesOffline)],
  ['8', 'state-offline', 'a Sync line that scrolls away', [['.sync { position: fixed; inset: 0 0 auto;', '.sync { position: static; inset: 0 0 auto;']], stateAt(statesOffline)],
  ['8', 'state-offline', 'a Sync line that covers a control', [[':root[data-pinned] { scroll-padding-top: 48px; }', '']], stateAt(statesOffline)],
  ['8', 'state-offline', 'a Sync line that leaves at once when the connection is back', [["!!(frame.dataset.sync === 'offline' || hold) &&", "frame.dataset.sync === 'offline' &&"]], stateAt(statesOffline)],
  ['8', 'state-offline', 'a Sync line that stays at the top edge of a live page', [['hold = 0; pin();', 'pin();']], stateAt(statesOffline)],
  ['9', 'state-failed', 'a failed part with no cause', [['why.textContent = cause;', '']], stateAt(statesFailed)],
  ['9', 'state-failed', 'a Try again of 40 px', [['</body>', '<style>.fail .btn { min-height: 0; height: 40px; }</style></body>']], stateAt(statesFailed)],
  ['9', 'state-failed', 'a second try that says nothing new', [['tries > 1 ?', 'tries > 9 ?']], stateAt(statesFailed)],
  ['9', 'state-press', 'a press that answers a frame late', [['      parts.reload(name);\n', '      requestAnimationFrame(() => parts.reload(name));\n']], stateAt(statesFailed)],
  ['9', 'state-focus', 'a focus that falls to the body', [['      home.focus({ preventScroll: true });\n', '']], stateAt(statesFailed)],
  ['10', 'state-empty', 'an empty part that says only "No data"', [['<p class="why">No slot was in use in the last hour.</p>', '<p class="why">No data</p>']], stateAt(statesEmpty)],
  ['10', 'state-empty', 'an empty part 300 px high', [['</body>', '<style>.why { min-height: 300px; }</style></body>']], stateAt(statesEmpty)],
  ['10', 'state-empty', 'an empty chart that closes to its sentence', [['</body>', '<style>[data-load="empty"] .chart-plot { display: none; } [data-load="empty"] .chart > .why { position: static; }</style></body>']], stateAt(statesEmpty)],
  ['10', 'state-filter', 'a filter sentence without its button', [["'Clear filter'", "'Clear the filter'"]], stateAt(statesEmpty)],
  ['11', 'state-zero', 'a ruled blank on a page with its data', [['</body>', '<style>.value::after { content: "" !important; }</style></body>']], stateAt(statesEmpty)],
  ['12', 'state-draw', 'a chart that does not draw when its data comes', [['if (draws()) for (const [sel, build] of PARTS) for', 'if (false) for (const [sel, build] of PARTS) for']], stateAt(statesDraw), 'states-report'],
  ['13', 'state-static', 'a static page with no age in the hero', [["$$('time[data-fresh]').forEach(", "$$('.foot time[data-fresh]').forEach("]], stateAt(statesStatic), 'states-static'],
  ['13', 'state-static', 'an old page with no triangle', [["old >= span(time.dataset.fresh) ? 'blocked' : ''", "''"]], stateAt(statesStatic), 'states-static'],
  ['14', 'state-cut', 'a loop at Still', [['</body>', '<style>@keyframes loop { 50% { opacity: 0.4; } } .load[data-state="loading"]::before { animation: loop 900ms infinite; }</style></body>']], stateAt(statesCut)],
  ['14', 'state-plain', 'a button Try again in print', [['.load[data-state="loading"], .fail .btn { visibility: hidden; }', '']], stateAt(statesPrint)],
  ['15', 'state-contrast', 'an age in light grey', [['</body>', '<style>.load { color: #9a9a9a; }</style></body>']], stateAt(statesContrast)],
  ['16', 'state-load', 'a part that costs 60 ms to tell', [['return function render(news) {', 'return function render(news) { for (const end = performance.now() + 60; performance.now() < end;);']], stateAt(statesLoad, { page: 'states-console' })],
  ['17', 'state-host', 'the round file opens at B', [['"start":"loads"', '"start":"empty"', 'raw']], stateFile(), 'frame8'],
  ['17', 'state-host', 'first screens that the window cuts', [['"wide":3', '"wide":2', 'raw']], stateFile({ width: 1280, height: 720 }), 'frame8'],
  ['17', 'state-host', 'a Replay that does not start the case again', [["['pieces:start']", "['pieces:never']"]], stateFile(), 'frame8'],
  ['17', 'state-host', 'a state D that says Live', [['"c":"offline"', '"c":"live"', 'raw']], stateFile(), 'frame8'],
  ['17', 'state-host', 'a Try again that does nothing in the sandboxed host', [['      parts.reload(name);\n', '']], stateFile({ sandbox: true }), 'artifact8'],
];

/* ---- Run ------------------------------------------------------------- */

await mkdir(EVIDENCE, { recursive: true });
try {
  for (const id of ids) {
    if (withMotion) await checkMotion(id);
    if (withStory) await checkStory(id);
    if (withSheet && !withProof) await checkSheet(id);
    if (withProof) await prove(id, 'sheet', BREAKS, 'console', 4);
    if (withCharts && !withChartProof) await checkCharts(id);
    if (withChartProof) await prove(id, 'charts', CHART_BREAKS, 'charts', 5);
    if (withReal && !withRealProof) await checkReal(id);
    if (withRealProof) await prove(id, 'real', REAL_BREAKS, 'real-story', 6);
    if (withStates && !withStatesProof) await checkStates(id);
    if (withStatesProof) await prove(id, 'states', STATE_BREAKS, 'states-console', 8);
    if (withMotion || withStory || withSheet || withCharts || withReal || withStates) continue;
    const before = failures.length;
    await checkDirection(id);
    console.log(`${id}: ${failures.length - before} failures`);
  }
  if (withExplorer) await checkExplorer();
} finally {
  await browser.close();
}

// A run for one direction keeps the results of the others.
let report = { directions: {} };
try { report = JSON.parse(await readFile(REPORT, 'utf8')); } catch { /* first run */ }
report.at = new Date().toISOString();
if (withMotion) report.motion = { ...report.motion, ...Object.fromEntries(ids.map((id) => [id, { failures: failures.filter((f) => f.direction === id) }])) };
if (withStory) report.story = { ...report.story, ...Object.fromEntries(ids.map((id) => [id, { failures: failures.filter((f) => f.direction === id && f.page === 'story') }])) };
if (withSheet && !withProof) report.sheet = { ...report.sheet, ...Object.fromEntries(ids.map((id) => [id, { failures: failures.filter((f) => f.direction === id && f.page === 'sheet') }])) };
if (withCharts && !withChartProof) report.charts = { ...report.charts, ...Object.fromEntries(ids.map((id) => [id, { failures: failures.filter((f) => f.direction === id && f.page === 'charts') }])) };
if (withReal && !withRealProof) report.real = { ...report.real, ...Object.fromEntries(ids.map((id) => [id, { failures: failures.filter((f) => f.direction === id && /^real/.test(f.page)) }])) };
if (withStates && !withStatesProof && !ONLY) report.states = { ...report.states, ...Object.fromEntries(ids.map((id) => [id, { failures: failures.filter((f) => f.direction === id && f.page === 'states') }])) };
if (!withMotion && !withStory && !withSheet && !withCharts && !withReal && !withStates) for (const id of ids) report.directions[id] = { states: 16, failures: failures.filter((f) => f.direction === id) };
if (withExplorer) report.explorer = { failures: failures.filter((f) => f.page === 'explorer') };
report.content = { ...report.content, ...hashes };
if (!withProof && !withChartProof && !withRealProof && !withStatesProof) await writeFile(REPORT, `${JSON.stringify(report, null, 1)}\n`);

for (const f of failures) console.log(`FAIL ${f.direction ?? ''} ${f.page} ${f.width ?? ''} ${f.theme ?? ''}${f.level ? ` ${f.level}` : ''} [${f.check}] ${f.detail}`);
console.log(`${states} states, ${failures.length} failures`);
process.exit(failures.length ? 1 : 0);
