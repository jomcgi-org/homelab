#!/usr/bin/env node
// Builds ../showcase.html (one self-contained file), the standalone
// specimens in dist/ and dist/showcase-artifact.html, the same explorer for a
// host that frames it at a fixed size. Then one page for each later round
// (round2.json to round8.json). See HOOKS.md "Build and verify".
//   node build.mjs            build everything
//   node build.mjs ink manual write only the dist/ specimens of these directions
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { fontFaceCss, loadFonts } from './fonts.mjs';

const ROOT = path.dirname(fileURLToPath(import.meta.url));
const read = (...p) => readFile(path.join(ROOT, ...p), 'utf8');

const PAGES = ['report', 'explainer', 'decision', 'console'];
/** Pages that only a later round shows. Each is built when its file exists. */
const MORE_PAGES = ['story', 'charts', 'real-story', 'real-grid', 'real-work', 'real-runbook', 'states-console', 'states-report', 'states-static'];
/** Plate keeps one colourway per project, shown here as one per page. */
const COLOURWAY = { report: 'jasper', explainer: 'peach', decision: 'russet', console: 'eosine', story: 'jasper', charts: 'jasper', 'real-story': 'eosine', 'real-grid': 'eosine', 'real-work': 'eosine', 'real-runbook': 'eosine', 'states-console': 'eosine', 'states-report': 'jasper', 'states-static': 'jasper' };

const kebab = (s) => s.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`);

/** Token CSS in the tokens/css format, from the seed values. Used only until
    the verified file exists. */
function seedTokenCss(id, seed) {
  const pairs = (light, dark) => Object.keys(light).map((k) => `  --${kebab(k)}: light-dark(${light[k]}, ${dark[k]});`).join('\n');
  const tint = ['focal', 'comparison', 'third'].map((r) => `  --tint-${r}: color-mix(in oklab, var(--${r}) 8%, var(--ground));`).join('\n');
  const d = seed.directions[id];
  const sel = `[data-direction="${id}"]`;
  return [
    `${sel} {\n  color-scheme: light dark;\n${pairs(d.light, d.dark)}\n${tint}\n}`,
    `${sel}[data-theme="light"] { color-scheme: light; }`,
    `${sel}[data-theme="dark"] { color-scheme: dark; }`,
    ...Object.entries(d.colourways ?? {}).map(([name, c]) => `${sel}[data-colourway="${name}"] {\n${pairs(c.light, c.dark)}\n}`),
  ].join('\n');
}

const seed = JSON.parse(await read('seed-tokens.json'));
const tokenCss = async (id) => {
  try {
    return { css: await readFile(path.join(ROOT, '..', 'tokens', 'css', `${id}.css`), 'utf8'), from: 'tokens' };
  } catch {
    return { css: seedTokenCss(id, seed), from: 'seed' };
  }
};

const directions = JSON.parse(await read('directions.json'));
const pages = JSON.parse(await read('content', 'pages.json'));
const fonts = await loadFonts(ROOT);
const piecesCss = await read('pieces.css');
const piecesJs = await read('pieces.js');
/* The motion layer is part of the kit. It does nothing until the root has
   data-motion, so a page without that attribute is the page as before. */
const optional = (name) => read(name).catch(() => '');
const motionCss = await optional('motion.css');
const motionJs = await optional('motion.js');
/* The story piece: a figure that stays in place while its steps pass. Its
   script goes only to a page that holds a story. */
const storyCss = await optional('story.css');
const storyJs = await optional('story.js');
/* The sheet piece: a row that grows into a sheet of its own. Its parts go
   to a standalone page that holds rows, and to a round that names it. */
const sheetCss = await optional('sheet.css');
const sheetJs = await optional('sheet.js');
/* The simulated host of the pages that show the states of their data. It is
   no part of the kit: it runs before the kit and gives it a host. */
const casesOf = JSON.parse((await optional('cases.json')) || '{}');
const casesJs = (await optional('cases.js')).replace('/*cases*/null', () => JSON.stringify(casesOf)).replace(/^\/\*[\s\S]*?\*\/\n/, '');
const content = Object.fromEntries(await Promise.all(PAGES.map(async (p) => [p, await read('content', `${p}.html`)])));
for (const p of MORE_PAGES) {
  const html = await optional(path.join('content', `${p}.html`));
  if (html && pages[p]) content[p] = html;
}
const extra = MORE_PAGES.filter((p) => content[p]);
const hasRows = (page) => /class="rows"/.test(content[page] ?? '');
const scriptsFor = (page) => [casesOf[page] ? casesJs : '', piecesJs, motionJs, page === 'story' ? storyJs : '', hasRows(page) ? sheetJs : ''].filter(Boolean);

for (const d of directions) {
  const css = await read('directions', `${d.id}.css`);
  const block1 = css.split('/* Block 2')[0];
  d.fonts = Object.keys(fonts).filter((f) => css.includes(`"${f}"`));
  const unknown = [...block1.matchAll(/--font-[\w-]+:\s*"([^"]+)"/g)].map((m) => m[1]).filter((f) => !fonts[f]);
  if (unknown.length) throw new Error(`${d.id}: no font file for ${unknown.join(', ')}; add it to fonts.json`);
  const tokens = await tokenCss(d.id);
  d.tokensFrom = tokens.from;
  d.css = `@layer tokens, pieces, direction;\n@layer tokens {\n${tokens.css}\n}`;
  d.grammar = `@layer direction {\n${css}\n}`;
}
const pieces = `@layer pieces {\n${piecesCss}\n${motionCss}\n${storyCss}\n}`;
const piecesAndSheet = sheetCss ? `${pieces}\n@layer pieces {\n${sheetCss}\n}` : pieces;

/** The same document shape the explorer builds at run time (explorer.js). */
function specimen(d, page) {
  return `<!doctype html>
<html lang="en" data-direction="${d.id}" data-page="${page}" data-colourway="${COLOURWAY[page]}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>${pages[page].title} · ${d.name}</title>
<style>${fontFaceCss(fonts, d.fonts)}</style>
<style>${d.css}</style>
<style>${hasRows(page) ? piecesAndSheet : pieces}</style>
<style>${d.grammar}</style>
</head>
<body>
<!--content-->${content[page]}<!--/content-->
${scriptsFor(page).map((js) => `<script>${js}</script>`).join('\n')}
</body>
</html>
`;
}

const only = process.argv.slice(2).filter((a) => !a.startsWith('-'));
await mkdir(path.join(ROOT, 'dist'), { recursive: true });
for (const d of directions) {
  if (only.length && !only.includes(d.id)) continue;
  for (const page of [...PAGES, ...extra]) await writeFile(path.join(ROOT, 'dist', `${d.id}-${page}.html`), specimen(d, page));
}

if (only.length) {
  console.log(`dist/: ${only.join(', ')}`);
  process.exit(0);
}

/* The explorer: one file, every part embedded once. The page builds each
   specimen from this data as an iframe srcdoc document. */
const strip = (css) => css.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\n\s*\n+/g, '\n').replace(/^\s+/gm, '');
const data = {
  pages: PAGES.map((id) => ({ id, ...pages[id], colourway: COLOURWAY[id], html: content[id] })),
  directions: directions.map(({ css, grammar, ...d }) => ({ ...d, css: strip(css), grammar: strip(grammar) })),
  pieces: { css: strip(pieces), js: piecesJs },
  // Its own script: a fault in the motion layer cannot stop the kit.
  ...(motionJs ? { motion: { js: motionJs } } : {}),
  fonts: Object.fromEntries(Object.entries(fonts).filter(([f]) => directions.some((d) => d.fonts.includes(f))).map(([f, v]) => [f, v.faces.map(({ css, data }) => ({ css, data }))])),
};
const json = JSON.stringify(data).replace(/</g, '\\u003c');
const shell = await read('explorer', 'index.html');
// The contract at the head of explorer.js stays in the source.
const parts = { css: await read('explorer', 'explorer.css'), data: json, js: (await read('explorer', 'explorer.js')).replace(/^\/\*[\s\S]*?\*\/\n/, '') };
const fill = (page, from = parts) => Object.entries(from).reduce((text, [name, part]) => text.split(`/*${name}*/`).join(part), page);
const html = fill(shell);
const out = path.join(ROOT, '..', 'showcase.html');
await writeFile(out, html);

/* The same page for a host that frames it at a fixed size, such as a
   published artifact. The explorer then fills the screen that it gets, and
   the search line says what the page is. */
const SEARCH = 'An explorer of ten visual directions for one design system. Choose a direction, one of four sample pages (report, explainer, decision, console), light or dark, and phone or desktop, then mark each direction Keep or Drop. Each direction draws the same content with its own type, colour and layout. Also called a design system showcase or a style comparison.';
const mark = (text, from, to) => {
  if (text.split(from).length !== 2) throw new Error(`explorer/index.html must hold ${from} once`);
  return text.replace(from, to);
};
const framed = fill(mark(mark(shell, '<html lang="en">', '<html lang="en" data-host="screen">'), '</title>', `</title>\n<meta name="claude:search" content="${SEARCH}">`));
await writeFile(path.join(ROOT, 'dist', 'showcase-artifact.html'), framed);

/* A later round: the same shell with another list. Each entry is one
   direction with more attributes on its root, such as a level of motion. A
   round can name its own pages, attributes that one page adds, and pictures
   that stand in place of a page. An entry can show another page under a tab. */
/** The size of a WebP picture, from its first bytes. */
function sizeOf(b) {
  if (b.toString('latin1', 12, 16) === 'VP8X') return { width: b.readUIntLE(24, 3) + 1, height: b.readUIntLE(27, 3) + 1 };
  if (b.toString('latin1', 12, 16) === 'VP8 ') return { width: b.readUInt16LE(26) & 0x3fff, height: b.readUInt16LE(28) & 0x3fff };
  throw new Error('a picture of a round is a lossy WebP file');
}
/** The pictures of a round, each embedded once. They are twice their size on the page. */
const picturesOf = async (round) => Object.fromEntries(await Promise.all(Object.entries(round.pictures).map(async ([id, list]) => [id, await Promise.all(list.map(async ({ file, ...words }) => {
  const bytes = await readFile(path.join(ROOT, '..', 'evidence', file)), { width, height } = sizeOf(bytes);
  return { ...words, width: width / 2, height: height / 2, src: `data:image/webp;base64,${bytes.toString('base64')}` };
}))])));
const pageData = (id, attrs) => ({ id, ...pages[id], colourway: COLOURWAY[id], html: content[id], ...(attrs ? { attrs } : {}) });
for (const file of ['round2.json', 'round3.json', 'round4.json', 'round5.json', 'round6.json', 'round7.json', 'round8.json']) {
  const text = await optional(file);
  if (!text) continue;
  const round = JSON.parse(text);
  const base = directions.find((d) => d.id === round.base);
  const ids = (round.pages ?? PAGES).filter((id) => content[id]), others = [...new Set(round.variants.flatMap((v) => Object.values(v.pages ?? {})))];
  const roundData = {
    round: round.round,
    ...(round.pictures ? { pictures: await picturesOf(round) } : {}),
    pages: ids.map((id) => pageData(id, round.pageAttrs?.[id])),
    ...(others.length ? { others: Object.fromEntries(others.map((id) => [id, pageData(id, round.pageAttrs?.[id])])) } : {}),
    // An entry that shows one page needs no choice of a page.
    directions: round.variants.map((v) => ({ ...v, base: base.id, fonts: base.fonts, ...(new Set(ids.map((id) => v.pages?.[id] ?? id)).size < 2 ? { single: true } : {}) })),
    base: { css: strip(base.css), grammar: strip(base.grammar) },
    pieces: data.pieces,
    ...(data.motion ? { motion: data.motion } : {}),
    ...(storyJs && ids.includes('story') ? { story: { js: storyJs } } : {}),
    ...(sheetJs && round.sheet ? { sheet: { js: sheetJs }, pieces: { ...data.pieces, css: strip(piecesAndSheet) } } : {}),
    fonts: Object.fromEntries(Object.entries(data.fonts).filter(([f]) => base.fonts.includes(f))),
  };
  if ([...ids, ...others].some((id) => casesOf[id])) roundData.pieces = { ...roundData.pieces, js: `${casesJs}\n${piecesJs}` };
  const roundParts = { ...parts, data: JSON.stringify(roundData).replace(/</g, '\\u003c') };
  const roundShell = mark(shell, '<title>Ten design directions, one set of sample pages</title>', `<title>${round.title}</title>`);
  const page = fill(roundShell, roundParts);
  await writeFile(path.join(ROOT, '..', `${round.file}.html`), page);
  const framedRound = fill(mark(mark(roundShell, '<html lang="en">', '<html lang="en" data-host="screen">'), '</title>', `</title>\n<meta name="claude:search" content="${round.search}">`), roundParts);
  await writeFile(path.join(ROOT, 'dist', `${round.file}-artifact.html`), framedRound);
  console.log(`${round.file}.html ${(Buffer.byteLength(page) / 1e6).toFixed(2)} MB`);
}

const mb = Buffer.byteLength(html) / 1e6;
console.log(`showcase.html ${mb.toFixed(2)} MB (target 1.8, limit 2.5)`);
console.log(`tokens: ${directions.map((d) => `${d.id}=${d.tokensFrom}`).join(' ')}`);
if (mb > 2.5) {
  console.error('showcase.html is over the 2.5 MB limit');
  process.exit(1);
}
