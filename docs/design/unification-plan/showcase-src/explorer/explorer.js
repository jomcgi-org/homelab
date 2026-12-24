/* Explorer. State lives in the URL hash; the shortlist in localStorage.

   Data contract (the JSON in #data, written by build.mjs):
     pages[]       { id, tab, title, colourway, html, attrs? }: attrs go on
                   the root after those of the entry, and win
     directions[]  a directions.json entry + { fonts: [family], css, grammar }
                   css = @layer order and tokens, grammar = directions/<id>.css
     base          { css, grammar } of a round: its entries share them
     pieces        { css, js }
     motion        optional { js }: the motion layer, a script of its own
     story         optional { js }: the story piece, for the page "story"
     sheet         optional { js }: the sheet piece, for a page with rows
     fonts         { family: [{ css: "font-family:..;..", data: base64 }] }
     pictures      optional { page id: [{ src, width, height, line, alt }] }:
                   an entry with picture: true shows these in place of the
                   page, each under its line. A picture answers no touch.
     others        optional { page id: page }: an entry with pages:
                   { page id: other id } shows the other page under that tab.
     round         optional. Another list for the same shell: { noun, plural,
                   count, start, startWide, store, motion, labels, screens,
                   gap, content }. gap: px between two first screens on a
                   wide window. content: what the note says of the content.
                   An entry of directions[] can then carry { base, attrs,
                   moves }: the direction that draws it, and more attributes
                   for its root. screens: on a wide screen every specimen
                   of view One is a viewport specimen that fits the window,
                   the desktop page too, for a piece that needs a window of
                   its own. wide: columns of desktop first screens that fit
                   a wide window. An entry can have its connection: c,
                   and one page: single.

   A specimen is one of two documents:
     viewport   a real screen: fixed size, its own scroll, a fixed action bar.
     tall       data-embedded: as tall as its content, no scroll of its own.

   Messages to a specimen:   { type: "specimen:set", theme?, connection?, rate? }
                             { type: "specimen:go", place }        viewport
                             { type: "specimen:arrive" }   the frame shows now
                             { type: "specimen:replay" }
   Messages from a specimen: { type: "specimen:ready", id }        painted once
                             { type: "specimen:height", id, height }   tall
                             { type: "specimen:key", id, key }
                             { type: "specimen:place", id, place }     viewport
                             { type: "specimen:touch", id } */
(() => {
  'use strict';
  const data = JSON.parse(document.getElementById('data').textContent);
  const root = document.documentElement;
  const $ = (id) => document.getElementById(id);
  const el = (tag, props = {}, ...kids) => {
    const node = Object.assign(document.createElement(tag), props);
    node.append(...kids);
    return node;
  };
  const byId = (list, id) => list.find((x) => x.id === id);

  /** In a host frame the frame can grow to fit this page. Nothing here may
      then take a size from the height of the window. A host that gives the
      page a screen of a fixed size says so with data-host="screen" on the
      root: the page then fills that screen, as it does in its own tab. */
  const hosted = window.self !== window.top && root.dataset.host !== 'screen';
  root.toggleAttribute('data-hosted', hosted);
  const HOSTED_SCREEN = 760;

  /** The list that this file shows. Round one is ten directions. A later
      round names its own list in data.round. */
  const R = { noun: 'direction', plural: 'directions', count: 'ten', store: 'showcase-shortlist', ...data.round };
  const ALL = `${R.count[0].toUpperCase()}${R.count.slice(1)} ${R.plural}`;

  /* ---- State --------------------------------------------------------- */

  const CHOICES = {
    d: data.directions.map((d) => [d.id, `${d.number} ${d.name}`]),
    a: data.pages.map((p) => [p.id, p.tab]),
    v: [['one', 'One'], ...(data.pages.length > 2 ? [['four', data.pages.length === 3 ? 'Three pages' : 'Four pages']] : []), ['ten', ALL]],
    t: [['light', 'Light'], ['dark', 'Dark'], ['both', 'Both']],
    f: [['phone', 'Phone'], ['desktop', 'Desktop']],
    c: [['live', 'Live'], ['offline', 'Offline']],
    r: [['1', 'Full'], ['0.5', 'Half'], ['0.25', 'Quarter']],
  };
  /* "both" is the default. Where two devices do not fit, it means the theme of
     the system. */
  const state = { d: R.start ?? data.directions[0].id, a: data.pages[0].id, t: 'both', f: 'phone', v: 'one', c: 'live', ...(R.motion ? { r: '1' } : {}) };

  const systemDark = matchMedia('(prefers-color-scheme: dark)');
  const phoneForm = matchMedia('(max-width: 759px)');
  const roomForBoth = matchMedia('(min-width: 1180px)');
  const bothFits = () => state.v === 'one' && roomForBoth.matches;
  const theme = () => (state.t === 'both' ? (systemDark.matches ? 'dark' : 'light') : state.t);
  const themes = () => (state.t === 'both' && bothFits() ? ['light', 'dark'] : [theme()]);

  function readHash() {
    const params = new URLSearchParams(location.hash.slice(1));
    const change = {};
    for (const [key, options] of Object.entries(CHOICES)) {
      if (!(key in state)) continue;
      const value = params.get(key);
      if (options.some(([id]) => id === value)) change[key] = value;
    }
    return change;
  }
  const entry = (id = state.d) => byId(data.directions, id);
  function take(change) {
    const { c } = entry(change.d);
    if (c !== entry().c) state.c = c ?? 'live';
    Object.assign(state, change);
  }
  const scrolls = {};
  function set(change) {
    const view = state.v;
    scrolls[view] = scrollY;
    // A picture or another page has other parts: start at the top.
    if ((data.pictures || data.others) && change.d && change.d !== state.d) toTop();
    take(change);
    const hash = `#${new URLSearchParams(state)}`;
    // A new view is a step in the history: Back returns from One to the grid.
    try { if (location.hash !== hash) history[view === state.v || hosted ? 'replaceState' : 'pushState'](null, '', hash); } catch { /* a srcdoc host: the state lasts for this visit */ }
    render();
  }
  function followHash() {
    scrolls[state.v] = scrollY;
    take(readHash());
    render();
  }

  /* ---- Shortlist ------------------------------------------------------ */

  const STORE = R.store;
  let marks = {};
  try { marks = JSON.parse(localStorage.getItem(STORE)) ?? {}; } catch { /* no storage: marks last for this visit */ }
  function mark(id, value) {
    marks[id] = marks[id] === value ? undefined : value;
    try { localStorage.setItem(STORE, JSON.stringify(marks)); } catch { /* see above */ }
    document.querySelectorAll('.said').forEach((s) => s.replaceChildren());
    renderMarks();
  }
  const marked = (value) => data.directions.filter((d) => marks[d.id] === value);
  function picks() {
    const keep = marked('keep'), drop = marked('drop');
    const names = (list) => list.map((d) => `${d.number} ${d.name}`).join(', ') || 'none';
    return `Keep: ${names(keep)}. Drop: ${names(drop)}. Undecided: ${data.directions.length - keep.length - drop.length}.`;
  }
  async function copyPicks(said) {
    const text = picks();
    let ok = false;
    try { await navigator.clipboard.writeText(text); ok = true; } catch { /* blocked: try the old way, then show the line */ }
    if (ok) return said.replaceChildren(`Copied. ${text}`);
    const box = el('textarea', { value: text, readOnly: true, rows: 2, ariaLabel: 'Your picks' });
    said.replaceChildren('Copy this line:', box);
    box.style.height = `${box.scrollHeight + 2}px`;
    box.focus();
    box.select();
    try { ok = document.execCommand('copy'); } catch { /* the box stays */ }
    if (ok) said.firstChild.textContent = 'Copied:';
  }

  /* ---- Specimen documents --------------------------------------------- */

  /** Runs inside each specimen, after pieces.js. */
  function bridge(cfg) {
    const doc = document.documentElement;
    const tell = (type, more) => parent.postMessage({ type: `specimen:${type}`, id: cfg.id, ...more }, '*');
    if (cfg.offline) window.Pieces?.setConnection('offline');
    if (cfg.viewport) {
      // A place is "part 3, 40% through it". The parts are the same in every
      // direction, so a reader stays at one part when the direction changes.
      const tops = () => [...document.querySelectorAll('.hero, .section, .foot')].map((e) => e.getBoundingClientRect().top + scrollY);
      const end = () => doc.scrollHeight - innerHeight;
      let own = -1;
      const go = (place) => {
        const t = tops(), i = Math.floor(place);
        const y = place === 0 ? 0 : place < 0 ? end() : t[i] + (place - i) * ((t[i + 1] ?? doc.scrollHeight) - t[i]);
        scrollTo({ top: y || 0, behavior: 'instant' });
        own = scrollY;
      };
      const place = () => {
        if (scrollY <= 0) return 0;
        if (scrollY >= end() - 1) return -1;
        const t = tops(), i = t.findLastIndex((y) => y <= scrollY + 0.5);
        return i < 0 ? 0 : i + Math.min(0.999, (scrollY - t[i]) / ((t[i + 1] ?? doc.scrollHeight) - t[i]));
      };
      addEventListener('scroll', () => { if (Math.abs(scrollY - own) > 1) tell('place', { place: place() }); own = -1; }, { passive: true });
      addEventListener('message', (e) => {
        if (e.source !== parent) return;
        if (e.data?.type === 'specimen:go') go(e.data.place);
        if (e.data?.type !== 'specimen:set') return;
        if ('theme' in e.data) window.Pieces?.setTheme(e.data.theme);
        if ('connection' in e.data) window.Pieces?.setConnection(e.data.connection);
      });
      addEventListener('keydown', (e) => {
        if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || e.target.matches('input, select, textarea')) return;
        if (e.key.startsWith('Arrow') && e.target.closest('pre, .table-wrap')) return;
        tell('key', { key: e.key });
      });
      cfg.start = () => go(cfg.place);
    }
    if (cfg.picture && !cfg.viewport) new ResizeObserver(() => tell('height', { height: document.body.offsetHeight })).observe(document.body);
    // A page with a motion layer waits for the explorer to show its frame.
    if (cfg.rate && cfg.rate !== '1') window.Motion?.rate?.(+cfg.rate);
    addEventListener('message', (e) => {
      if (e.source !== parent || !window.Motion) return;
      if (e.data?.type === 'specimen:arrive') window.Motion.arrive?.();
      if (e.data?.type === 'specimen:replay') window.Motion.replay?.();
      if (e.data?.type === 'specimen:set' && +e.data.rate > 0) window.Motion.rate?.(+e.data.rate);
    });
    addEventListener('pointerdown', () => tell('touch'), { passive: true });
    // Ready means: fonts in, charts drawn again with them, place found. The
    // explorer shows the frame only now, so nothing moves after first paint.
    const wait = (ms) => new Promise((r) => setTimeout(r, ms));
    const frame = () => Promise.race([new Promise((r) => requestAnimationFrame(r)), wait(60)]);
    void document.body.offsetHeight;
    Promise.race([Promise.all([document.fonts.ready, ...[...document.images].map((i) => i.decode().catch(() => {}))]), wait(2500)]).then(frame).then(frame).then(() => { cfg.start?.(); tell('ready'); });
  }

  const fontCss = (families) => families.flatMap((f) => data.fonts[f].map((face) => `@font-face{${face.css};src:url(data:font/woff2;base64,${face.data}) format("woff2")}`)).join('');
  const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;');
  /** An entry can show another page under a tab. */
  const shownAs = (d, page) => data.others?.[d.pages?.[page.id]] ?? page;
  function documentFor(item) {
    const { id, d, tall } = item, page = shownAs(d, item.page), { css, grammar } = data.base ?? d;
    // A page can set an attribute again: a console keeps the quiet level.
    const more = Object.entries({ ...d.attrs, ...page.attrs }).map(([k, v]) => ` ${k}="${v}"`).join('') + (R.motion ? ' data-motion-hold' : '');
    const attrs = `lang="en" ${tall ? `data-embedded data-frame="${id}" ` : ''}data-direction="${d.base ?? d.id}" data-page="${page.id}" data-colourway="${page.colourway}" data-theme="${item.theme}"${more}`;
    // A phone has no scrollbar that takes width. In the full-screen phone view
    // a scroll must not pull the page that holds the frame.
    const screen = tall ? '' : `html{scrollbar-width:none;overscroll-behavior:${phoneForm.matches && !hosted ? 'contain' : 'auto'}}`;
    const cfg = { id, picture: !!d.picture, viewport: !tall, offline: sentTo(item).connection === 'offline', place, rate: state.r };
    item.sent = sentTo(item);
    if (d.picture) {
      const parts = data.pictures[page.id].map((p) => `<section class="section"><p>${esc(p.line)}</p><img src="${p.src}" width="${p.width}" height="${p.height}" alt="${esc(p.alt)}"></section>`).join('');
      return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>${esc(`${page.title} · ${d.name}`)}</title><style>body{margin:0 auto;max-width:390px;color:#1b1b1b;background:#fff;font:14px/1.45 system-ui,sans-serif}p{margin:0;padding:10px 16px;background:#e9e9e6}img{display:block;width:100%;height:auto}${screen}</style></head><body>${parts}<script>(${bridge})(${JSON.stringify(cfg)})<\/script></body></html>`;
    }
    return `<!doctype html><html ${attrs}><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>${esc(`${page.title} · ${d.name}`)}</title><style>${fontCss(d.fonts)}</style><style>${css}</style><style>${data.pieces.css}</style><style>${grammar}</style><style>${screen}</style></head><body>${page.html}<script>${data.pieces.js}<\/script>${data.motion ? `<script>${data.motion.js}<\/script>` : ''}${data.story && page.id === 'story' ? `<script>${data.story.js}<\/script>` : ''}${data.sheet && page.html.includes('class="rows"') ? `<script>${data.sheet.js}<\/script>` : ''}<script>(${bridge})(${JSON.stringify(cfg)})<\/script></body></html>`;
  }

  /* ---- Frames --------------------------------------------------------- */

  const WIDTH = { phone: 390, desktop: 1360 };
  const SCREEN = { phone: 844, desktop: 900 };
  let serial = 0;
  /** The place in the page, shared by the frames of view One. */
  let place = 0;
  /** A new page starts at its top. The frames of the page before it stay on
      screen until the new ones are ready, and such a frame can still move: its
      place is the place of another page, so render() takes its say away. */
  let fresh = false;
  const toTop = () => { place = 0; fresh = true; };
  /** id -> item */
  const live = new Map();

  /* Two documents load at a time, and only near the screen, so a grid of ten
     does not block a tap. */
  const queue = [];
  let busy = 0;
  function pump() {
    while (busy < 2 && queue.length) {
      const item = queue.shift();
      if (!item.iframe.isConnected) continue;
      busy++;
      const timer = setTimeout(() => item.release(), 3000);
      item.release = () => { clearTimeout(timer); item.release = () => {}; busy--; pump(); };
      item.iframe.srcdoc = documentFor(item);
    }
  }
  const lazy = new IntersectionObserver((entries) => {
    for (const e of entries) if (e.isIntersecting) { lazy.unobserve(e.target); queue.push(e.target.item); }
    pump();
  }, { rootMargin: '500px', scrollMargin: '500px' });

  /** plan() gives { width, height, scale } in px of the specimen. A tall
      specimen has no height: it reports one. */
  function frame(d, page, { theme: tone = theme(), tall = false, eager = false, still = false, plan, onReady }) {
    const id = `f${++serial}`;
    const iframe = el('iframe', { title: `${shownAs(d, page).tab} in ${d.name}, ${tone}` });
    if (tall || still) iframe.setAttribute('scrolling', 'no');
    if (still) { iframe.inert = true; iframe.tabIndex = -1; }
    iframe.dataset.state = 'loading';
    const box = el('div', { className: 'frame' }, iframe);
    const item = { id, d, page, theme: tone, tall, plan, onReady, iframe, box, release() {} };
    box.item = item;
    live.set(id, item);
    if (eager) queue.unshift(item);
    else lazy.observe(box);
    return box;
  }
  /** Sizes every frame. It runs before a document loads, and on a resize. */
  function fit() {
    for (const { box, iframe, plan, tall, content } of live.values()) {
      if (!box.isConnected) continue;
      const { width, scale, height } = plan();
      const h = tall ? content ?? SCREEN[state.f] * 3 : height;
      Object.assign(iframe.style, { width: `${width}px`, height: `${h}px`, transform: scale === 1 ? '' : `scale(${scale})` });
      box.style.width = scale === 1 ? '' : `${width * scale}px`;
      box.style.height = `${Math.round(h * scale)}px`;
    }
  }
  function discard(node) {
    for (const [id, item] of live) if (node.contains(item.iframe)) { live.delete(id); lazy.unobserve(item.box); item.release(); }
    node.remove();
  }

  const tellFrame = (item, message) => item.iframe.contentWindow?.postMessage(message, '*');
  /** What a live document follows by message. */
  const sentTo = (item) => ({ theme: item.theme, connection: item.d.id === state.d ? state.c : item.d.c ?? state.c, ...(R.motion ? { rate: state.r } : {}) });
  function update(item) {
    const now = sentTo(item);
    if (item.iframe.dataset.state !== 'ready' || Object.keys(now).every((k) => item.sent[k] === now[k])) return;
    item.sent = now;
    tellFrame(item, { type: 'specimen:set', ...now });
  }
  /** The frames on screen start their motion together, when no document
      loads, so two devices or a grid of levels can be compared. */
  function arrive() {
    if (!R.motion || busy || queue.length) return;
    for (const item of live.values()) {
      if (item.arrived || item.iframe.dataset.state !== 'ready' || item.box.closest('[data-pending]')) continue;
      item.arrived = true;
      tellFrame(item, { type: 'specimen:arrive' });
    }
  }
  function replay() {
    const { c } = entry();
    if (c) set({ c });
    for (const item of live.values()) if (item.arrived) tellFrame(item, { type: 'specimen:replay' });
  }
  addEventListener('message', ({ data: m, source }) => {
    const item = live.get(m?.id);
    if (!item || source !== item.iframe.contentWindow) return;
    if (m.type === 'specimen:key') onKey(m.key);
    if (m.type === 'specimen:touch') togglePanel(false);
    if (m.type === 'specimen:height' && item.tall && item.content !== m.height) {
      item.content = m.height;
      fit();
    }
    if (m.type === 'specimen:place' && state.v === 'one' && !item.past && !item.box.closest('[data-pending]')) {
      place = m.place;
      for (const other of live.values()) if (other !== item && !other.tall) tellFrame(other, { type: 'specimen:go', place });
    }
    if (m.type === 'specimen:ready') {
      item.iframe.dataset.state = 'ready';
      update(item);
      item.release();
      item.onReady?.();
      arrive();
    }
  });

  /* ---- Views ---------------------------------------------------------- */

  const stage = $('stage'), frames = $('frames'), bar = document.querySelector('.bar');
  const pageWidth = () => root.clientWidth;
  /** The height that the chrome leaves on a phone. */
  const screenHeight = () => (hosted ? HOSTED_SCREEN : Math.max(320, Math.floor(innerHeight - bar.offsetHeight)));
  const cap = (name, fact) => el('p', { className: 'cap' }, el('b', { textContent: name }), el('span', { textContent: fact }));
  const deskScale = (count) => Math.min(1, (frames.clientWidth - 24 * (count - 1)) / count / WIDTH.desktop);

  /** One: the old specimen stays on screen until the new one is ready. */
  function viewOne() {
    const d = entry(), page = byId(data.pages, state.a);
    const phone = phoneForm.matches, desk = state.f === 'desktop';
    const wide = desk && !phone, tall = wide && !R.screens;
    const tones = themes();
    const next = el('div', { className: 'set' });
    next.toggleAttribute(wide ? 'data-desk' : 'data-device', true);
    const [shown, ...stale] = frames.children;
    stale.forEach(discard);
    const top = frames.getBoundingClientRect().top + scrollY - bar.offsetHeight;
    const share = tall && scrollY > top ? (scrollY - top) / frames.offsetHeight : 0;
    let waits = tones.length;
    const onReady = () => {
      if (--waits || !next.isConnected) return;
      if (shown) discard(shown);
      next.removeAttribute('data-pending');
      if (share) scrollTo(0, place === 0 ? top : top + share * frames.offsetHeight);
    };
    const plan = () => {
      if (tall) return { width: WIDTH.desktop, scale: deskScale(tones.length) };
      // A screen of its own: as high as the window leaves, a desktop at most.
      if (wide) return { width: WIDTH.desktop, height: Math.min(SCREEN.desktop, Math.floor((screenHeight() - 48) / deskScale(tones.length))), scale: deskScale(tones.length) };
      if (!phone) return { width: WIDTH.phone, height: R.screens ? Math.max(560, Math.min(SCREEN.phone, screenHeight() - 64)) : SCREEN.phone, scale: 1 };
      const scale = desk ? pageWidth() / WIDTH.desktop : 1;
      return { width: pageWidth() / scale, height: screenHeight() / scale, scale };
    };
    for (const tone of tones) {
      const word = tone === 'dark' ? 'Dark' : 'Light';
      const caption = cap(word, wide ? '' : `${WIDTH.phone} by ${SCREEN.phone}`);
      if (wide) caption.lastChild.dataset.scale = '';
      else if (R.screens) caption.lastChild.dataset.size = '';
      const box = frame(d, page, { theme: tone, tall, eager: true, plan, onReady });
      next.append(el('div', { className: 'cell' }, ...(wide ? [caption, box] : [box, caption])));
    }
    next.toggleAttribute('data-pending', !!shown);
    frames.append(next);
  }

  /** A grid of first screens. A tap opens one. */
  function index(cells, cols) {
    const grid = el('div', { className: 'grid' });
    grid.style.setProperty('--cols', cols);
    const gap = phoneForm.matches ? 12 : R.gap ?? 24;
    grid.style.columnGap = `${gap}px`;
    const width = WIDTH[state.f], height = SCREEN[state.f];
    // A screen is never larger than life: its size is part of what the reader judges.
    const plan = () => {
      const most = R.wide && state.f === 'desktop' ? Math.max(0.23, (screenHeight() - 200) / 2 / height) : 1;
      grid.style.setProperty('--cell', `${width * most}px`);
      return { width, height, scale: Math.min(most, (frames.clientWidth - gap * (cols - 1)) / cols / width) };
    };
    for (const { d, page, name, key, value } of cells) {
      const open = el('button', { type: 'button', className: 'open', ariaLabel: `Open ${name}` });
      open.addEventListener('click', () => { toTop(); set({ [key]: value, v: 'one' }); });
      const cell = el('div', { className: 'cell' }, cap(name, ''), frame(d, page, { still: true, plan }), open);
      cell.dataset[key] = value;
      if (key === 'd') cell.querySelector('.cap').lastChild.className = 'cap-mark';
      grid.append(cell);
    }
    frames.append(grid);
  }
  /** Two columns on a phone, four in a wider column such as a host frame. */
  const phoneCols = () => (state.f === 'desktop' ? 1 : innerWidth >= 560 ? 4 : 2);
  function viewFour() {
    const d = entry();
    if (phoneForm.matches) return index(data.pages.map((page) => ({ d, page, name: page.tab, key: 'a', value: page.id })), phoneCols());
    const strip = el('div', { className: 'strip' });
    const width = WIDTH[state.f], across = state.f === 'phone' ? 4 : 2;
    const plan = () => ({ width, scale: Math.min(1, Math.max((frames.clientWidth - 2 - 24 * (across - 1)) / across, 300) / width) });
    for (const page of data.pages) {
      const cell = el('div', { className: 'cell' }, cap(page.tab, ''), frame(d, page, { tall: true, plan }));
      cell.querySelector('.cap span').dataset.scale = '';
      strip.append(cell);
    }
    frames.append(strip);
  }
  function viewTen() {
    const page = byId(data.pages, state.a);
    const n = data.directions.length;
    const cols = phoneForm.matches ? Math.min(phoneCols(), n) : state.f === 'desktop' ? R.wide ?? 2 : n <= 4 ? (innerWidth >= 1000 ? n : 2) : innerWidth >= 1100 ? 5 : 3;
    index(data.directions.map((d) => ({ d, page, name: `${d.number} ${d.name}`, key: 'd', value: d.id })), cols);
  }

  /* ---- Chrome --------------------------------------------------------- */

  for (const seg of document.querySelectorAll('.seg[data-key]')) {
    const key = seg.dataset.key;
    for (const [value, label] of CHOICES[key]) {
      const b = el('button', { type: 'button', textContent: label, value });
      b.addEventListener('click', () => choose(key, value));
      seg.append(b);
    }
  }
  function choose(key, value) {
    if (key === 'a') toTop();
    set({ [key]: value });
    if (key === 'v' || key === 'f') togglePanel(false);
    if (key === 'r') replay();
    // In a grid the choice is already on screen: show where.
    frames.querySelector('.cell[data-current]')?.scrollIntoView({ block: 'nearest' });
  }
  function step(key, by) {
    const ids = CHOICES[key].map(([id]) => id).filter((id) => id !== 'both' || bothFits());
    const now = ids.includes(state[key]) ? state[key] : theme();
    choose(key, ids[(ids.indexOf(now) + by + ids.length) % ids.length]);
  }
  function togglePanel(open = !$('tools').hasAttribute('data-open')) {
    if (open === $('tools').hasAttribute('data-open')) return;
    $('tools').toggleAttribute('data-open', open);
    $('more').ariaExpanded = String(open);
  }

  const WORD = { keep: 'Keep', drop: 'Drop' };
  function glyph(node, value) {
    if (value) node.dataset.mark = value;
    else delete node.dataset.mark;
  }
  function renderMarks() {
    $('keep').ariaPressed = String(marks[state.d] === 'keep');
    $('drop').ariaPressed = String(marks[state.d] === 'drop');
    glyph($('pick-mark'), marks[state.d]);
    $('pick').ariaLabel = `${$('pick-name').textContent}${marks[state.d] ? `, marked ${WORD[marks[state.d]]}` : ''}. Show all ${R.count} ${R.plural}`;
    for (const b of document.querySelectorAll('#list-items button[data-mark]')) b.ariaPressed = String(marks[b.value] === b.dataset.mark);
    for (const c of document.querySelectorAll('.count')) c.textContent = `${marked('keep').length} kept, ${marked('drop').length} dropped`;
    for (const cell of frames.querySelectorAll('.cell[data-d]')) {
      glyph(cell, marks[cell.dataset.d]);
      cell.querySelector('.cap-mark').textContent = WORD[marks[cell.dataset.d]] ?? '';
    }
  }

  function facts(d) {
    const L = { moves: 'What moves', bestFor: 'Best for', weakestAt: 'Weakest at', ruleChanges: 'Rule changes it needs', type: 'Type', lineage: 'Lineage', ...R.labels };
    const list = [...Object.keys(L).filter((k) => d[k]).map((k) => [L[k], d[k]]), ['Content', R.content ?? 'Sample pages. Do not read the numbers as real results.']];
    return el('dl', { className: 'facts' }, ...list.map(([name, value]) => {
      const dd = Array.isArray(value) ? el('dd', {}, el('ul', {}, ...value.map((v) => el('li', { textContent: v })))) : el('dd', { textContent: value });
      return el('div', {}, el('dt', { textContent: name }), dd);
    }));
  }
  function renderSheet() {
    const d = entry(), page = byId(data.pages, state.a);
    const name = `${d.number} ${d.name}`;
    const grid = state.v === 'ten' || (state.v === 'four' && phoneForm.matches);
    $('pick-name').textContent = name;
    $('sheet-name').textContent = state.v === 'ten' ? `${ALL}: ${page.tab}` : state.v === 'four' ? `${name}: four pages` : name;
    $('sheet-thesis').textContent = grid ? R.gridNote ?? 'First screens of sample pages. Choose one to open it.' : d.thesis;
    $('sheet-facts').replaceChildren(facts(d));
    for (const li of $('list-items').children) li.ariaCurrent = li.dataset.d === state.d ? 'true' : null;
  }

  let drawn = '';
  function render() {
    const phone = phoneForm.matches;
    const view = state.v, one = view === 'one';
    root.dataset.theme = theme();
    stage.dataset.view = view;
    stage.removeAttribute('data-beside');
    if (one && !phone && state.f === 'phone') stage.dataset.beside = 'device';
    else if (one && !phone && themes().length === 1) stage.dataset.beside = 'desk';
    for (const seg of document.querySelectorAll('.seg[data-key]')) {
      const key = seg.dataset.key;
      const value = key === 't' && !bothFits() ? theme() : state[key];
      for (const b of seg.children) {
        b.ariaPressed = String(b.value === value);
        if (b.value === 'both') b.hidden = !bothFits();
      }
    }
    $('theme-quick').ariaLabel = `Switch to ${theme() === 'dark' ? 'light' : 'dark'}`;
    renderSheet();
    bar.querySelector('.pages').hidden = entry().single;

    // What is on screen, except the theme and the connection: those go to the
    // live documents by message.
    const drawing = [view, state.f, phone, themes().length, one ? '' : `${innerWidth >= 560}${innerWidth >= 1100}`, view === 'ten' ? '' : state.d, view === 'four' ? '' : state.a].join();
    if (drawing !== drawn) {
      const [before] = drawn.split(',');
      // Only a new direction or page in view One can keep the old frame.
      const swap = one && drawn.split(',').slice(0, 5).join() === drawing.split(',').slice(0, 5).join();
      drawn = drawing;
      if (fresh) for (const item of live.values()) item.past = true;
      document.querySelectorAll('.said').forEach((s) => s.replaceChildren());
      if (!swap) [...frames.children].forEach(discard);
      ({ one: viewOne, four: viewFour, ten: viewTen })[view]();
      fit();
      pump();
      if (before !== view) scrollTo(0, one ? 0 : scrolls[view] ?? 0);
    }
    fresh = false;
    for (const cell of frames.querySelectorAll('.cell[data-d], .cell[data-a]')) cell.toggleAttribute('data-current', (cell.dataset.d ?? state.d) === state.d && (cell.dataset.a ?? state.a) === state.a);
    const tones = themes();
    let i = 0;
    for (const item of live.values()) { item.theme = tones[i++ % tones.length]; update(item); }
    renderMarks();
    renderSizes();
  }
  /** Everything that depends on the size of the window. */
  function renderSizes() {
    const phone = phoneForm.matches;
    const room = hosted ? HOSTED_SCREEN + 90 : innerHeight - 16;
    $('list').style.maxHeight = `${phone ? room : Math.min(room - 16, 860)}px`;
    stage.style.setProperty('--sheet-top', `${bar.offsetHeight + 16}px`);
    stage.style.setProperty('--sheet-max', hosted ? 'none' : `${innerHeight - bar.offsetHeight - 32}px`);
    const percent = (scale) => `${Math.round(scale * 100)}%`;
    $('scale-note').textContent = phone && state.f === 'desktop' && state.v === 'one' ? `The desktop page is ${WIDTH.desktop} px wide, shown at ${percent(pageWidth() / WIDTH.desktop)}.` : '';
    for (const note of frames.querySelectorAll('[data-scale]')) {
      const { scale, width } = note.closest('.cell').querySelector('.frame').item.plan();
      note.textContent = `${width} px wide, shown at ${percent(scale)}`;
    }
    for (const note of frames.querySelectorAll('[data-size]')) {
      const { width, height } = note.closest('.cell').querySelector('.frame').item.plan();
      note.textContent = `${Math.round(width)} by ${Math.round(height)}`;
    }
  }

  /* ---- Dialog --------------------------------------------------------- */

  const list = $('list');
  const number = (d) => `${d.number} ${d.name}`;
  $('list-items').append(...data.directions.map((d) => {
    // The first clause of the thesis is its short form.
    const go = el('button', { type: 'button', className: 'choose', value: d.id }, el('b', { textContent: number(d) }), el('span', { className: 'why', textContent: `${d.thesis.split(/[:.;]/)[0]}.` }));
    go.addEventListener('click', () => { list.close(); set({ d: d.id, ...(state.v === 'ten' ? { v: 'one' } : {}) }); });
    const li = el('li', {}, go, ...['keep', 'drop'].map((value) => {
      const b = el('button', { type: 'button', className: 'ctl', value: d.id, textContent: WORD[value], ariaLabel: `${WORD[value]} ${number(d)}` });
      b.dataset.mark = value;
      b.addEventListener('click', () => mark(d.id, value));
      return b;
    }));
    li.dataset.d = d.id;
    return li;
  }));
  function showAbout(open) {
    const d = entry();
    $('list-title').textContent = open ? number(d) : ALL;
    $('list-about').replaceChildren(el('p', { textContent: d.thesis }), facts(d));
    $('list-about').hidden = !open;
    $('list-items').hidden = open;
    $('about').textContent = open ? `All ${R.count}` : 'About';
    $('about').ariaLabel = open ? `Back to all ${R.count} ${R.plural}` : `About ${number(d)}`;
  }
  $('about').addEventListener('click', () => showAbout($('list-about').hidden));
  $('pick').addEventListener('click', () => {
    togglePanel(false);
    $('list-said').replaceChildren();
    showAbout(false);
    list.showModal();
    const now = $('list-items').querySelector('[aria-current] .choose');
    now.focus({ preventScroll: hosted });
    now.closest('li').scrollIntoView({ block: 'nearest' });
  });
  $('list-close').addEventListener('click', () => list.close());
  list.addEventListener('click', (e) => { if (e.target === list) list.close(); });
  list.addEventListener('keydown', (e) => {
    const by = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    const li = e.target.closest('#list-items li');
    if (!by || !li) return;
    e.preventDefault();
    const at = [...li.children].indexOf(e.target);
    (by > 0 ? li.nextElementSibling : li.previousElementSibling)?.children[at].focus();
  });

  /* ---- Events --------------------------------------------------------- */

  $('prev').addEventListener('click', () => step('d', -1));
  $('next').addEventListener('click', () => step('d', 1));
  $('theme-quick').addEventListener('click', () => set({ t: theme() === 'dark' ? 'light' : 'dark' }));
  $('prev').ariaLabel = `Previous ${R.noun}`;
  $('next').ariaLabel = `Next ${R.noun}`;
  $('keys-noun').textContent = R.noun;
  // A round with motion: Replay takes the place of the theme key on a phone.
  // The theme stays in the View panel.
  for (const id of ['replay-quick', 'tool-speed', 'keys-motion']) $(id).hidden = !R.motion;
  $('theme-quick').hidden = !!R.motion;
  $('replay-quick').addEventListener('click', replay);
  $('replay').addEventListener('click', replay);
  $('more').addEventListener('click', () => togglePanel());
  $('keep').addEventListener('click', () => mark(state.d, 'keep'));
  $('drop').addEventListener('click', () => mark(state.d, 'drop'));
  for (const b of document.querySelectorAll('[data-copy]')) b.addEventListener('click', () => copyPicks($(b.dataset.copy)));
  addEventListener('pointerdown', (e) => { if (!e.target.closest('.bar')) togglePanel(false); });

  function onKey(key) {
    if (list.open) return;
    const k = key.toLowerCase();
    if (k === 'escape') togglePanel(false);
    else if (k === 'arrowleft') step('d', -1);
    else if (k === 'arrowright') step('d', 1);
    else if (data.pages[k - 1]) choose('a', data.pages[k - 1].id);
    else if (k === 't' || k === 'f' || k === 'v') step(k, 1);
    else if (k === 'r' && R.motion) replay();
    else if (k === 's' && R.motion) step('r', 1);
    else if (k === 'k') mark(state.d, 'keep');
    else if (k === 'x') mark(state.d, 'drop');
  }
  addEventListener('keydown', (e) => {
    if (e.ctrlKey || e.metaKey || e.altKey || e.target.matches('input, textarea, select')) return;
    onKey(e.key);
  });
  addEventListener('hashchange', followHash);
  addEventListener('popstate', followHash);
  try { history.scrollRestoration = 'manual'; } catch { /* a srcdoc host */ }

  // A frame changes size in place. Only a new layout makes new documents.
  const resize = () => { render(); fit(); renderSizes(); };
  addEventListener('resize', resize);
  new ResizeObserver(() => { fit(); renderSizes(); }).observe(bar);
  systemDark.addEventListener('change', render);

  if (R.startWide && roomForBoth.matches) take({ v: R.startWide, f: R.wide ? 'desktop' : 'phone' });
  take(readHash());
  render();
})();
