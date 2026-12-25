import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { cssOf, NAMES } from "../blocks.mjs";
import { build } from "../build.mjs";
import { faultsOf, openPage } from "./browser.mjs";

const read = (path) =>
  readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const css = read("test/block/page.css");
const block = cssOf(["base", "state", "button", "spec", "callout"]);
// The page of a server has no font file, so the kit has none here too.
const kit = build()["kit.css"].replace(read("src/pieces/fonts.css"), "");

/** The page of the fixture, with its style in the page and another block. */
function pageWith(own) {
  assert.ok(css.includes(block), "the block of the fixture is stale");
  const link = '<link rel="stylesheet" href="page.css" />';
  const html = read("test/block/page.html");
  assert.ok(html.includes(link));
  return html.replace(
    link,
    () => `<style>${css.replace(block, () => own)}</style>`,
  );
}

/** Each computed property of each element of the pieces, and of its marks. */
async function lookOf(own, theme) {
  const page = await openPage(pageWith(own), { width: 390, theme });
  const look = await page.evaluate(() => {
    const pieces = ".state, .btn, .actions, .spec, .callout";
    const lines = [];
    for (const element of document.querySelectorAll(
      `:is(${pieces}), :is(${pieces}) *`,
    ))
      for (const part of ["", "::before", "::after"]) {
        const style = getComputedStyle(element, part || null);
        // A mark that is not there. An element has the content "normal".
        if (style.content === "none") continue;
        for (const property of style)
          // A block has fewer custom properties, and they have no look.
          if (!property.startsWith("--"))
            lines.push(
              `${element.localName} ${element.className}${part} ${property}: ${style.getPropertyValue(property)}`,
            );
      }
    return lines;
  });
  await page.context().close();
  return look;
}

for (const theme of ["light", "dark"])
  test(`each piece looks the same with the block as with the kit, ${theme}`, async () => {
    const whole = await lookOf(kit, theme);
    // The pieces have 26 elements, each with more than 300 properties.
    assert.ok(whole.length > 20 * 300, `${whole.length}`);
    const differs = async (own) =>
      (await lookOf(own, theme)).filter((line, i) => line !== whole[i]);
    assert.deepEqual(await differs(block), []);
    assert.equal((await lookOf(block, theme)).length, whole.length);

    // A block that loses the grammar file of a piece has another look.
    const [before, grammar] = block.split("  .callout {\n    margin-inline");
    assert.ok(grammar);
    const lost = await differs(`${before}}\n`);
    assert.ok(
      lost.some((line) => /^aside callout background-color:/.test(line)),
      lost.join("\n"),
    );
  });

test("the page of the fixture has no fault in four states", async () => {
  assert.deepEqual(await faultsOf(pageWith(block), { fonts: [] }), []);
});

test("without base, no rule is for an element that has no class of the kit", async () => {
  // Elements of a page that knows nothing of the kit.
  const page = await openPage(`<!doctype html><html lang="en"><head>
    <title>Another design</title><style>${cssOf(NAMES.filter((name) => name !== "base"))}</style></head>
    <body><header><nav><ul><li><a href="#a">A</a></li></ul></nav><h1>A</h1></header>
    <main class="shell" id="a"><section><h2>A</h2><h3>A</h3><p>A <em>b</em>
    <strong>c</strong> <code>d</code> <a href="#a">e</a> <time datetime="2026-12-22">f</time></p>
    <ul><li>A</li></ul><ol><li>A</li></ol><dl><div><dt>A</dt><dd>B</dd></div></dl>
    <pre tabindex="0" role="region" aria-label="A"><code>A</code></pre>
    <table><caption>A</caption><thead><tr><th>A</th></tr></thead>
    <tbody><tr><th>A</th><td><a href="#a">B</a></td></tr></tbody></table>
    <figure><svg viewBox="0 0 1 1" aria-hidden="true"><g><path d="M0 0"/><text>A</text></g></svg>
    <figcaption>A</figcaption></figure>
    <details open><summary>A</summary><p hidden>B</p></details>
    <form><label>A <input type="checkbox" checked></label><input type="search">
    <select><option>A</option></select><textarea></textarea><output role="status">A</output>
    <button type="button" aria-pressed="true">A</button><button disabled>B</button></form>
    <div role="tablist"><button role="tab" aria-selected="true">A</button></div>
    <aside><p>A</p></aside></section></main><footer><p>A</p></footer></body></html>`);
  const found = await page.evaluate(() => {
    const rules = [];
    const matched = [];
    const visit = (list, parent) => {
      for (const rule of list) {
        const own = rule.selectorText?.replaceAll("&", `:is(${parent})`);
        if (own) {
          rules.push(own);
          // No element matches a selector that has a pseudo-element.
          const plain = own.replace(/::[\w-]+(\([^)]*\))?/g, "");
          for (const element of document.querySelectorAll(plain))
            matched.push(
              // The custom properties of the root change no look.
              `${element.localName} ${own} ${[...rule.style].filter((name) => !name.startsWith("--"))}`,
            );
        }
        if (rule.cssRules) visit(rule.cssRules, own ?? parent);
      }
    };
    visit(document.styleSheets[0].cssRules);
    return { rules: rules.length, matched };
  });
  assert.ok(found.rules > 200, `${found.rules}`);
  assert.deepEqual([...new Set(found.matched)].sort(), [
    "html :root ",
    "html :root color-scheme",
  ]);
});
