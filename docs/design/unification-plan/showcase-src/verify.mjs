#!/usr/bin/env node
// Checks SPEC.md section 11 in headless Chromium and writes contact sheets.
//   node verify.mjs                 every direction and the explorer
//   node verify.mjs ink manual      these directions only
//   node verify.mjs --explorer      the explorer only
//   --no-sheets                     skip the contact sheets
//   node verify.mjs survey --motion the motion layer of these directions only
//   node verify.mjs survey --story  the story page of these directions only
//   --before <dir>                  with --motion: also compare the page without
//                                   data-motion with <page>-<width>-<theme>.png
// The browser packages come from SHOWCASE_BROWSER_ROOT; see HOOKS.md.
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ROOT = path.dirname(fileURLToPath(import.meta.url));
const EVIDENCE = path.join(ROOT, '..', 'evidence');
const REPORT = path.join(ROOT, 'verify-report.json');
const PAGES = ['report', 'explainer', 'decision', 'console'];
const THEMES = ['light', 'dark'];
/** The marks that a direction can switch on, for a second pass. */
const MARKS = { survey: 'marker overprint' };
/** Puts the marks on the root before the first script of the page runs. */
const withMarks = (tab, marks) => tab.evaluateOnNewDocument((m) => new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); document.documentElement.dataset.marks = m; } }).observe(document, { childList: true }), marks);
const VIEWPORTS = { 390: { width: 390, height: 844, isMobile: true, hasTouch: true }, 1360: { width: 1360, height: 900 } };
const DEAD_ROWS = 211;
const SHEET_LIMIT = 400_000;

const args = process.argv.slice(2);
const beforeAt = args.indexOf('--before');
const BEFORE = beforeAt < 0 ? null : args.splice(beforeAt, 2)[1];
const flags = new Set(args.filter((a) => a.startsWith('--')));
const all = JSON.parse(await readFile(path.join(ROOT, 'directions.json'), 'utf8')).map((d) => d.id);
const named = args.filter((a) => !a.startsWith('--'));
const unknown = named.filter((id) => !all.includes(id));
if (unknown.length) throw new Error(`unknown direction: ${unknown.join(', ')}`);
const ids = named.length ? named : flags.has('--explorer') ? [] : all;
const withMotion = flags.has('--motion');
const withStory = flags.has('--story');
const withExplorer = !withMotion && !withStory && (flags.has('--explorer') || !named.length);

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

  /** The action bar is at the bottom of the specimen's viewport after a scroll. */
  const stuck = async (tab, at) => (await specimenOf(tab, at)).evaluate(async () => {
    scrollTo(0, 500);
    await new Promise((r) => setTimeout(r, 200));
    return { y: scrollY, gap: Math.round(innerHeight - document.querySelector('.actionbar').getBoundingClientRect().bottom), height: innerHeight, width: innerWidth };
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
    const late = await tab.evaluate((ms) => {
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
    }, text);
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

/* ---- Run ------------------------------------------------------------- */

await mkdir(EVIDENCE, { recursive: true });
try {
  for (const id of ids) {
    if (withMotion) await checkMotion(id);
    if (withStory) await checkStory(id);
    if (withMotion || withStory) continue;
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
if (!withMotion && !withStory) for (const id of ids) report.directions[id] = { states: 16, failures: failures.filter((f) => f.direction === id) };
if (withExplorer) report.explorer = { failures: failures.filter((f) => f.page === 'explorer') };
report.content = { ...report.content, ...hashes };
await writeFile(REPORT, `${JSON.stringify(report, null, 1)}\n`);

for (const f of failures) console.log(`FAIL ${f.direction ?? ''} ${f.page} ${f.width ?? ''} ${f.theme ?? ''}${f.level ? ` ${f.level}` : ''} [${f.check}] ${f.detail}`);
console.log(`${states} states, ${failures.length} failures`);
process.exit(failures.length ? 1 : 0);
