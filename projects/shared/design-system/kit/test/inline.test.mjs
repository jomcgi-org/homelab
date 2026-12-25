// The file for a chat frame, as text: the bridge has each role, the gates hold
// on the grounds of the host, and the tool refuses what the host cannot show.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";
import { check, viewsOf } from "../../tools/checks.mjs";
import { contrast, mix } from "../../tools/colour.mjs";
import { SOURCES, TOKENS } from "../build.mjs";
import { BRIDGE, inline, LIMIT } from "../inline.mjs";
import { HOSTS, NAMES } from "./chat-host.mjs";
import { cssFaults, KIT_CSS, pageFaults } from "./rules.mjs";

const url = (path) => new URL(`../${path}`, import.meta.url);
const read = (path) => readFileSync(url(path), "utf8");
const figure = read("inline/figure.html");
const html = inline(figure);

/** The custom properties of the first `:root` block, as [name, value]. */
const rootOf = (css) =>
  [
    .../:root \{([^}]*)\}/.exec(css)[1].matchAll(/^ {2}(--[\w-]+): (.+);$/gm),
  ].map((match) => match.slice(1));
const roles = read(TOKENS);
const bridge = Object.fromEntries(rootOf(read(BRIDGE)));
const lost = (css) =>
  rootOf(css)
    .map(([name]) => name)
    .filter((name) => !(name in bridge));

test("the bridge has each role, from the host or with its two house values", () => {
  assert.ok(rootOf(roles).length > 30);
  assert.deepEqual(lost(roles), []);
  assert.deepEqual(
    lost(roles.replace(":root {", ":root {\n  --planted: #000000;")),
    ["--planted"],
  );
  const own = Object.fromEntries(rootOf(roles));
  for (const [name, value] of Object.entries(bridge)) {
    const read = [...value.matchAll(/var\(--([\w-]+)\)/g)].map((m) => m[1]);
    for (const host of read)
      for (const { variables } of Object.values(HOSTS))
        assert.ok(host in variables, `${name} reads --${host}`);
    if (!read.length) assert.equal(value, own[name], name);
  }
});

/** The colour of a bridge value on a host: one variable, or a mix of two. */
function colourOn(value, variables) {
  const one = /^var\(--([\w-]+)\)$/.exec(value);
  if (one) return variables[one[1]];
  const [, top, share, under] =
    /^color-mix\(in srgb, var\(--([\w-]+)\) (\d+)%, var\(--([\w-]+)\)\)$/.exec(
      value,
    );
  return mix(variables[under], variables[top], share / 100);
}

test("a hairline shows on the card and on the ground of both hosts", () => {
  for (const { variables } of Object.values(HOSTS)) {
    const hairline = colourOn(bridge["--hairline"], variables);
    for (const ground of [variables.card, variables.background]) {
      const ratio = contrast(hairline, ground);
      const line = `${hairline} on ${ground}: ${ratio.toFixed(2)}`;
      assert.ok(ratio >= 1.2 && ratio < 1.6, line);
    }
  }
  // The border of the dark host is too faint for a gridline.
  const { border, card } = HOSTS.dark.variables;
  assert.ok(contrast(border, card) < 1.1);
});

test("the kit and the host share one name, the mono font", () => {
  const css = /<style>([\s\S]*)<\/style>/.exec(html)[1];
  const set = new Set(css.match(/(?<=--)[\w-]+(?=\s*:)/g));
  assert.deepEqual(
    NAMES.filter((name) => set.has(name)),
    ["font-mono"],
  );
});

test("the data colours and the state words pass their gates on both hosts", () => {
  const ofHost = (scheme) =>
    Object.fromEntries(
      Object.entries(bridge)
        .filter(([, value]) => value.includes("var(") && !/font/.test(value))
        .map(([name, value]) => [
          name.slice(2),
          colourOn(value, HOSTS[scheme].variables),
        ]),
    );
  const views = viewsOf(JSON.parse(read("../tokens/tokens.json")));
  assert.ok(views.length);
  for (const { light, dark, ...view } of views) {
    const records = check({
      ...view,
      light: { ...light, ...ofHost("light") },
      dark: { ...dark, ...ofHost("dark") },
    }).filter(({ gate }) => [2, 3, 4, 13, 14].includes(gate));
    for (const gate of [2, 3, 4, 13, 14])
      assert.ok(records.some((record) => record.gate === gate));
    assert.deepEqual(
      records
        .filter(({ status }) => status === "fail")
        .map((r) => `${r.view} ${r.theme} ${r.name}: ${r.value.toFixed(2)}`),
      [],
    );
  }
});

test("the file holds the kit without its fonts, and asks for no file", () => {
  for (const [folder, files] of Object.entries(SOURCES))
    for (const file of files)
      assert.equal(
        html.split(read(`src/${folder}/${file}`)).length,
        file === "fonts.css" ? 1 : 2,
        file,
      );
  assert.doesNotMatch(html, /@font-face|@import|<link|\ssrc=/);
  // The host refuses a height that follows the window.
  assert.doesNotMatch(html, /\d[sld]?v(?:h|b|max)\b/);
  assert.match(html, /<title>Review rounds per PR fell under[^<]*<\/title>/);
});

test("the parts of a chat frame have no colour literal and no inline style", () => {
  assert.deepEqual(cssFaults(read("inline/frame.css")), []);
  const page = `<link rel="stylesheet" href="${KIT_CSS}">${figure}`;
  assert.deepEqual(pageFaults(page), []);
});

test("the tool refuses what is not one figure", () => {
  const within = (part) => figure.replace("</figure>", `${part}</figure>`);
  for (const [fragment, reason] of [
    [within("<style>p {}</style>"), /has a style tag$/],
    [within("<script>1</script>"), /has a script tag$/],
    [within('<img src="https://example.com/a.png">'), /has a img tag$/],
    [`<body>${figure}</body>`, /has a body tag, and something other than/],
    [`<main class="page">${figure}</main>`, /has a main tag/],
    [figure + figure, /has something other than one figure\.figure$/],
    [`${figure}<p>After</p>`, /has something other than one figure\.figure$/],
    [within('<p style="margin: 0">A</p>'), /has a style attribute$/],
    [figure.replace("data-chart", "data-x"), /has no chart/],
    [figure.replace('class="claim"', ""), /has no claim/],
    [figure.replace('class="source"', ""), /has no source line/],
  ])
    assert.throws(() => inline(fragment), reason);
  // A comment is no part of the figure.
  assert.ok(inline(`<!-- <style> -->\n${figure}`));
});

const out = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "inline-"));
after(() => rmSync(out, { recursive: true, force: true }));

/** Runs the command on a fragment. */
function run(fragment, name) {
  const [from, to] = [join(out, `${name}.in`), join(out, `${name}.html`)];
  writeFileSync(from, fragment);
  const tool = fileURLToPath(url("inline.mjs"));
  const { status, stdout, stderr } = spawnSync(
    process.execPath,
    [tool, from, to],
    { encoding: "utf8" },
  );
  return { status, stdout, stderr, to };
}

test("the command writes the file and prints its size", () => {
  const { status, stdout, to } = run(figure, "good");
  assert.equal(status, 0);
  assert.equal(readFileSync(to, "utf8"), html);
  assert.match(stdout, new RegExp(`: ${html.length} of ${LIMIT} characters`));
});

test("the command writes nothing for a wrong or a too large fragment", () => {
  const wrong = run(`<style></style>${figure}`, "wrong");
  assert.equal(wrong.status, 1);
  assert.match(wrong.stderr, /a style tag/);
  const room = LIMIT - html.length;
  const longer = (count) =>
    figure.replace("Source:", `${"a".repeat(count)}Source:`);
  assert.equal(inline(longer(room)).length, LIMIT);
  const large = run(longer(room + 1), "large");
  assert.equal(large.status, 1);
  assert.match(large.stderr, /512001 characters, and the host takes 512000/);
  for (const { to } of [wrong, large]) assert.equal(existsSync(to), false);
});
