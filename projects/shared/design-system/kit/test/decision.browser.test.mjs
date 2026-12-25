import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";

const PAGE = "decision.html";
const LINE = "Decision snapshot-store: A, Garage, three copies";
const REFUSED = "The line is selected. Copy it, then paste it in the chat.";

const press = (page, name) => page.getByRole("button", { name }).click();
const lineOf = (page) => page.locator(".readout").textContent();
const selected = (page) => page.evaluate(() => String(getSelection()));

/** What a paste into an empty field gives. */
async function pasted(page) {
  await page.evaluate(() => {
    const field = document.createElement("textarea");
    field.id = "paste";
    document.body.append(field);
    field.focus();
  });
  await page.keyboard.press("ControlOrMeta+V");
  const text = await page.locator("#paste").inputValue();
  await page.evaluate(() => document.getElementById("paste").remove());
  return text;
}

test("the decision page has no fault", async () => {
  assert.deepEqual(await faultsOf(PAGE), []);
});

test("the choice, the copy and a field with text have no fault", async () => {
  // The check opens a page and presses nothing. So this page starts in the
  // state after the choice, with the two kinds of field.
  const page = await openPage(PAGE);
  await press(page, "Choose B");
  await page.getByLabel("Ask me before it goes live").check();
  const body = await page.evaluate(() => {
    const field = document.createElement("label");
    field.className = "field";
    field.innerHTML = '<span>Reason</span><input value="Less disk">';
    document.querySelector(".answer").append(field);
    for (const box of document.querySelectorAll(":checked"))
      box.setAttribute("checked", "");
    document.querySelector('script[src$="kit.js"]').remove();
    return document.documentElement.outerHTML;
  });
  assert.match(body, /B, One-machine object store; ask me before/);
  assert.deepEqual(await faultsOf(`<!doctype html>${body}`), []);
});

test("a reader picks and copies with the keyboard alone", async () => {
  for (const width of [390, 1360]) {
    const page = await openPage(PAGE, { width });
    const focused = () =>
      page.evaluate(() => {
        const el = document.activeElement;
        const box = el.getBoundingClientRect();
        const { outlineStyle, outlineWidth, outlineColor } =
          getComputedStyle(el);
        const probe = document.createElement("i");
        document.body.append(probe);
        probe.style.color = "var(--focus)";
        const focus = getComputedStyle(probe).color;
        probe.remove();
        const top = document.elementFromPoint(
          box.x + box.width / 2,
          Math.max(box.y, 0) + 10,
        );
        return {
          name:
            el.getAttribute("aria-label") ??
            (el.labels?.[0]?.querySelector("span") ?? el).textContent.trim(),
          ring: `${outlineStyle} ${outlineWidth}`,
          inFocusColour: outlineColor === focus,
          onTop: el.contains(top),
        };
      });
    const stops = [];
    const tabTo = async (name) => {
      for (let i = 0; i < 12; i++) {
        await page.keyboard.press("Tab");
        const { name: at, ...shown } = await focused();
        stops.push(at);
        assert.deepEqual(
          shown,
          { ring: "solid 2px", inFocusColour: true, onTop: true },
          `${at} at ${width} px`,
        );
        if (at === name) return;
      }
      assert.fail(`no stop ${name} in ${stops.join(", ")}`);
    };

    await tabTo("Start on Monday");
    await page.keyboard.press("Space");
    await tabTo("Approve A");
    await page.keyboard.press("Enter");
    assert.equal(await lineOf(page), `${LINE}; start on Monday`);
    await tabTo("Choose B");
    await page.keyboard.press("Space");
    assert.equal(
      await lineOf(page),
      "Decision snapshot-store: B, One-machine object store; start on Monday",
    );
    await tabTo("Copy answer");
    await page.keyboard.press("Enter");
    await page.getByText("Copied. Paste the line in the chat.").waitFor();
    assert.equal(await pasted(page), await lineOf(page));
    await page.keyboard.press("Tab");
    assert.deepEqual(stops, [
      "Start now",
      "Start on Monday",
      "Old snapshots",
      "Ask me before it goes live",
      "Approve A",
      "Choose B",
      "Choose C",
      "Copy answer",
    ]);
  }
});

test("a pick writes one line that a screen reader hears", async () => {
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
  assert.equal(await lineOf(page), "");
  assert.deepEqual(await heard(), region);

  await press(page, "Approve A");
  assert.equal(await lineOf(page), LINE);
  assert.deepEqual(await heard(), region);

  await page.getByLabel("Old snapshots").selectOption("copy the old snapshots");
  await page.getByLabel("Ask me before it goes live").check();
  assert.equal(
    await lineOf(page),
    `${LINE}; copy the old snapshots; ask me before it goes live`,
  );
  await press(page, "Choose C");
  assert.match(await lineOf(page), /^Decision snapshot-store: C, Off-site/);
});

test("the pick has its state, and the page has one primary button", async () => {
  const page = await openPage(PAGE);
  const state = () =>
    page.evaluate(() => {
      const names = (selector) =>
        [...document.querySelectorAll(selector)].map((el) =>
          el.textContent.trim(),
        );
      return {
        pressed: names('.actionbar [aria-pressed="true"]'),
        primary: names(".btn.primary"),
        chosen: names("[data-chosen] .option-key"),
        start: names('.seg [aria-pressed="true"]'),
      };
    });
  assert.deepEqual(await state(), {
    pressed: [],
    primary: ["Approve A"],
    chosen: [],
    start: ["Start now"],
  });
  await press(page, "Approve A");
  await press(page, "Choose C");
  await press(page, "Start on Monday");
  assert.deepEqual(await state(), {
    pressed: ["Choose C"],
    primary: ["Copy answer"],
    chosen: ["C"],
    start: ["Start on Monday"],
  });
});

test("copy uses the clipboard, or it leaves the line selected", async () => {
  // This page has no https, so the browser gives it no navigator.clipboard,
  // and the copy takes the older way to the real clipboard.
  const copied = await openPage(PAGE);
  await press(copied, "Approve A");
  await press(copied, "Copy answer");
  await copied.getByText("Copied. Paste the line in the chat.").waitFor();
  assert.equal(await pasted(copied), LINE);

  const modern = await openPage(PAGE);
  await modern.evaluate(() => {
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: async (text) => (globalThis.written = text) },
    });
  });
  await press(modern, "Approve A");
  await press(modern, "Copy answer");
  await modern.getByText("Copied. Paste the line in the chat.").waitFor();
  assert.equal(await modern.evaluate(() => globalThis.written), LINE);

  const refused = await openPage(PAGE);
  await refused.evaluate(() => {
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: () => Promise.reject(new Error("refused")) },
    });
    document.execCommand = () => false;
  });
  await press(refused, "Approve A");
  await press(refused, "Copy answer");
  await refused.getByText(REFUSED).waitFor();
  assert.equal(await selected(refused), LINE);

  // A new choice makes the old words untrue.
  await press(refused, "Choose B");
  assert.equal(await refused.getByText(REFUSED).count(), 0);
});

test("no state of the page says that an answer arrived", async () => {
  const page = await openPage(PAGE);
  const check = async (state) =>
    assert.doesNotMatch(
      await page.evaluate(() => document.documentElement.outerHTML),
      /\b(?:sent|recorded|received)\b/i,
      state,
    );
  await check("start");
  for (const name of ["Approve A", "Choose B", "Choose C"]) {
    await press(page, name);
    await check(name);
  }
  await press(page, "Copy answer");
  await page.getByText("Copied.").waitFor();
  await check("copied");
  await page.evaluate(() => {
    document.execCommand = () => false;
  });
  await press(page, "Copy answer");
  await page.getByText(REFUSED).waitFor();
  await check("refused");
});

test("on a phone the bar stays at the bottom and covers no text at the end", async () => {
  const page = await openPage(PAGE, { width: 390 });
  const measure = (y) =>
    page.evaluate(async (top) => {
      scrollTo(0, top);
      await new Promise(requestAnimationFrame);
      const bar = document.querySelector(".actionbar");
      const box = bar.getBoundingClientRect();
      const covered = [];
      const walk = document.createTreeWalker(document.body, 4);
      while (walk.nextNode()) {
        if (bar.contains(walk.currentNode) || !walk.currentNode.data.trim())
          continue;
        const range = document.createRange();
        range.selectNodeContents(walk.currentNode);
        for (const line of range.getClientRects())
          if (line.bottom > box.top && line.top < box.bottom)
            covered.push(walk.currentNode.data.trim());
      }
      return {
        bottom: Math.round(innerHeight - box.bottom),
        left: box.left,
        width: box.width,
        covered,
      };
    }, y);
  const atEnd = { bottom: 0, left: 0, width: 390, covered: [] };

  assert.equal((await measure(0)).bottom, 0);
  assert.deepEqual(await measure(1e6), atEnd);
  // The bar is higher after the choice, and higher again with a long line.
  await press(page, "Approve A");
  await page.getByLabel("Old snapshots").selectOption("copy the old snapshots");
  await page.getByLabel("Ask me before it goes live").check();
  await press(page, "Start on Monday");
  assert.equal((await measure(0)).bottom, 0);
  assert.deepEqual(await measure(1e6), atEnd);

  // A low window has no room for it, so there it is in the flow.
  await page.setViewportSize({ width: 667, height: 375 });
  const flow = () =>
    page.evaluate(
      () => getComputedStyle(document.querySelector(".actionbar")).position,
    );
  assert.equal(await flow(), "static");
  await page.setViewportSize({ width: 1360, height: 900 });
  assert.equal(await flow(), "static");
});

test("without script the page reads in full and has no control", async () => {
  const texts = (page) =>
    page.evaluate(() => {
      const shown = [];
      const walk = document.createTreeWalker(document.body, 4);
      while (walk.nextNode()) {
        const { data, parentElement } = walk.currentNode;
        // The words of a control show only when the control works.
        if (
          data.trim() &&
          parentElement.checkVisibility() &&
          !parentElement.closest("button, select, label, [role=status]")
        )
          shown.push(data.replace(/\s+/g, " ").trim());
      }
      return shown;
    });
  const plain = await openPage(PAGE, { script: false });
  const live = await openPage(PAGE);
  await press(live, "Approve A");
  const still = await texts(plain);
  assert.deepEqual(
    (await texts(live)).filter((text) => !still.includes(text)),
    [],
  );
  assert.ok(still.includes("Reply in the chat with A, B or C."));
  assert.ok(still.includes("Off-site bucket"));
  assert.equal(await plain.locator("td:visible").count(), 15);
  assert.equal(
    await plain.locator(":is(button, input, select):visible").count(),
    0,
  );
});

test("on paper the page is ink on white, and the answer stays", async () => {
  const page = await openPage(PAGE, { width: 673, theme: "dark" });
  await press(page, "Choose B");
  await page.emulateMedia({ media: "print", colorScheme: "dark" });
  const paper = await page.evaluate(() => ({
    wide: document.documentElement.scrollWidth,
    ground: getComputedStyle(document.documentElement).backgroundColor,
    ink: [".readout", "[data-chosen] .option-key"].map(
      (part) => getComputedStyle(document.querySelector(part)).color,
    ),
    controls: [...document.querySelectorAll("button, select, input")].filter(
      (el) => el.checkVisibility(),
    ).length,
    how: document.querySelector(".actionbar-how").checkVisibility(),
  }));
  assert.equal(paper.wide, 673);
  assert.equal(paper.ground, "rgba(0, 0, 0, 0)");
  // The ink of the light theme.
  assert.deepEqual(paper.ink, ["rgb(20, 24, 31)", "rgb(20, 24, 31)"]);
  assert.equal(paper.controls, 0);
  assert.equal(paper.how, true);
  assert.equal(await page.locator(".readout").isVisible(), true);
});
