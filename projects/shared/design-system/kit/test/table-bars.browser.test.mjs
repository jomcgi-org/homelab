// The table with bars: its bars, its sort, and the plain table without script.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { KIT_CSS } from "./rules.mjs";

const REPORT = "report-charts.html";
const WIDTHS = [390, 1360];

const tablePage = (attributes, head, rows) =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Table</title>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="${KIT_CSS}"><script defer src="${KIT_CSS.replace(/css$/, "js")}"></script></head>
  <body><main class="page"><h1>Planted</h1><figure class="figure">
  <div class="table-wrap" tabindex="0" role="region" aria-label="Planted">
  <table class="table" ${attributes}><thead><tr>${head}</tr></thead><tbody>${rows
    .map(
      ([name, ...cells], i) =>
        `<tr${i === 1 ? " data-focal" : ""}><th scope="row">${name}</th>${cells.map((cell) => `<td class="num">${cell}</td>`).join("")}</tr>`,
    )
    .join("")}</tbody></table></div></figure></main></body></html>`;

const HARD = tablePage(
  "data-bars data-sort",
  `<th scope="col">Cause of the wait</th><th scope="col" class="num" data-bar>Median minutes of wait</th>
   <th scope="col" class="num">Share</th><th scope="col" class="num" data-bar>GitHub requests</th>`,
  [
    [
      "Conflicts on the one lock file that each service of the repository shares",
      "12,345.67",
      "61%",
      "1,204,331",
    ],
    ["a/path/with/no/space/kit.browser.test.mjs", "7,100", "35%", "no data"],
    ["Rebases after a merge to the main branch", "no data", "none", "88,012"],
    ["Other", "0", "4%", "1,204,331"],
  ],
);

/** Runs in the page: the rows, the bars and the state of the heads. */
function stateOf() {
  const line = (e) => e.textContent.replace(/\s+/g, " ").trim();
  const box = (e) => {
    const { left, top, right, bottom } = e.getBoundingClientRect();
    return { left, top, right, bottom };
  };
  const table = document.querySelector("table[data-bars]");
  return {
    names: [...table.tBodies[0].rows].map((row) => line(row.cells[0])),
    focal: line(table.querySelector("tr[data-focal]").cells[0]),
    sorted: [...table.tHead.rows[0].cells].map((th) =>
      th.getAttribute("aria-sort"),
    ),
    buttons: [...table.querySelectorAll("button")].map(box),
    said: line(document.querySelector(".sort-status")),
    figure: table.closest("figure").getBoundingClientRect().height,
    cells: [...table.tBodies[0].rows].flatMap((row) =>
      [...row.cells].slice(1).map((cell, k) => {
        const range = document.createRange();
        range.selectNodeContents(cell);
        const svg = cell.querySelector("svg");
        if (svg) range.setEndBefore(svg);
        const bar = cell.querySelector(".bar");
        return {
          k,
          focal: "focal" in row.dataset,
          text: line(cell),
          number: box(range),
          lines: range.getClientRects().length,
          bar: bar && { ...box(bar), role: bar.dataset.role },
        };
      }),
    ),
  };
}

test("each bar is in proportion from zero, and beside its number", async () => {
  let seen = 0;
  for (const page of [REPORT, HARD])
    for (const width of WIDTHS)
      for (const theme of ["light", "dark"]) {
        const tab = await openPage(page, { width, theme });
        const { cells, focal } = await tab.evaluate(stateOf);
        await tab.context().close();
        for (const k of [0, 2]) {
          const own = cells.filter((cell) => cell.k === k);
          const all = own.map(({ text }) =>
            parseFloat(text.replaceAll(",", "")),
          );
          const drawn = own.filter(({ bar }) => bar);
          assert.equal(drawn.length, all.filter(Number.isFinite).length);
          const most = Math.max(...all.filter(Number.isFinite));
          const top = own[all.indexOf(most)].bar;
          own.forEach(({ bar, text, number, focal: here }, i) => {
            const where = `${width} px, ${theme}: ${text}`;
            if (!Number.isFinite(all[i])) return assert.equal(bar, null, where);
            assert.ok(Math.abs(bar.left - top.left) < 0.05, `${where}: zero`);
            const factor =
              (bar.right - bar.left) / (top.right - top.left) / (all[i] / most);
            if (all[i]) assert.ok(factor >= 0.95 && factor <= 1.05, where);
            else assert.equal(bar.right - bar.left, 0, where);
            assert.ok(number.right + 4 <= bar.left, `${where}: on its number`);
            assert.equal(bar.role, here ? "focal" : "ink", where);
            seen += 1;
          });
        }
        assert.ok(focal);
      }
  assert.ok(seen > 40);
});

test("no two texts of a table touch, no number breaks, and none is cut", async () => {
  for (const page of [REPORT, HARD])
    for (const width of WIDTHS)
      for (const theme of ["light", "dark"]) {
        const tab = await openPage(page, { width, theme });
        const where = `${width} px, ${theme}`;
        const faults = await tab.evaluate(() => {
          const table = document.querySelector("table[data-bars]");
          const wrap = table.closest(".table-wrap");
          const faults = [];
          const boxes = [];
          for (const cell of table.querySelectorAll("th, td")) {
            const text = cell.textContent.trim();
            const range = document.createRange();
            range.selectNodeContents(cell);
            const lines = [...range.getClientRects()].filter((r) => r.width);
            const inside = cell.getBoundingClientRect();
            for (const r of lines) {
              if (r.left < inside.left - 0.5 || r.right > inside.right + 0.5)
                faults.push(`out of its cell: ${text}`);
              for (const other of boxes)
                if (
                  other.cell !== cell &&
                  r.left < other.right &&
                  other.left < r.right &&
                  r.top < other.bottom - 1 &&
                  other.top < r.bottom - 1
                )
                  faults.push(`${text} touches ${other.text}`);
              const { left, right, top, bottom } = r;
              boxes.push({ cell, text, left, right, top, bottom });
            }
            if (cell.matches("td") && inside.height > 60 && lines.length > 2)
              faults.push(`a number breaks: ${text}`);
          }
          // What the box does not show, it can scroll to.
          const last = wrap.scrollWidth - wrap.clientWidth;
          wrap.scrollLeft = last;
          const end = table.getBoundingClientRect().right;
          if (end > wrap.getBoundingClientRect().right + 0.5)
            faults.push("the table is cut");
          if (document.documentElement.scrollWidth > innerWidth)
            faults.push("the page scrolls sideways");
          return faults;
        });
        await tab.context().close();
        assert.deepEqual(faults, [], where);
      }
});

const order = "Deps Fix Feature Docs Infra Test".split(" ");

test("a sort by keyboard turns the rows, and a screen reader hears it", async () => {
  const tab = await openPage(REPORT);
  const press = async (key) => {
    await tab.keyboard.press(key);
    return tab.evaluate(stateOf);
  };
  const start = await tab.evaluate(stateOf);
  assert.deepEqual(start.names, order);
  assert.deepEqual(start.sorted, [null, "descending", null, null]);
  // The status is there before the first press, so each change is heard.
  assert.equal(start.said, "");
  assert.equal(start.buttons.length, 4);
  for (const { left, right, top, bottom } of start.buttons)
    assert.ok(right - left >= 44 && bottom - top >= 44);

  // From the box of the table, each Tab goes to the next head.
  await tab.locator(".table-wrap").focus();
  for (let i = 0; i < 4; i += 1) await tab.keyboard.press("Tab");
  const down = await press("Enter");
  assert.equal(down.names.join(" "), "Infra Feature Fix Test Docs Deps");
  assert.deepEqual(down.sorted, [null, null, null, "descending"]);
  assert.equal(down.said, "Sorted by Median wait, largest first.");
  const up = await press("Space");
  // Fix and Test have one number, and keep the order of the author.
  assert.equal(up.names.join(" "), "Deps Docs Fix Test Feature Infra");
  assert.deepEqual(up.sorted, [null, null, null, "ascending"]);
  assert.equal(up.said, "Sorted by Median wait, smallest first.");
  // The mark of the head shows the order, so the result takes no room.
  assert.equal(up.figure, start.figure);
  assert.equal(up.focal, "Deps");
  assert.deepEqual(
    up.cells.filter(({ bar }) => bar?.role === "focal").map((c) => c.text),
    ["41", "2"],
  );

  // The author's order is a sort by merged PRs, so another column resets it.
  await tab.keyboard.press("Shift+Tab");
  await tab.keyboard.press("Shift+Tab");
  const merged = await press("Enter");
  assert.deepEqual(merged.names, order);
  assert.equal(merged.said, "Sorted by Merged PRs, largest first.");
  await tab.keyboard.press("Shift+Tab");
  const names = await press("Enter");
  assert.deepEqual(names.names, order.toSorted());
  assert.equal(names.said, "Sorted by Work, A to Z.");
  assert.equal((await press("Enter")).said, "Sorted by Work, Z to A.");
  const live = await tab.locator(".sort-status").ariaSnapshot();
  assert.match(live, /status: Sorted by Work, Z to A\./);
  await tab.context().close();
});

test("a row with no number is last in both orders", async () => {
  const tab = await openPage(HARD);
  const start = await tab.evaluate(stateOf);
  assert.deepEqual(start.sorted, [null, null, null, null]);
  const button = tab.getByRole("button", { name: "GitHub requests" });
  for (const words of ["largest", "smallest"]) {
    await button.click();
    const { names, said, cells } = await tab.evaluate(stateOf);
    assert.equal(names.at(-1), start.names[1], words);
    // The status has the name as the head has it.
    assert.equal(said, `Sorted by GitHub requests, ${words} first.`);
    assert.equal(cells.at(-1).text, "no data");
  }
  const style = await tab
    .locator("tr[data-focal] td.gap")
    .evaluate((cell) => getComputedStyle(cell).fontWeight);
  assert.equal(style, "400");
  await tab.context().close();
});

test("without script the table is plain, in the order of the author", async () => {
  const tab = await openPage(REPORT, { script: false });
  const table = tab.locator("table[data-bars]");
  assert.equal(await table.locator("button, svg").count(), 0);
  assert.equal(await tab.locator(".sort-status").count(), 0);
  assert.deepEqual(await table.locator("tbody th").allTextContents(), order);
  await tab.context().close();
});

test("a table that the script cannot draw or sort says why", async () => {
  const head = '<th>A</th><th class="num" data-bar>B</th>';
  const rows = [
    ["x", "3"],
    ["y", "−4"],
  ];
  for (const [page, reason] of [
    [tablePage("data-bars", head, rows), /^Bars of "B": .*under zero/],
    [
      tablePage("data-sort", head, rows).replace('"table"', '"table stack"'),
      /^data-sort on a table\.stack/,
    ],
  ]) {
    const tab = await openPage("<!doctype html><title>Empty</title>");
    const errors = [];
    tab.on("console", (message) => errors.push(message.text()));
    await tab.setContent(page);
    await tab.waitForFunction(() => globalThis.Kit);
    await tab.evaluate(() => {});
    assert.equal(errors.length, 1, errors.join());
    assert.match(errors[0], reason);
    assert.equal(await tab.locator("table :is(svg, button)").count(), 0);
    await tab.context().close();
  }
});

test("a hard table has no fault", async () => {
  assert.deepEqual(await faultsOf(HARD), []);
});
