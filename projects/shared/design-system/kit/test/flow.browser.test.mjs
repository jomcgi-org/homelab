// Flow and Key: the explainer page, and a flow with the most nodes.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { pageOf } from "./fixture.mjs";

const node = (name) =>
  `<li class="node"><span class="node-name">${name}</span></li>`;
const list = (nodes) =>
  nodes.join('<li class="edge"><span>hands over to</span></li>');
const group = (label, names) =>
  `<li class="group" aria-label="${label}"><ol>${list(names.map(node))}</ol></li>`;
/** Twelve nodes, with a boundary of each kind. */
const TWELVE = pageOf(`<figure class="figure">
  <figcaption class="claim">Twelve parts hand over the work</figcaption>
  <ol class="flow">${list([
    node("Issue tracker"),
    group("One part", ["Connector"]),
    group("Three parts", ["Coder", "Push guard", "Pull request"]),
    node("Continuous integration"),
    node("Reviewer"),
    group("Four parts", [
      "Merge queue",
      "Chart publisher",
      "GitOps controller",
      "Cluster",
    ]),
    `<li class="node" data-role="future"><span class="node-no">1</span><span class="node-name">Rollback</span><span class="node-note">planned</span></li>`,
  ])}</ol></figure>`);

/** Runs in the page: the edges, the sizes of the text and the width. */
function measure() {
  const box = (e) => e.getBoundingClientRect();
  const items = [...document.querySelectorAll(".flow .edge")];
  return {
    nodes: document.querySelectorAll(".flow .node").length,
    beyond: document.documentElement.scrollWidth - innerWidth,
    small: [...document.querySelectorAll(".figure *")]
      .flatMap((e) => ["", "::before", "::after"].map((p) => [e, p]))
      .filter(([e, part]) => {
        const { content, fontSize } = getComputedStyle(e, part || null);
        const shows = part ? /\w/.test(content) : e.textContent.trim();
        return shows && content !== "none" && parseFloat(fontSize) < 14;
      })
      .map(([e, part]) => e.className + part),
    edges: items.map((e) => {
      const [before, own, after] = [
        e.previousElementSibling,
        e,
        e.nextElementSibling,
      ].map((part) => part && box(part));
      return {
        verb: e.querySelector("span")?.innerText.trim(),
        under: before?.bottom <= own.top + 1 && own.bottom <= after?.top + 1,
        beside: before?.right <= own.left + 1 && before.top < own.bottom,
      };
    }),
  };
}

const open = async (page, options) => {
  const tab = await openPage(page, options);
  const result = await tab.evaluate(measure);
  await tab.context().close();
  return result;
};

test("the explainer has no fault, and it reads in full without script", async () => {
  assert.deepEqual(await faultsOf("explainer.html"), []);
  const texts = [];
  for (const script of [true, false]) {
    const tab = await openPage("explainer.html", { script });
    texts.push(await tab.evaluate(() => document.body.innerText));
    await tab.context().close();
  }
  assert.equal(texts[1], texts[0]);
  assert.match(texts[1], /pushes through[\s\S]*Activation: none/);
});

for (const [name, page, count] of [
  ["the explainer", "explainer.html", 10],
  ["a flow of 12 nodes", TWELVE, 12],
])
  test(`${name} runs down on a phone, in text of 14 px or more`, async () => {
    const { nodes, beyond, small, edges } = await open(page, { width: 390 });
    assert.equal(nodes, count);
    assert.equal(beyond, 0);
    assert.deepEqual(small, []);
    assert.equal(edges.length, count - 1);
    assert.ok(edges.every((edge) => edge.under));
  });

test("each edge of the explainer has a verb", async () => {
  const { edges } = await open("explainer.html", { width: 390 });
  assert.equal(edges.length, 9);
  for (const { verb } of edges) assert.match(verb, /^[a-z]+( [a-z]+)?$/);
});

for (const width of [760, 1080, 1360])
  test(`at ${width} px each arrow follows its node on the same row`, async () => {
    for (const page of ["explainer.html", TWELVE]) {
      const { beyond, edges } = await open(page, { width });
      assert.equal(beyond, 0);
      // The boundary of four parts keeps its own three edges from top to bottom.
      const down = edges.filter((edge) => !edge.beside);
      assert.equal(down.length, page === TWELVE ? 3 : 0);
      assert.ok(down.every((edge) => edge.under));
    }
  });

test("a flow of 12 nodes has no fault", async () => {
  assert.deepEqual(await faultsOf(TWELVE), []);
});

test("the focal node differs from a plain one by more than colour", async () => {
  const tab = await openPage("explainer.html");
  const seen = await tab.evaluate(() =>
    [...document.querySelectorAll(".flow .node")].map((e) => ({
      focal: e.dataset.role === "focal",
      border: parseFloat(getComputedStyle(e).borderTopWidth),
      weight: Number(
        getComputedStyle(e.querySelector(".node-name")).fontWeight,
      ),
      note: e.querySelector(".node-note")?.innerText ?? "",
    })),
  );
  await tab.context().close();
  const focal = seen.filter((e) => e.focal);
  assert.deepEqual(focal, [
    { focal: true, border: 2, weight: 600, note: "new: scans the diff" },
  ]);
  for (const plain of seen.filter((e) => !e.focal))
    assert.deepEqual(plain, { focal: false, border: 1, weight: 400, note: "" });
});

test("each number of the flow has its part in the key", async () => {
  const tab = await openPage("explainer.html");
  const read = (selector) =>
    tab.evaluate(
      (s) => [...document.querySelectorAll(s)].map((e) => e.innerText),
      selector,
    );
  const numbers = await read(".flow .node-no");
  assert.deepEqual(numbers, ["1", "2", "3", "4", "5"]);
  assert.deepEqual(await read(".key tbody th"), numbers);
  await tab.context().close();
});
