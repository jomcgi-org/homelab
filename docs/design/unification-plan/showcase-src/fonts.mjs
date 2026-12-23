// Font pipeline. Reads fonts.json, fetches each face once into .fonts/,
// checks the WOFF2 magic bytes and the licence, and writes FONTS.md.
import { mkdir, readFile, writeFile, access } from 'node:fs/promises';
import path from 'node:path';

const CDN = 'https://cdn.jsdelivr.net/fontsource/fonts/';
const API = 'https://api.fontsource.org/v1/fonts/';
const FREE = /^(OFL-1\.1|Apache-2\.0|MIT)$/;

const exists = (p) => access(p).then(() => true, () => false);

async function get(url) {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`${res.status} for ${url}`);
  return Buffer.from(await res.arrayBuffer());
}

/** @returns {Promise<Record<string, {faces: {css: string, bytes: number, data: string}[]}>>} */
export async function loadFonts(root) {
  const dir = path.join(root, '.fonts');
  await mkdir(dir, { recursive: true });
  const { families } = JSON.parse(await readFile(path.join(root, 'fonts.json'), 'utf8'));
  const out = {};
  const rows = [];
  for (const [family, spec] of Object.entries(families)) {
    const infoPath = path.join(dir, `${spec.id}.json`);
    if (!(await exists(infoPath))) await writeFile(infoPath, await get(API + spec.id));
    const info = JSON.parse(await readFile(infoPath, 'utf8'));
    if (!FREE.test(info.license)) throw new Error(`${family}: licence ${info.license} is not allowed`);
    const faces = [];
    for (const face of spec.faces) {
      const name = face.file.replace(/[^a-z0-9.]+/gi, '-');
      const file = path.join(dir, name);
      if (!(await exists(file))) await writeFile(file, await get(CDN + face.file));
      const bytes = await readFile(file);
      if (bytes.subarray(0, 4).toString('latin1') !== 'wOF2') throw new Error(`${name} is not a WOFF2 file`);
      const css = [
        `font-family:"${family}"`,
        `font-style:${face.style ?? 'normal'}`,
        `font-weight:${face.weight}`,
        ...(face.stretch ? [`font-stretch:${face.stretch}`] : []),
        'font-display:block',
      ].join(';');
      faces.push({ css, bytes: bytes.length, data: bytes.toString('base64') });
      rows.push(`| ${family} | \`${face.file}\` | ${info.version} | ${info.license} | ${(bytes.length / 1024).toFixed(1)} KiB |`);
    }
    out[family] = { faces };
  }
  await writeFile(
    path.join(root, 'FONTS.md'),
    `# Fonts

\`build.mjs\` writes this file from \`fonts.json\`. Do not edit it.

Each file is a Latin WOFF2 subset from the Fontsource CDN
(\`${CDN}<file>\`). The version and the licence come from the Fontsource API
(\`${API}<id>\`). The build stops if a file is not WOFF2 or if a licence is
not OFL-1.1, Apache-2.0 or MIT.

Fontsource ships Iosevka and Iosevka Aile as files of about 1 MB each,
because their Latin files are not subsets. The showcase uses Iosevka Charon
Mono and Iosevka Charon, the OFL builds of the same design that Google Fonts
publishes, at 14 KiB a file.

| Family | File | Version | Licence | Size |
| --- | --- | --- | --- | --- |
${rows.join('\n')}
`,
  );
  return out;
}

/** The @font-face rules for the families a stylesheet names. */
export function fontFaceCss(fonts, names) {
  return names
    .flatMap((n) => fonts[n].faces.map((f) => `@font-face{${f.css};src:url(data:font/woff2;base64,${f.data}) format("woff2")}`))
    .join('\n');
}
