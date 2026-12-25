import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";

const PAGE = "console.html";
const STAGES = { Queue: 6, Running: 6, Review: 5, "Merged today": 5 };
const NAMES = Object.keys(STAGES);
const ALL = Object.values(STAGES).reduce((a, b) => a + b);

const readout = (page) => page.locator(".readout").textContent();
const field = (page) => page.getByLabel("Filter by title or id");
const toggle = (page) => page.getByLabel("Needs you only");
const project = (page, name) =>
  page.getByRole("group", { name: "Project" }).getByText(name, { exact: true });
const tab = (page, name) => page.getByRole("tab", { name });
/** The words of each tab in one line, such as "Queue 6". */
const tabs = async (page) =>
  (await page.getByRole("tab").allTextContents()).map((text) =>
    text.replace(/\s+/g, " ").trim(),
  );
const ids = (page) => page.locator(".row-id:visible").allTextContents();
const unfiltered = NAMES.map((name) => `${name} ${STAGES[name]}`);

/** The page as it is now, as text with no script. The check presses nothing. */
async function frozen(page) {
  const body = await page.evaluate(() => {
    for (const box of document.querySelectorAll(":checked"))
      box.setAttribute("checked", "");
    for (const input of document.querySelectorAll("input[type=text]"))
      input.setAttribute("value", input.value);
    document.querySelector('script[src$="kit.js"]').remove();
    return document.documentElement.outerHTML;
  });
  return `<!doctype html>${body}`;
}

test("the console has no fault", async () => {
  assert.deepEqual(await faultsOf(PAGE), []);
});

test("an open row, a filter and the empty state have no fault", async () => {
  const page = await openPage(PAGE);
  await page.locator(".row:visible summary").first().click();
  await field(page).fill("block");
  assert.equal(await page.locator(".row-body:visible").count(), 1);
  const open = await frozen(page);
  assert.match(open, /1 of 6 rows matches\./);
  assert.deepEqual(await faultsOf(open), []);

  const none = await openPage(PAGE);
  await toggle(none).check();
  await tab(none, "Merged today").click();
  assert.equal(await none.locator(".empty:visible").count(), 1);
  assert.deepEqual(await faultsOf(await frozen(none)), []);
});

test("without script the page has each row of each stage and no control", async () => {
  /** Each piece of text that shows, but not the words of a control. */
  const texts = (page) =>
    page.evaluate(() => {
      const shown = [];
      const walk = document.createTreeWalker(document.body, 4);
      while (walk.nextNode()) {
        const { data, parentElement } = walk.currentNode;
        if (
          data.trim() &&
          parentElement.checkVisibility() &&
          !parentElement.closest("button, label, [role=status]")
        )
          shown.push(data.replace(/\s+/g, " ").trim());
      }
      return shown;
    });
  for (const width of [390, 1360]) {
    const page = await openPage(PAGE, { width, script: false });
    const stages = await page.locator(".board > section").evaluateAll((all) =>
      all.map((section) => {
        const seen = (part) =>
          [...section.querySelectorAll(part)].filter((el) =>
            el.checkVisibility(),
          );
        return [seen("h3")[0]?.textContent, seen(".row").length];
      }),
    );
    assert.deepEqual(stages, Object.entries(STAGES));
    assert.equal(
      await page
        .locator(":is(button, input, select, [role=tab], [role=tablist])")
        .locator("visible=true")
        .count(),
      0,
    );
    // A row opens without script.
    await page.locator("summary").last().click();
    assert.equal(await page.locator(".row-body:visible").count(), 1);

    const still = await texts(page);
    const live = await openPage(PAGE, { width });
    await live.locator(".row:visible summary").first().click();
    await page.locator("summary").first().click();
    still.push(...(await texts(page)));
    assert.deepEqual(
      (await texts(live)).filter((text) => !still.includes(text)),
      [],
    );
  }
});

test("the keys move between the tabs, and one tab is a tab stop", async () => {
  const page = await openPage(PAGE);
  assert.deepEqual(await tabs(page), unfiltered);
  const state = () =>
    page.evaluate(() => {
      const all = [...document.querySelectorAll('[role="tab"]')];
      const name = (el) => el.firstChild.textContent;
      const panels = [...document.querySelectorAll('[role="tabpanel"]')].filter(
        (panel) => panel.checkVisibility(),
      );
      return {
        focus: name(document.activeElement),
        stops: all.filter((el) => el.tabIndex === 0).map(name),
        selected: all.filter((el) => el.ariaSelected === "true").map(name),
        panels: panels.map((panel) =>
          name(document.getElementById(panel.getAttribute("aria-labelledby"))),
        ),
        ring: getComputedStyle(document.activeElement).outline.includes(
          "solid 2px",
        ),
      };
    });
  await page.keyboard.press("Tab");
  // The summaries come after the tabs, so the first stop is a tab.
  for (const [key, name] of [
    [null, "Queue"],
    ["ArrowRight", "Running"],
    ["ArrowRight", "Review"],
    ["End", "Merged today"],
    ["ArrowRight", "Queue"],
    ["ArrowLeft", "Merged today"],
    ["ArrowLeft", "Review"],
    ["Home", "Queue"],
    // The browser owns this one: it moves in the history.
    ["Alt+ArrowRight", "Queue"],
  ]) {
    if (key) await page.keyboard.press(key);
    assert.deepEqual(
      await state(),
      {
        focus: name,
        stops: [name],
        selected: [name],
        panels: [name],
        ring: true,
      },
      `${key} to ${name}`,
    );
  }
  await page.keyboard.press("Tab");
  assert.equal(
    await page.evaluate(() => document.activeElement.textContent.trim()),
    "All",
  );

  await tab(page, "Review").click();
  assert.deepEqual((await state()).selected, ["Review"]);
  assert.equal((await ids(page))[0], "HOME-1902");
});

test("each filter updates the count in the readout and in the tab", async () => {
  const page = await openPage(PAGE);
  assert.equal(await readout(page), "");

  await project(page, "HOME").click();
  assert.equal(await readout(page), "2 of 6 rows match.");
  assert.deepEqual(await tabs(page), [
    "Queue 2 of 6",
    "Running 4 of 6",
    "Review 3 of 5",
    "Merged today 3 of 5",
  ]);
  assert.deepEqual(await ids(page), ["HOME-1914", "HOME-1916"]);
  // The filter goes along to the next tab, and the sentence stays true.
  await tab(page, "Running").click();
  assert.equal(await readout(page), "4 of 6 rows match.");

  await toggle(page).check();
  assert.equal(await readout(page), "1 of 6 rows matches.");
  assert.equal((await tabs(page))[1], "Running 1 of 6");
  assert.deepEqual(await ids(page), ["HOME-1911"]);
  await toggle(page).uncheck();
  await project(page, "All").click();
  assert.equal(await readout(page), "All 6 rows show.");
  assert.deepEqual(await tabs(page), unfiltered);

  // The source breaks this title over two lines, and the reader types capitals.
  await field(page).fill(" LOCK  file at ");
  await tab(page, "Review").click();
  assert.equal(await readout(page), "1 of 5 rows matches.");
  assert.equal((await tabs(page))[2], "Review 1 of 5");
  assert.deepEqual(await ids(page), ["HOME-1902"]);
  await field(page).fill("intsec-4");
  assert.deepEqual(await ids(page), ["INTSEC-477"]);
  await field(page).fill("");
  assert.equal(await readout(page), "All 5 rows show.");
});

/** A board with tabs only: no filter bar, no readout, no list and no id. */
const BARE = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <title>Tabs only</title>
    <link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/kit.css" />
    <script defer src="https://artifact.jomcgi.dev/_lib/kit.js"></script>
  </head>
  <body>
    <main class="page">
      <div class="board">
        <div class="tabs" role="tablist" aria-label="Parts" hidden></div>
        <section>
          <h3>First</h3>
          <p>One.</p>
        </section>
        <section>
          <h3>Second</h3>
          <p>Two.</p>
        </section>
      </div>
    </main>
  </body>
</html>`;

test("a board with no filter bar has its tabs, with no count", async () => {
  const page = await openPage(BARE);
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  assert.deepEqual(await tabs(page), ["First", "Second"]);
  /** The text of the panel in sight. A hidden heading is not in it. */
  const shown = async () =>
    (await page.locator('[role="tabpanel"]:visible').allInnerTexts()).map(
      (text) => text.trim(),
    );
  assert.deepEqual(await shown(), ["One."]);
  await tab(page, "Second").click();
  assert.deepEqual(await shown(), ["Two."]);
  // Each tab names a panel that is in the page.
  const named = await page.evaluate(() =>
    [...document.querySelectorAll('[role="tab"]')].map(
      (el) =>
        document.getElementById(el.getAttribute("aria-controls"))?.role ?? "",
    ),
  );
  assert.deepEqual(named, ["tabpanel", "tabpanel"]);
  assert.deepEqual(errors, []);
  // Without script the same page shows both sections and no tab.
  const plain = await openPage(BARE, { script: false });
  assert.equal(await plain.getByRole("tab").count(), 0);
  assert.equal(await plain.locator("section:visible").count(), 2);
});

test("no match shows the empty state, and its button brings every row back", async () => {
  const page = await openPage(PAGE);
  const empty = page.locator(".empty:visible");
  assert.equal(await empty.count(), 0);
  await project(page, "GRIM").click();
  await toggle(page).check();
  await field(page).fill("reader");
  assert.equal(await readout(page), "0 of 6 rows match.");
  assert.deepEqual(await ids(page), []);
  assert.match(
    await empty.textContent(),
    /^\s*No row in Queue matches the filter\.\s+Clear filter\s*$/,
  );
  await empty.getByRole("button", { name: "Clear filter" }).click();

  assert.equal(await empty.count(), 0);
  assert.equal(await readout(page), "All 6 rows show.");
  assert.deepEqual(await tabs(page), unfiltered);
  assert.equal(await page.locator(".row[hidden]").count(), 0);
  assert.equal((await ids(page)).length, 6);
  assert.equal(await field(page).inputValue(), "");
  assert.equal(await toggle(page).isChecked(), false);
  assert.equal(await project(page, "All").getAttribute("aria-pressed"), "true");
  // The focus does not fall back to the top of the page.
  assert.equal(
    await page.evaluate(() => document.activeElement.id),
    "stage-queue-tab",
  );
});

test("a screen reader hears the readout", async () => {
  const page = await openPage(PAGE);
  const cdp = await page.context().newCDPSession(page);
  const { root } = await cdp.send("DOM.getDocument");
  const { nodeId } = await cdp.send("DOM.querySelector", {
    nodeId: root.nodeId,
    selector: ".readout",
  });
  /** What the browser gives to assistive technology for the readout. */
  const heard = async () => {
    const { nodes } = await cdp.send("Accessibility.getPartialAXTree", {
      nodeId,
      fetchRelatives: false,
    });
    const [{ ignored, role, properties = [] }] = nodes;
    const live = properties.find(({ name }) => name === "live")?.value.value;
    return { ignored, role: role?.value, live };
  };
  // The region must be there before its text, or the text is not a change.
  const region = { ignored: false, role: "status", live: "polite" };
  assert.equal(await readout(page), "");
  assert.deepEqual(await heard(), region);
  await toggle(page).check();
  assert.equal(await readout(page), "1 of 6 rows matches.");
  assert.deepEqual(await heard(), region);
});

test("at 390 px the open rows fit, and the tabs scroll in their own box", async () => {
  const page = await openPage(PAGE);
  const measure = () =>
    page.evaluate(() => {
      const list = document.querySelector(".tabs");
      const box = list.getBoundingClientRect();
      const all = [...list.children].map((el) => el.getBoundingClientRect());
      const on = list
        .querySelector('[aria-selected="true"]')
        .getBoundingClientRect();
      return {
        page: document.documentElement.scrollWidth,
        scrolls: list.scrollWidth > list.clientWidth,
        lines: new Set(all.map(({ top }) => top)).size,
        low: all.filter(({ width, height }) => width < 44 || height < 44)
          .length,
        inView: on.left >= box.left - 1 && on.right <= box.right + 1,
      };
    });
  const good = { page: 390, scrolls: true, lines: 1, low: 0, inView: true };
  for (const filtered of [false, true]) {
    // The counts of a filter are longer, so the row is longer too.
    if (filtered) await project(page, "HOME").click();
    for (const name of NAMES) {
      await tab(page, name).click();
      for (const row of await page.locator(".row:visible summary").all())
        if (!filtered) await row.click();
      assert.deepEqual(await measure(), good, `${name}, filter ${filtered}`);
    }
  }
  // More than one row stays open, and a tab or a filter closes none.
  assert.equal(await page.locator(".row > details[open]").count(), ALL);
});

test("on paper each row shows with its body, in ink on white", async () => {
  const page = await openPage(PAGE, { width: 673, theme: "dark" });
  await project(page, "GRIM").click();
  await toggle(page).check();
  await page.emulateMedia({ media: "print", colorScheme: "dark" });
  const paper = await page.evaluate(() => {
    const shown = (selector) =>
      [...document.querySelectorAll(selector)].filter((el) =>
        el.checkVisibility(),
      ).length;
    return {
      wide: document.documentElement.scrollWidth,
      headings: shown(".board h3"),
      rows: shown(".row-title"),
      bodies: shown(".row-body dd"),
      controls: shown("button, input, [role=tab], .readout, .empty, .chev"),
      ink: getComputedStyle(document.querySelector(".row-title")).color,
      ground: getComputedStyle(document.querySelector(".row-body"))
        .backgroundColor,
    };
  });
  assert.deepEqual(paper, {
    wide: 673,
    headings: NAMES.length,
    rows: ALL,
    bodies: ALL * 4,
    controls: 0,
    // The ink of the light theme.
    ink: "rgb(20, 24, 31)",
    ground: "rgba(0, 0, 0, 0)",
  });
});
