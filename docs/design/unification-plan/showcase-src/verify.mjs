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
/** Puts attributes on the root before the first script of the page runs. */
const withRoot = (tab, attrs) => tab.evaluateOnNewDocument((all) => new MutationObserver((_, eye) => { if (document.documentElement) { eye.disconnect(); for (const [k, v] of Object.entries(all)) document.documentElement.setAttribute(k, v); } }).observe(document, { childList: true }), attrs);
const withMarks = (tab, marks) => withRoot(tab, { 'data-marks': marks });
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
const withProof = flags.has('--prove');
const withSheet = flags.has('--sheet') || withProof;
const withExplorer = !withMotion && !withStory && !withSheet && (flags.has('--explorer') || !named.length);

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
  return { id: text('.row-id'), title: text('.row-title'), state: text('.state'), tone: row.querySelector('.state').dataset.state, facts: text('.row-facts'), spec: [...row.querySelectorAll('.spec > div')].map((d) => `${d.querySelector('dt').textContent.trim()}: ${d.querySelector('dd').textContent.trim()}`), actions: [...row.querySelectorAll('.actions .btn')].map((b) => b.textContent.trim()), rect: { left, top, right, bottom } };
};
const unlike = (a, b) => { const [x, y] = [a, b].map((s) => s.split('\n')), i = x.findIndex((l, k) => l !== y[k]); return `"${x[i]}" is now "${y[i]}"`.replace(/\s+/g, ' ').slice(0, 300); };
const near = (a, b, sides, room = 2) => sides.every((side) => Math.abs(a[side] - b[side]) <= room);
const spans = (r) => `${r.left.toFixed(1)}..${r.right.toFixed(1)} by ${r.top.toFixed(1)}..${r.bottom.toFixed(1)}`;

/** One console page, with the driver's answers to it. */
async function openBoard(id, size, { theme = 'light', level = 'quiet', features = [], attrs = SHEET_ON, html, script = true } = {}) {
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
  await tab.goto(`${html ?? specimen(id, 'console')}?theme=${theme}&motion=${level}&rate=1`, { waitUntil: 'load' });
  // The numbers above the board draw when they come into view: see them first.
  if (script) { if (level === 'plotted') await tab.evaluate(scrollThrough); await calm(tab); }
  const summary = (row) => `.row[data-id="${row}"] summary`;
  const spot = (sel, dx = 0.5) => tab.$eval(sel, (e, x) => { const r = e.getBoundingClientRect(); return [r.left + r.width * x, r.top + r.height / 2]; }, dx);
  const press = async (sel, dx) => { const at = await spot(sel, dx); await (phone ? tab.touchscreen.tap(...at) : tab.mouse.click(...at)); };
  /** Shows the first row of a panel in the middle of the window. */
  const goTo = async (panel) => {
    const row = await tab.evaluate((name) => {
      const el = [...document.querySelectorAll('[role="tabpanel"][data-name]')].find((p) => p.dataset.name.startsWith(name));
      if (el.hidden) document.getElementById(el.getAttribute('aria-labelledby')).click();
      const first = el.querySelector('.row:not([hidden])');
      first.scrollIntoView({ block: 'center', behavior: 'instant' });
      return first.dataset.id;
    }, panel);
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

/** Opens and closes a row of each panel, with every frame that matters. */
async function sheetPass(id, o, bad) {
  const page = await openBoard(id, o.size, o);
  const { tab, errors, phone } = page;
  const worst = { open: 0, close: 0, page: 0 };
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
    if (got.spec.length !== 4 || got.spec.join() !== want.spec.join()) say('content', `the facts are ${got.spec.join(', ')}`);
    if (!want.actions.length || got.actions.join() !== want.actions.join()) say('content', `the actions are ${got.actions.join(', ')}, not ${want.actions.join(', ')}`);
    const at = ROUTE.indexOf(panel), stops = ROUTE.map((name, i) => `${name} ${i < at ? 'done' : i === at ? 'now' : 'next'}`);
    if (got.route.join() !== stops.join() || got.current !== panel) say('route', `the route is ${got.route.join(', ')}, current ${got.current || 'none'}`);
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
    if (height === 560 && got.view.high - got.view.seen < 40) say('band', 'the body does not scroll in a low window');
    await tab.$eval('.sheet-view', (e) => { e.scrollTop = 9999; });
    await settle(tab);
    await low('at the end');
    await tab.$eval('.sheet-view', (e) => { e.scrollTop = 0; });

    // 4. The focus is in the sheet, and Tab stays there both ways.
    if (!got.focus) say('focus', 'the focus is not in the sheet');
    for (const shift of [false, true]) {
      if (shift) await tab.keyboard.down('Shift');
      let out = false;
      const seen = new Set();
      for (let i = 0; i < 8; i++) { await tab.keyboard.press('Tab'); const now = await tab.evaluate(() => (document.activeElement.closest('.sheet') ? document.activeElement.textContent.trim() : null)); if (now === null) out = true; else seen.add(now); }
      if (shift) await tab.keyboard.up('Shift');
      if (out) say('focus', `${shift ? 'Shift Tab' : 'Tab'} leaves the sheet`);
      if (seen.size !== want.actions.length + 1) say('focus', `Tab finds ${seen.size} controls`);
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
        if (!hit.closest('button')) return { x, y };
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
  const row = await page.goTo('Running'), marks = await boardMarks(tab);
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
  const row = await page.goTo('Running'), marks = await boardMarks(tab);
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
  const page = await openBoard(id, o.size, o), { tab } = page, row = await page.goTo('Running');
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
  const page = await openBoard(id, o.size, { ...o, script: o.way !== 'no script', attrs: o.way === 'no attribute' ? others : o.way === 'tall frame' ? { ...SHEET_ON, 'data-embedded': '' } : SHEET_ON }), { tab } = page;
  if (o.way === 'no script') {
    // A page with no script shows one panel after the other.
    const name = await tab.$eval('[role="tabpanel"]:not([hidden]) .row', (e) => { e.scrollIntoView({ block: 'center' }); return e.dataset.id; });
    await page.press(page.summary(name));
    await sleep(300);
    if (!await tab.$eval(`.row[data-id="${name}"] details`, (e) => e.open)) bad('off', 'the row does not fold open');
  } else {
    const row = await page.goTo('Running');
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
async function proveSheet(id) {
  const files = { page: path.join(ROOT, 'dist', `${id}-console.html`), frame: path.join(ROOT, '..', 'survey-round-4.html'), artifact: path.join(ROOT, 'dist', 'survey-round-4-artifact.html') };
  const broken = path.join(tmpdir(), `showcase-sheet-${process.pid}.html`);
  for (const [number, check, what, edits, job, kind = 'page'] of BREAKS) {
    states++;
    let html = await readFile(files[kind], 'utf8');
    for (const [from, to] of edits) {
      // In the explorer the piece is a JSON string.
      const [a, b] = kind === 'page' ? [from, to] : [from, to].map((s) => JSON.stringify(s).slice(1, -1));
      if (!html.includes(a)) throw new Error(`the page has no "${from}"`);
      html = html.replace(a, () => b);
    }
    await writeFile(broken, html);
    const found = [];
    await job(id, String(pathToFileURL(broken)), (name, detail) => found.push({ name, detail }), broken).catch((e) => found.push({ name: 'script', detail: String(e) }));
    const hit = found.find((f) => f.name === check);
    if (!hit) fail({ direction: id, page: 'sheet', level: 'proof' }, `${number} ${check}`, `it does not see: ${what}. It found ${found.map((f) => f.name).join(', ') || 'nothing'}`);
    console.log(`${id} proof ${number} ${check}, ${what}: ${hit ? `seen, "${hit.detail.slice(0, 130)}"` : 'NOT SEEN'}`);
  }
  await rm(broken, { force: true });
}

/* ---- Run ------------------------------------------------------------- */

await mkdir(EVIDENCE, { recursive: true });
try {
  for (const id of ids) {
    if (withMotion) await checkMotion(id);
    if (withStory) await checkStory(id);
    if (withSheet && !withProof) await checkSheet(id);
    if (withProof) await proveSheet(id);
    if (withMotion || withStory || withSheet) continue;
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
if (!withMotion && !withStory && !withSheet) for (const id of ids) report.directions[id] = { states: 16, failures: failures.filter((f) => f.direction === id) };
if (withExplorer) report.explorer = { failures: failures.filter((f) => f.page === 'explorer') };
report.content = { ...report.content, ...hashes };
if (!withProof) await writeFile(REPORT, `${JSON.stringify(report, null, 1)}\n`);

for (const f of failures) console.log(`FAIL ${f.direction ?? ''} ${f.page} ${f.width ?? ''} ${f.theme ?? ''}${f.level ? ` ${f.level}` : ''} [${f.check}] ${f.detail}`);
console.log(`${states} states, ${failures.length} failures`);
process.exit(failures.length ? 1 : 0);
