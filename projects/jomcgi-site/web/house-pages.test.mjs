// Proves that the house page check can fail (HOME-2653): the rules of the
// list with invented faults, and an invented site on the path of the real one.
// CI target :house_pages_test.
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { after, before, describe, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { compare, identity, listText, report } from "./house-faults.mjs";
import { measurePages } from "./house-pages.mjs";
import { BEACON } from "./preview-shots.mjs";

const fault = (more) => ({
  check: "type-floor",
  state: { width: 390, theme: "light" },
  element: 'p.note "First words"',
  value: "13 px",
  limit: "14 px",
  count: 1,
  ...more,
});
const on = (page, ...faults) => [{ page, faults }];
const link = (words, value) =>
  fault({
    ...{ check: "touch", element: `a "${words}"`, value },
    limit: "44 by 44 px",
  });

describe("the list", () => {
  const NOTE = "/blog 390 light type-floor: p.note: 13 px";

  test("a listed fault passes, and its count and words do not matter", () => {
    const again = fault({ element: 'p.note "Other words"', count: 7 });
    assert.deepEqual(compare([NOTE], on("/blog", fault(), again)), {
      problems: [],
      list: [NOTE],
    });
  });

  test("a new fault fails and says to fix the page", () => {
    for (const [page, more] of [
      ["/cv", {}],
      ["/blog", { state: { width: 1360, theme: "light" } }],
      ["/blog", { state: { width: 390, theme: "dark" } }],
      ["/blog", { check: "contrast" }],
      ["/blog", { element: 'p.other "First words"' }],
      ["/blog", { value: "11 px" }],
    ]) {
      const measured = [...on("/blog", fault()), ...on(page, fault(more))];
      const { problems, list } = compare([NOTE], measured);
      assert.equal(problems.length, 1, JSON.stringify(more));
      assert.match(problems[0], /^New fault on .* Fix the page\.$/);
      assert.equal(list.length, 2);
    }
    assert.deepEqual(compare([], on("/blog", fault())).problems, [
      'New fault on /blog at 390 px, light. type-floor: p.note "First words": 13 px (limit: 14 px). Fix the page.',
    ]);
  });

  test("a listed fault that is gone fails and says to remove it", () => {
    assert.deepEqual(compare([NOTE], on("/blog")), {
      problems: [
        `The pages no longer have "${NOTE}". Remove it from the list.`,
      ],
      list: [],
    });
  });

  test("a new post adds a link of another width and fails nothing", () => {
    const today = on("/blog", link("homelab", "80.4 by 32.4 px"));
    const { list } = compare([], today);
    assert.deepEqual(list, ["/blog 390 light touch: a: 32.4 px high"]);
    today[0].faults.push(link("ai", "30.2 by 32.4 px"));
    assert.deepEqual(compare(list, today).problems, []);
    // A smaller height is another fault, and so is a width with a good height.
    today[0].faults.push(link("ai", "80.4 by 20 px"));
    today[0].faults.push(link("ai", "30.2 by 44 px"));
    assert.deepEqual(compare(list, today).list, [
      "/blog 390 light touch: a: 20 px high",
      "/blog 390 light touch: a: 30.2 px wide",
      "/blog 390 light touch: a: 32.4 px high",
    ]);
  });

  test("the place of a blank band and the length of a cut do not matter", () => {
    const of = (check, value) => identity("/", fault({ check, value }));
    assert.equal(
      of("dead-space", "300 px blank from 1200 px"),
      "/ 390 light dead-space: p.note: 300 px blank",
    );
    assert.equal(
      of("clipped", "cut 51.5 px at the right"),
      "/ 390 light clipped: p.note: cut at the right",
    );
  });

  test("a class from a hash is no part of the element", () => {
    const of = (element) => identity("/", fault({ element }));
    const same = "/ 390 light type-floor: a.astryx-tab: 13 px";
    assert.equal(of('a.astryx-tab.x1k57tk5.xeuugli.x9f619 "Work"'), same);
    assert.equal(of("a.astryx-tab.svelte-1wj9avl"), same);
    assert.equal(of(`a.astryx-tab.${"x1k57tk5.".repeat(60)}x1k5…`), same);
    assert.equal(
      of('span.figure-b8bac2caab44.svelte-1c59tp5 "0"'),
      "/ 390 light type-floor: span.figure: 13 px",
    );
    // A written class stays, also one that looks a little like a hash.
    assert.equal(
      of("p.x-axis.figure-note"),
      "/ 390 light type-floor: p.x-axis.figure-note: 13 px",
    );
  });

  test("a list that is not sorted or has a line two times fails", () => {
    const measured = on("/", fault(), fault({ value: "12 px" }));
    const { list } = compare([], measured);
    assert.deepEqual(compare(list, measured).problems, []);
    for (const bad of [list.toReversed(), [...list, list[1]]])
      assert.equal(compare(bad, measured).problems.length, 1);
  });

  test("the text of a failure has the full new list", () => {
    const measured = on("/blog", fault(), fault({ value: "12 px" }));
    const result = compare([NOTE, "/ 390 light gone: p: 1 px"], measured);
    const text = report(result);
    for (const problem of result.problems) assert.ok(text.includes(problem));
    const json = text.slice(text.indexOf("\n["));
    assert.deepEqual(JSON.parse(json), [NOTE.replace("13", "12"), NOTE]);
    assert.ok(text.endsWith(listText(result.list)));
  });
});

describe("an invented site", () => {
  const root = mkdtempSync(
    join(process.env.TEST_TMPDIR ?? tmpdir(), "house-pages-"),
  );
  process.env.TMPDIR = root;
  const dist = join(root, "dist");
  const document = (body) =>
    `<!doctype html><html lang="en"><meta name="viewport" content="width=device-width"><title>Page</title><link rel="stylesheet" href="/assets/page.css"><script defer src="${BEACON}"></script><body>${body}`;
  const files = {
    _headers: `/*\n  Content-Security-Policy: default-src 'none'; style-src 'self'; script-src ${BEACON}; img-src https:; connect-src 'self'\n`,
    "assets/page.css":
      "body { color: #000; background: #fff; } .label { font-size: 11px; }",
    "index.html": document("<h1>Clean</h1>"),
    "small.html": document('<h1>Small</h1><p class="label">A small label</p>'),
    "outside.html": document(
      '<h1>Outside</h1><img alt="Far" src="https://outside.invalid/a.png">',
    ),
    "inline.html": document('<h1 style="color: red">Inline</h1>'),
    "missing.html": document(
      '<h1>Missing</h1><link rel="stylesheet" href="/assets/gone.css">',
    ),
  };
  let browser;
  before(async () => {
    for (const [name, text] of Object.entries(files)) {
      mkdirSync(dirname(join(dist, name)), { recursive: true });
      writeFileSync(join(dist, name), text);
    }
    browser = await launchBrowser();
  });
  after(async () => {
    await browser?.close();
    rmSync(root, { recursive: true, force: true });
  });
  const measure = (path, more) =>
    measurePages({
      ...{ dist, fixtures: root, browser, pages: [{ path }] },
      ...more,
    });
  const states = ["1360 dark", "1360 light", "390 dark", "390 light"];

  test("a clean page has no fault and gives four pictures", async () => {
    const out = join(root, "out");
    assert.deepEqual(await measure("/", { out }), on("/"));
    assert.deepEqual(readdirSync(out).sort(), [
      "home-1360-dark.png",
      "home-1360-light.png",
      "home-390-dark.png",
      "home-390-light.png",
    ]);
  });

  test("a planted label of 11 px fails in each state", async () => {
    const { problems, list } = compare([], await measure("/small"));
    assert.deepEqual(
      list,
      states.map((state) => `/small ${state} type-floor: p.label: 11 px`),
    );
    assert.equal(problems.length, 4);
    assert.match(problems[0], /p\.label "A small label": 11 px/);
  });

  test("the policy, a foreign host and a lost file each give a fault", async () => {
    for (const [path, pattern] of [
      ["/inline", /^\/inline .* csp: h1: style-src-attr refused inline$/],
      ["/outside", /^\/outside .* network: img: https:\/\/outside\.invalid/],
      [
        "/missing",
        /^\/missing .* console: html: .* 404 .*\/assets\/gone\.css$/,
      ],
    ]) {
      const { list } = compare([], await measure(path));
      assert.equal(list.length, 4, list.join("\n"));
      for (const line of list) assert.match(line, pattern);
    }
  });

  test("a page without its data is not measured", async () => {
    const pages = [{ path: "/", shows: ".data", timeout: 1_000 }];
    await assert.rejects(measure("/", { pages }), /\/ was not measured/);
  });
});
