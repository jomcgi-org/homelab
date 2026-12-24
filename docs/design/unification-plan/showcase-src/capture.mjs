#!/usr/bin/env node
// Takes the pictures of today and the facts for round six in one run, so that
// both come from the same moment. See HOOKS.md "Real pages".
//   node capture.mjs --runbook http://127.0.0.1:8080/ [--issue HOME-1] [--keep <dir>] [--profile <dir>]
// It opens three public pages of jomcgi.dev, one after the other, with GET
// only, and one runbook page of the harness on the loopback address. The
// browser cannot reach any other host. --keep also writes the raw data there.
//   node capture.mjs --units-from <dir>
// writes only content/real-units.json, from a folder that --keep wrote, with
// no browser and no network.
import { createRequire } from 'node:module';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.dirname(fileURLToPath(import.meta.url));
const EVIDENCE = path.join(ROOT, '..', 'evidence');
const SITE = 'https://jomcgi.dev';
const BOOK = 'FactoryCodexQuotaLow';
const SIZE = { width: 390, height: 844 }, SCALE = 2;
/** A WebP file is at most 16,383 px high. */
const TALLEST = 8100;
const LIMIT = 450_000;
/** Rows of each state that the snapshot holds. */
const ROWS = 8;
/** The markers of the content scan (projects/jomcgi-site/posts/public_content.py)
    that a title can hold. A row with one stays out of the picture and the facts. */
const MARKER = /\b(?:node|brick)-\d+\b|\/tmp\/claude-\d+|op:\/\/|\.svc\.cluster\.local|s3:\/\/|vaults\/[\w-]+\/items\/|\.internal\b|\b(?:10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])|192\.168)(?:\.\d{1,3}){2}\b/;

const options = {};
for (let args = process.argv.slice(2); args.length;) options[args.shift().replace(/^--/, '')] = args.shift();

const day = (iso) => new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', timeZone: 'UTC' });

/** content/real-units.json: one array for each square of the grid of today, in
    its order. A title with a marker stays empty, and the file counts it. An
    issue is linked to each other issue of the grid whose key stands in its
    title or its description. Only those keys leave the description. */
async function writeUnits({ url, at, squares, record }) {
  let empty = 0;
  const place = new Map(squares.map(([key], i) => [key, i]));
  const units = squares.map(([key, state]) => {
    const issue = record(key), find = (kind) => issue.timeline.findLast((e) => e.kind === kind), merged = find('merged');
    if (issue.state !== state) throw new Error(`${key} is ${state} in the grid and ${issue.state} in its record`);
    const title = MARKER.test(issue.title) ? '' : issue.title;
    if (!title) empty += 1;
    const links = [...new Set(`${issue.title}\n${issue.description}`.match(/\b[A-Z]+-\d+\b/g))].filter((k) => k !== key && place.has(k)).sort((a, b) => place.get(a) - place.get(b));
    return [key, state, title, day(issue.timeline.find((e) => e.kind === 'opened').at), ...(merged || links.length ? [merged ? day(merged.at) : ''] : []), ...(links.length ? [links] : [])];
  });
  const head = { note: `Written by capture.mjs. One array for each square of the grid at the address, in its order: key, state, title, day opened, day merged or empty, the keys of the issues that it names. A title with a marker of the content scan is empty.`, url, at, count: units.length, emptyTitles: empty };
  const text = `${JSON.stringify(head, null, 1).slice(0, -2)},\n "units": [\n${units.map((u) => JSON.stringify(u)).join(',\n')}\n]}\n`;
  await writeFile(path.join(ROOT, 'content', 'real-units.json'), text);
  console.log(`real-units.json ${units.length} units, ${empty} empty titles, ${units.reduce((n, u) => n + (u[5]?.length ?? 0), 0)} links, ${text.length} bytes; marker in ${MARKER.exec(text) ?? 'no text'}`);
}

if (options['units-from']) {
  const from = (name) => readFile(path.join(path.resolve(options['units-from']), name), 'utf8');
  const [html, data, pages] = [await from('story.html'), JSON.parse(await from('data.json')), JSON.parse(await from('pages.json'))];
  const { issues } = data['/data/factory/manifest.json'];
  await writeUnits({
    url: `${SITE}/factory`, at: pages.story.at, record: (key) => data[`/data/factory/${issues[key]}`],
    squares: [...html.matchAll(/<a\b[^>]* data-key="([^"]+)" data-state="([^"]+)"/g)].map((m) => [m[1], m[2]]),
  });
  process.exit(0);
}

if (!options.runbook) throw new Error('--runbook takes the address of the runbook harness; see HOOKS.md "Real pages"');

const browserRoot = process.env.SHOWCASE_BROWSER_ROOT;
if (!browserRoot) throw new Error('set SHOWCASE_BROWSER_ROOT; see HOOKS.md "Build and verify"');
const require = createRequire(path.join(browserRoot, 'package.json'));
const puppeteer = require('puppeteer-core');
const chromium = require('@sparticuz/chromium');
const c = chromium.default ?? chromium;
const browser = await puppeteer.launch({
  args: [...c.args, `--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE ${new URL(SITE).hostname} , EXCLUDE 127.0.0.1`],
  executablePath: await c.executablePath(), headless: 'shell',
  // With --profile a second run takes the records that it has from the disk.
  ...(options.profile && { userDataDir: path.resolve(options.profile) }),
});

const keep = options.keep && path.resolve(options.keep);
if (keep) await mkdir(keep, { recursive: true });
const log = { requests: 0, fromCache: 0, failed: {}, status: {}, methods: {}, hosts: {} };
const count = (where, key) => { where[key] = (where[key] ?? 0) + 1; };
/** The data that the pages fetched, by path. */
const fetched = new Map();
const pending = [];

async function openPage(url, { settle = true } = {}) {
  const tab = await browser.newPage();
  await tab.setViewport({ ...SIZE, isMobile: true, hasTouch: true, deviceScaleFactor: SCALE });
  await tab.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: 'light' }, { name: 'prefers-reduced-motion', value: 'reduce' }]);
  tab.on('request', (r) => {
    const { hostname, protocol } = new URL(r.url());
    if (!/^http/.test(protocol)) return;
    log.requests += 1;
    count(log.methods, r.method());
    count(log.hosts, hostname);
  });
  tab.on('requestfailed', (r) => count(log.failed, `${new URL(r.url()).hostname} ${r.failure()?.errorText}`));
  tab.on('response', (r) => {
    if (r.fromCache()) log.fromCache += 1;
    else count(log.status, r.status());
    const { pathname } = new URL(r.url());
    if (r.ok() && pathname.startsWith('/data/factory/') && !fetched.has(pathname)) pending.push(r.json().then((v) => fetched.set(pathname, v), () => {}));
  });
  const at = new Date().toISOString();
  await tab.goto(url, { waitUntil: 'load', timeout: 60_000 });
  // The page reads its records after it loads, and reads again each minute
  // what did not come. Wait until it is quiet and says that nothing is missing.
  for (const start = Date.now(); ; ) {
    await tab.waitForNetworkIdle({ idleTime: 2000, timeout: 180_000 });
    const missing = await tab.evaluate(() => (document.body.innerText.match(/not available|did not load/g) ?? []).length);
    if (!missing || !settle) break;
    if (Date.now() - start > 420_000) throw new Error(`${url}: ${missing} records did not load in 7 minutes`);
    console.log(`${Math.round((Date.now() - start) / 1000)} s: ${missing} notices of a missing record; ${await tab.evaluate(() => document.querySelector('h1')?.textContent)}`);
    await new Promise((r) => setTimeout(r, 15_000));
  }
  await tab.evaluate(() => document.fonts.ready);
  await Promise.all(pending);
  return { tab, at, url };
}

/** A picture of the whole page. It is taken in parts of one window, because
    one tall capture of /factory repeats its top. */
async function picture({ tab }, name, { cap = LIMIT, from } = {}) {
  // A part that sticks to the window prints once, at its own place.
  await tab.evaluate(() => { for (const el of document.querySelectorAll('body *')) { const p = getComputedStyle(el).position; if (p === 'sticky') el.style.position = 'static'; if (p === 'fixed') el.style.visibility = 'hidden'; } });
  const top = from ? await tab.evaluate((sel) => Math.round(document.querySelector(sel).getBoundingClientRect().top + scrollY), from) : 0;
  const whole = await tab.evaluate(() => document.documentElement.scrollHeight) - top, height = Math.min(whole, TALLEST);
  const parts = [];
  for (let y = top; y < top + height; y += SIZE.height) {
    await tab.evaluate((to) => { scrollTo({ top: to, behavior: 'instant' }); return new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))); }, y);
    // The last window can start above y.
    parts.push({ y: await tab.evaluate(() => scrollY) - top, src: await tab.screenshot({ type: 'png', encoding: 'base64' }) });
  }
  const lab = await browser.newPage();
  const { data, quality } = await lab.evaluate(async (list, w, h, scale, limit) => {
    const canvas = Object.assign(document.createElement('canvas'), { width: w * scale, height: h * scale }), ctx = canvas.getContext('2d');
    for (const { y, src } of list) {
      const img = new Image();
      img.src = `data:image/png;base64,${src}`;
      await img.decode();
      ctx.drawImage(img, 0, y * scale);
    }
    for (const q of [0.86, 0.8, 0.72, 0.64, 0.56, 0.48, 0.4, 0.32, 0.24, 0.16]) {
      const text = canvas.toDataURL('image/webp', q).split(',')[1];
      if (text.length * 0.75 <= limit || q === 0.16) return { data: text, quality: q };
    }
  }, parts, SIZE.width, height, SCALE, cap);
  await lab.close();
  const bytes = Buffer.from(data, 'base64');
  const file = path.join(EVIDENCE, `today-${name}-390.webp`);
  await writeFile(file, bytes);
  console.log(`today-${name}-390.webp ${SIZE.width * SCALE}×${height * SCALE} q${quality} ${Math.round(bytes.length / 1000)} kB${whole > height ? `, stops at ${height} of ${whole} px` : ''}`);
  return { file: `today-${name}-390.webp`, height, whole };
}
/** What the reader sees, as text. */
const words = ({ tab }) => tab.evaluate(() => document.body.innerText.replace(/\n{2,}/g, '\n').trim());

/** The rows of the list under one heading of /factory, as the reader sees them. */
const listOf = ({ tab }, id) => tab.evaluate((sel) => {
  const part = document.querySelector(sel).closest('section');
  return {
    title: part.querySelector('h2').textContent, count: part.querySelector('.count')?.textContent, shown: part.innerText.match(/\d+ of \d+ shown/)?.[0],
    rows: [...part.querySelectorAll('.records li')].map((li) => ({ key: li.querySelector('.key').textContent, title: li.querySelector('.record-title').textContent, end: li.querySelector('.record-meta').textContent })),
  };
}, id);
try {
  const out = {}, facts = { note: 'Written by capture.mjs. The pages real-runbook, real-story and real-work take each fact from this file.' };

  const story = await openPage(`${SITE}/factory`);
  // The picture and the facts leave out a row whose title holds a marker.
  const left = await story.tab.evaluate((source) => { let n = 0; for (const li of document.querySelectorAll('.records li')) if (new RegExp(source).test(li.textContent)) { li.remove(); n += 1; } return n; }, MARKER.source);
  out.story = { at: story.at, words: await words(story), picture: await picture(story, 'story') };
  out.work = { at: story.at, picture: await picture(story, 'work', { from: 'section:has(#work-in-progress)' }) };
  const lists = [await listOf(story, '#work-in-progress'), await listOf(story, 'section:has(#work-in-progress) + section .records')];
  facts.story = {
    url: story.url, at: story.at,
    ...await story.tab.evaluate(() => {
      const text = (el) => el?.textContent.trim();
      return {
        title: text(document.querySelector('h1')), lede: text(document.querySelector('.narrative p')),
        grid: text([...document.querySelectorAll('.floor p')].find((p) => /square/.test(p.textContent))),
        states: Object.fromEntries([...document.querySelectorAll('.floor li')].map((li) => [li.textContent.replace(/[\d,]+/, '').trim(), Number(li.textContent.match(/\d+/)[0])])),
        headings: [...document.querySelectorAll('h2')].map(text),
        project: { name: text(document.querySelector('.chapter h3')), state: text(document.querySelector('.chapter .state')), label: text(document.querySelector('.progress-label')) },
        figures: [...document.querySelectorAll('.measures figure')].map((f) => {
          const table = f.querySelector('.chart-values table');
          return {
            name: text(f.querySelector('figcaption span')), headline: text(f.querySelector('.chart-headline')), measured: f.innerText.match(/^\d+ \w+ measured$/m)?.[0],
            caption: text(table.caption), head: [...table.tHead.rows[0].cells].map(text), rows: [...table.tBodies[0].rows].map((r) => [...r.cells].map(text)),
          };
        }),
      };
    }),
    lists: lists.map(({ title, count, shown }) => ({ title, count, shown })),
  };
  // A date reads as the axis of today prints it.
  for (const f of facts.story.figures) for (const row of f.rows) row[0] = row[0].replace(/(?:Week of )?(\d{4}-\d\d-\d\d)/, (_, iso) => day(iso));
  if (keep) await writeFile(path.join(keep, 'story.html'), await story.tab.evaluate(() => document.documentElement.outerHTML));
  const squares = await story.tab.evaluate(() => [...document.querySelectorAll('.floor-grid a[data-key]')].map((a) => [a.dataset.key, a.dataset.state]));
  // One tap shows the rows of the first list that the page holds back.
  await story.tab.evaluate(() => [...document.querySelectorAll('button')].find((b) => /^Show all/.test(b.textContent) && b.closest('section').querySelector('#work-in-progress')).click());
  const progress = await listOf(story, '#work-in-progress');
  await story.tab.close();

  const none = await openPage(`${SITE}/factory/work`, { settle: false });
  out.none = { at: none.at, words: await words(none) };
  await none.tab.close();

  const manifest = fetched.get('/data/factory/manifest.json');
  const record = (key) => fetched.get(`/data/factory/${manifest.issues[key]}`);
  const all = Object.keys(manifest.issues).map(record);
  await writeUnits({ url: story.url, at: story.at, squares, record });
  const rounds = (issue) => issue.timeline.filter((e) => e.kind === 'review').length;
  const key = options.issue ?? all.find((i) => i.state === 'Shipped' && i.pullRequests.length === 1 && rounds(i) >= 3 && !MARKER.test(JSON.stringify(i))).key;
  const number = (k) => Number(k.split('-')[1]);
  const pick = {
    Working: progress.rows.filter((r) => r.end === 'Working').map((r) => r.key).slice(0, ROWS),
    'In review': progress.rows.filter((r) => r.end === 'In review').map((r) => r.key).slice(0, ROWS),
    Shipped: [...lists[1].rows.map((r) => r.key).slice(0, ROWS), key],
    Stopped: all.filter((i) => i.state === 'Stopped' && !MARKER.test(i.title)).map((i) => i.key).sort((a, b) => number(b) - number(a)).slice(0, ROWS),
  };
  const titles = all.map((i) => i.title).filter((t) => !MARKER.test(t));
  facts.work = {
    url: story.url, at: story.at,
    absent: { url: none.url, at: none.at, text: out.none.words.split('\n').slice(-3).join(' ') },
    total: all.length, leftOut: { picture: left, titles: all.length - titles.length },
    longest: titles.reduce((a, b) => (b.length > a.length ? b : a)),
    rows: Object.entries(pick).flatMap(([state, keys]) => keys.map((k) => {
      const issue = record(k), merged = issue.timeline.findLast((e) => e.kind === 'merged');
      return {
        key: k, title: issue.title, state, opened: day(issue.timeline.find((e) => e.kind === 'opened').at), ...(merged && { merged: day(merged.at) }),
        pullRequests: issue.pullRequests, reviews: rounds(issue),
      };
    })),
  };

  const issue = await openPage(`${SITE}/factory/issues/${key}`);
  out.issue = { at: issue.at, words: await words(issue), picture: await picture(issue, 'issue') };
  if (keep) await writeFile(path.join(keep, 'issue.html'), await issue.tab.evaluate(() => document.documentElement.outerHTML));
  await issue.tab.close();
  facts.issue = { url: issue.url, at: issue.at, ...record(key), words: out.issue.words };
  delete facts.issue.version;
  for (const e of facts.issue.timeline) delete e.sessionId;

  const book = await openPage(new URL(BOOK, options.runbook).href);
  out.runbook = { at: book.at, words: await words(book), picture: await picture(book, 'runbook') };
  await book.tab.close();
  facts.runbook = { page: BOOK, at: book.at, testValues: true, words: out.runbook.words, ...await (await fetch(new URL('/values.json', options.runbook))).json() };

  facts.requests = log;
  const file = path.join(ROOT, 'content', 'real-snapshot.json'), text = JSON.stringify(facts, null, 1);
  await writeFile(file, `${text}\n`);
  console.log(JSON.stringify(log), `${path.basename(file)} ${text.length} bytes; marker in ${MARKER.exec(text) ?? 'no text'}`);
  if (keep) {
    await writeFile(path.join(keep, 'pages.json'), JSON.stringify(out, null, 1));
    await writeFile(path.join(keep, 'data.json'), JSON.stringify(Object.fromEntries(fetched)));
  }
} finally {
  await browser.close();
}
