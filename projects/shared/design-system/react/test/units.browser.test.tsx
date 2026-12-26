// The unit plot in a page: its markup beside the one of the kit, and what it
// does for a mouse, a finger and the keys.
import { renderToString } from "react-dom/server";
import { expect, test } from "vitest";
import {
  drawnUnits,
  linksOf,
  unitGrid,
  unitItems,
} from "../../kit/test/units-page.mjs";
import {
  APP,
  finger,
  keep,
  LIVE,
  openPage,
  pageOf,
  type Point,
  type Theme,
} from "./browser.ts";
import type { Live } from "./live.tsx";
import { Units } from "./parts.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;
type Props = Parameters<Live["units"]>[0];

const close = (page: Page) => page.context().close();

async function pageWith(props: Props, options = {}) {
  const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), options);
  await page.evaluate((given) => live.units(given), props);
  return page;
}

/** What the plot says, and where the focus is. */
const readerOf = (page: Page) =>
  page.evaluate(() => {
    const own = document.querySelector(".chart") as HTMLElement;
    const front = own.querySelector(".chart-front") as SVGElement;
    const { activeElement: focus } = document;
    return {
      state: !front.childElementCount
        ? "rest"
        : front.querySelector(".unit-ring")
          ? "hold"
          : "peek",
      id: own.querySelector(".unit-answer code")?.textContent ?? "",
      said: own.querySelector("[role=status]")?.textContent ?? "",
      focus: focus?.matches(".chart-plot") ? "plot" : (focus?.tagName ?? ""),
    };
  });

/** The middle of the square of an item, in the window. */
async function placeOf(page: Page, i: number, count: number): Promise<Point> {
  const box = await page.evaluate(() => {
    const own = document.querySelector(".chart") as HTMLElement;
    const { left, top } = own
      .querySelector(".chart-svg")!
      .getBoundingClientRect();
    const most = getComputedStyle(own).getPropertyValue("--unit-height");
    return { left, top, width: own.clientWidth, most: parseFloat(most) };
  });
  const { pitch, rows } = unitGrid(count, box.width, box.most);
  return {
    x: box.left + (Math.floor(i / rows) + 0.5) * pitch,
    y: box.top + ((i % rows) + 0.5) * pitch,
  };
}

const COUNT = 1367;
const LIST = unitItems(COUNT);
const idOf = (i: number) => LIST[i]!.id;

/** The plot of 1,367 items, and one way to touch each of its squares. */
async function plotOf(props: Partial<Props> = {}, options = {}) {
  const page = await pageWith({ count: COUNT, ...props }, options);
  const at = (i: number) => placeOf(page, i, COUNT);
  const move = async (i: number) => {
    const { x, y } = await at(i);
    await page.mouse.move(x, y);
  };
  const click = async (i: number) => {
    await move(i);
    await page.mouse.down();
    await page.mouse.up();
  };
  return { page, at, move, click };
}

/** The first difference between the figure of React and the one of the kit. */
const differenceFrom = (page: Page, markup: string) =>
  page.evaluate((html) => {
    const place = document.createElement("div");
    place.innerHTML = html;
    const own = document.querySelector(".figure")!.cloneNode(true) as Element;
    // React makes the id of the claim, and the test opened the fold.
    const claim = own.querySelector(".claim")!;
    const plot = own.querySelector(".chart-plot")!;
    if (plot.getAttribute("aria-labelledby") !== claim.id) return "the name";
    claim.id = "claim";
    plot.setAttribute("aria-labelledby", "claim");
    own.querySelector("details")!.removeAttribute("open");
    // A script gives the view its width, and nothing else.
    const view = own.querySelector<HTMLElement>(".unit-view");
    if (view?.style.length === 1 && view.style[0] === "--unit-view")
      view.removeAttribute("style");
    const [one, two] = [own, place.firstElementChild!].map((figure) => {
      for (const each of [figure, ...figure.querySelectorAll("*")]) {
        const all = [...each.attributes].sort((a, b) =>
          a.name < b.name ? -1 : 1,
        );
        for (const { name } of all) each.removeAttribute(name);
        for (const { name, value } of all) each.setAttribute(name, value);
      }
      return figure.outerHTML;
    }) as [string, string];
    if (one === two) return "";
    let i = 0;
    while (one[i] === two[i]) i += 1;
    return `React: ${one.slice(i - 80, i + 80)}\nkit: ${two.slice(i - 80, i + 80)}`;
  }, markup);

test.each([
  { count: 1367, width: 390, most: 260 },
  { count: 1367, width: 390, most: 260, leads: "open" as const },
  { count: 1367, width: 390, most: 130, dense: true },
  { count: 1367, width: 1360, most: 130 },
  { count: 2500, width: 390, most: 260 },
])(
  "the drawing is the markup of the kit: $count items, $width px, dense: $dense, leads: $leads",
  async ({ count, width, most, dense, leads }) => {
    const page = await pageWith({ count, dense, leads }, { width });
    const items = unitItems(count);
    await page.evaluate(() =>
      document.querySelector<HTMLElement>("summary")!.click(),
    );
    const room = await page
      .locator(".chart")
      .evaluate((own) => own.clientWidth);
    const base = { width: room, most, dense, open: leads === "open" };
    const compare = async (now: object) =>
      expect(
        await differenceFrom(page, drawnUnits(items, { ...base, ...now })),
      ).toBe("");
    await compare({});
    const at = count - 3;
    const { x, y } = await placeOf(page, at, count);
    await page.mouse.move(x, y);
    await compare({ at });
    await page.mouse.down();
    await page.mouse.up();
    await compare({ at, held: true });
    await page.getByRole("button", { name: "Stopped" }).click();
    await compare({ at, held: true, only: "stopped" });
    // The comparison sees one changed value.
    expect(
      await differenceFrom(page, drawnUnits(items, { ...base, at })),
    ).not.toBe("");
    await close(page);
  },
);

/** The links of an item to `count` other items, by their ids. */
const linksFrom = (items: typeof LIST, at: number, count: number) =>
  linksOf(items, at, count).map((i) => items[i]!.id);

test.each([
  { count: 1367, width: 390, most: 260, many: 1 },
  { count: 1367, width: 1360, most: 130, many: 12 },
  { count: 1367, width: 390, most: 130, dense: true, many: 40 },
])(
  "a thread is the markup of the kit: $many links, $width px, dense: $dense",
  async ({ count, width, most, dense, many }) => {
    const items = unitItems(count);
    const at = count - 30;
    const own = items[at]!.id;
    const props = { count, dense };
    const page = await pageWith({ ...props, links: [] }, { width });
    await page.evaluate(() =>
      document.querySelector<HTMLElement>("summary")!.click(),
    );
    const room = await page
      .locator(".chart")
      .evaluate((chart) => chart.clientWidth);
    const base = { width: room, most, dense, links: [] };
    const compare = async (now: object) =>
      expect(
        await differenceFrom(page, drawnUnits(items, { ...base, ...now })),
      ).toBe("");
    const give = (links: [string, string[]][]) =>
      page.evaluate((given) => live.units(given), { ...props, links });
    await compare({});
    const { x, y } = await placeOf(page, at, count);
    await page.mouse.move(x, y);
    await compare({ at });
    const links = linksOf(items, at, many);
    const names = linksFrom(items, at, many);
    // A name of no item, and the item itself, are no links.
    await give([[own, [...names, "JOB-0", own]]]);
    await compare({ at, links });
    await page.mouse.down();
    await page.mouse.up();
    await compare({ at, links, held: true });
    // The other items give the same links.
    await give(names.map((name) => [name, [own]]));
    await compare({ at, links, held: true });
    await close(page);
  },
);

/** The thread that the plot shows. */
const threadOf = (page: Page) =>
  page.evaluate(() => {
    const own = document.querySelector(".chart") as HTMLElement;
    const seen = (selector: string) =>
      [...own.querySelectorAll<HTMLElement>(selector)].filter(
        (each) => getComputedStyle(each.parentElement!).opacity !== "0",
      );
    const [, count] = own.querySelectorAll("[role=status]");
    return {
      lines: seen(".unit-line").length,
      faint: own.querySelector(".chart-marks")!.hasAttribute("data-thread"),
      row: seen(".unit-links button").map(({ textContent }) => textContent),
      said: count?.textContent ?? "",
      elements: own.querySelectorAll("*").length,
      high: own.offsetHeight,
      top: scrollY,
    };
  });
const NONE = { lines: 0, faint: false, row: [], said: "" };

test("links that come after the hold draw, and the page does not move", async () => {
  for (const width of [390, 1360]) {
    const { page, move, click } = await plotOf({ links: [] }, { width });
    const give = (links: [string, string[]][]) =>
      page.evaluate((given) => live.units(given), { count: COUNT, links });
    const rest = await threadOf(page);
    await move(700);
    expect(await page.evaluate(() => live.holds), "a peek").toEqual([]);
    await click(700);
    expect(await page.evaluate(() => live.holds)).toEqual([idOf(700)]);
    const { high, top } = rest;
    expect(await threadOf(page)).toMatchObject({ ...NONE, high, top });
    await give([[idOf(700), linksFrom(LIST, 700, 3)]]);
    const three = await threadOf(page);
    expect(three).toMatchObject({
      ...{ lines: 3, faint: true, said: "3 linked issues", high, top },
      // The order of the list, and not that of the app.
      row: linksOf(LIST, 700, 3)
        .sort((a, b) => a - b)
        .map(idOf),
    });
    expect((await readerOf(page)).said, "the item is said once").not.toContain(
      "linked",
    );
    await give([[idOf(700), linksFrom(LIST, 700, 40)]]);
    const forty = await threadOf(page);
    expect(forty).toMatchObject({
      ...{ lines: 12, faint: true, said: "40 linked issues", high, top },
    });
    expect(await page.locator(".unit-answer > .unit-mark").innerText()).toMatch(
      /12 of 40 linked$/,
    );
    // A list that comes late, for an item that the reader holds no more.
    await give([[idOf(900), linksFrom(LIST, 900, 3)]]);
    expect(await threadOf(page)).toMatchObject({ lines: 0, row: [], said: "" });
    await give([[idOf(700), linksFrom(LIST, 700, 40)]]);
    // Nine more lines and nine more buttons, and some for the states.
    expect(forty.elements - three.elements).toBeLessThan(24);

    await page.keyboard.press("Escape");
    expect(await threadOf(page)).toMatchObject({ ...NONE, high, top });
    expect(await page.evaluate(() => live.holds)).toEqual([
      idOf(700),
      undefined,
    ]);
    await close(page);
  }
});

test("a button of the row holds its item, and the grid stays quiet until its links come", async () => {
  const names = linksFrom(LIST, 700, 2);
  const [first] = linksOf(LIST, 700, 2);
  const links: [string, string[]][] = [[idOf(700), names]];
  const { page, click } = await plotOf({ links });
  await click(700);
  const button = page.getByRole("button", { name: new RegExp(names[0]!) });
  // The app takes the old links away and reads the new ones.
  await button.focus();
  await page.keyboard.press("Enter");
  expect(await readerOf(page)).toMatchObject({
    state: "hold",
    id: idOf(first!),
    focus: "plot",
  });
  const give = (links: [string, string[]][]) =>
    page.evaluate((given) => live.units(given), { count: COUNT, links });
  await give([]);
  expect(await threadOf(page)).toMatchObject({ ...NONE, faint: true });
  await give([[idOf(first!), []]]);
  expect(await threadOf(page)).toMatchObject(NONE);
  // A hold with no thread before it starts at full strength.
  await give([]);
  expect(await threadOf(page)).toMatchObject(NONE);
  await close(page);
});

test("the Tab key goes to each button of the row, and Escape goes back to the plot", async () => {
  const names = linksFrom(LIST, 700, 12);
  const { page, click } = await plotOf({ links: [[idOf(700), names]] });
  await click(700);
  await page.locator(".unit-answer a").focus();
  const row = await threadOf(page).then((thread) => thread.row);
  for (const name of row) {
    await page.keyboard.press("Tab");
    const { focus, isIn } = await page.evaluate(() => {
      const own = document.activeElement!.getBoundingClientRect();
      const view = document
        .querySelector(".unit-links")!
        .getBoundingClientRect();
      return {
        focus: document.activeElement!.getAttribute("aria-label"),
        isIn: own.left >= view.left - 1 && own.right <= view.right + 1,
      };
    });
    expect(focus).toMatch(new RegExp(`^${name}, [A-Z]`));
    expect(isIn, `${name} is in the row`).toBe(true);
  }
  await page.keyboard.press("Escape");
  expect(await readerOf(page)).toMatchObject({ state: "rest", focus: "plot" });
  await close(page);
});

test("a long row opens with the item itself in its middle", async () => {
  const { page, click } = await plotOf({
    links: [[idOf(700), linksFrom(LIST, 700, 12)]],
  });
  await click(700);
  const offOf = async () =>
    Math.abs(
      await page.evaluate(() => {
        const middle = (selector: string) => {
          const { left, width } = document
            .querySelector(selector)!
            .getBoundingClientRect();
          return left + width / 2;
        };
        return middle(".unit-links > span") - middle(".unit-links");
      }),
    );
  expect(await offOf()).toBeLessThan(2);

  // The reader goes to the start of the row. New data with the same links keeps
  // that place, and new links open the row again.
  const row = page.locator(".unit-links");
  await row.evaluate((own) => own.scrollTo({ left: 0, behavior: "instant" }));
  const give = (count: number) =>
    page.evaluate((given) => live.units(given), {
      count: COUNT,
      links: [[idOf(700), linksFrom(LIST, 700, count)]] as [string, string[]][],
    });
  await give(12);
  expect(await row.evaluate((own) => own.scrollLeft)).toBe(0);
  await give(11);
  expect(await offOf()).toBeLessThan(2);
  await close(page);
});

test("a line to a square out of view ends at the edge of the view", async () => {
  const count = 2500;
  const items = unitItems(count);
  const at = count - 40;
  const links: [string, string[]][] = [
    [items[at]!.id, [items[3]!.id, items[count - 200]!.id]],
  ];
  const page = await pageWith({ count, links });
  const { x, y } = await placeOf(page, at, count);
  await page.mouse.move(x, y);
  const { left } = await viewOf(page);
  await page.mouse.down();
  await page.mouse.up();
  expect(await readerOf(page)).toMatchObject({
    state: "hold",
    id: items[at]!.id,
  });
  expect((await viewOf(page)).left, "a hold does not scroll").toBe(left);
  expect(
    await page.evaluate(() => ({
      clipped: getComputedStyle(document.querySelector(".unit-view")!)
        .overflowX,
      side: document.documentElement.scrollWidth - innerWidth,
    })),
  ).toEqual({ clipped: "auto", side: 0 });
  // A press in the row does.
  await page
    .getByRole("button", { name: new RegExp(`^${items[3]!.id},`) })
    .click();
  expect(await viewOf(page)).toMatchObject({ left: 0, isIn: true });
  await close(page);
});

test("the lines of each hold draw once, and a release fades them", async () => {
  const links: [string, string[]][] = [[idOf(700), linksFrom(LIST, 700, 3)]];
  for (const [level, name, time] of [
    ["quiet", "unit-fade", 120],
    ["plotted", "unit-draw", 240],
  ] as const) {
    const { page, move, click } = await plotOf(
      { links, level },
      { motion: true },
    );
    // The first press ends the draw of the grid.
    await click(20);
    await click(20);
    await move(700);
    const movesOf = () =>
      page.evaluate(() =>
        [...document.querySelectorAll(".unit-line")]
          .flatMap((line) => line.getAnimations())
          .map((each) => [
            (each as CSSAnimation).animationName,
            each.effect!.getTiming().duration,
          ]),
      );
    expect(await movesOf(), "a peek").toEqual([]);
    // The page can move to the answer, so the square has its place in the grid.
    const square = await page.evaluate(() => {
      const svg = document.querySelector(".chart-svg")!.getBoundingClientRect();
      const ring = document.querySelector(".unit-now")!.getBoundingClientRect();
      return {
        x: ring.left + ring.width / 2 - svg.left,
        y: Math.max(0, ring.top + ring.height / 2 - svg.top),
      };
    });
    // A line that has ended has no animation, so a slow clock keeps them.
    const hold = () =>
      page.evaluate((from) => {
        const plot = document.querySelector(".chart-plot")!;
        const svg = plot.querySelector(".chart-svg")!.getBoundingClientRect();
        const at = {
          ...{ bubbles: true, isPrimary: true, pointerType: "mouse" },
          ...{ pointerId: 1, clientX: svg.left + from.x },
          clientY: svg.top + from.y,
        };
        return new Promise<unknown[]>((done) => {
          const eye = new MutationObserver(() => {
            const lines = [
              ...document.querySelectorAll(
                ".chart-lines[data-held]:not([data-off]) > *",
              ),
            ];
            if (!lines.length) return;
            eye.disconnect();
            done(
              lines
                .flatMap((line) => line.getAnimations())
                .map((each) => [
                  (each as CSSAnimation).animationName,
                  each.effect!.getTiming().duration,
                ]),
            );
          });
          eye.observe(plot, { childList: true, subtree: true });
          for (const type of ["pointerdown", "pointerup"])
            plot.dispatchEvent(new PointerEvent(type, at));
        });
      }, square);
    // The second hold of an item is a new one.
    for (const which of ["the first hold", "the second hold"]) {
      expect(await hold(), which).toEqual(
        Array.from({ length: 3 }, () => [name, time]),
      );
      await page.keyboard.press("Escape");
      await expect.poll(() => threadOf(page)).toMatchObject(NONE);
    }
    await close(page);
  }
});

test("the script takes over the table and the list of the server", async () => {
  const page = await openPage(
    pageOf(LIVE.css + APP, renderToString(<Units count={60} />), LIVE.js),
  );
  const faults: string[] = [];
  page.on("console", (line) => {
    if (line.type() === "error") faults.push(line.text());
  });
  page.on("pageerror", (error) => faults.push(error.message));
  expect(await page.locator(".chart").count()).toBe(0);
  await page.evaluate(() => {
    (globalThis as { line?: unknown }).line = document.querySelector("li");
    live.hydrateUnits({ count: 60 });
  });
  await page.locator(".chart-svg").waitFor();
  expect(
    await page.evaluate(() => [
      document.querySelectorAll("table").length,
      document.querySelectorAll("li").length,
      (globalThis as { line?: unknown }).line === document.querySelector("li"),
    ]),
  ).toEqual([1, 60, true]);
  expect(faults).toEqual([]);
  await close(page);
});

test("the list waits for its reader, and the plot has no element for a square", async () => {
  const page = await pageWith({ count: 5000 });
  const countOf = () =>
    page.evaluate(() => document.querySelectorAll("main *").length);
  const few = await countOf();
  await page.evaluate(() => live.units({ count: 20000 }));
  expect(await countOf()).toBe(few);
  expect(few).toBeLessThan(100);
  expect(await page.locator("li").count()).toBe(0);
  await page.evaluate(() => live.units({ count: 60 }));
  await page.locator("summary").click();
  expect(await page.locator("li").count()).toBe(60);
  await close(page);
});

test("a mouse peeks, a click holds, and then the mouse goes to the link", async () => {
  const { page, move, click } = await plotOf({ opens: true });
  expect(await readerOf(page)).toMatchObject({
    state: "rest",
    id: "",
    said: "",
  });
  await move(700);
  // A peek says nothing aloud, because a mouse goes over many squares.
  expect(await readerOf(page)).toMatchObject({
    state: "peek",
    id: idOf(700),
    said: "",
  });
  await move(703);
  expect(await readerOf(page)).toMatchObject({ state: "peek", id: idOf(703) });
  await click(703);
  const held = await readerOf(page);
  expect(held).toMatchObject({ state: "hold", id: idOf(703) });
  for (const word of [idOf(703), LIST[703]!.title, ...LIST[703]!.facts])
    expect(held.said).toContain(word);
  // On the way to the link the mouse goes over other squares.
  for (const i of [704, 800, 900, 640]) {
    await move(i);
    expect(await readerOf(page)).toEqual(held);
  }
  await page.locator(".unit-answer a").hover();
  expect(await readerOf(page)).toEqual(held);
  await page.locator(".unit-answer a").click();
  expect(await page.evaluate(() => live.opened)).toEqual([
    [idOf(703), `Open ${idOf(703)}`],
  ]);
  expect(await readerOf(page)).toMatchObject({ state: "hold", id: idOf(703) });
  await close(page);
});

test("a peek ends when the mouse leaves the plot, and a hold stays", async () => {
  const { page, move, click } = await plotOf();
  await move(700);
  await page.mouse.move(5, 5);
  expect((await readerOf(page)).state).toBe("rest");
  await click(700);
  await page.mouse.move(5, 5);
  expect((await readerOf(page)).state).toBe("hold");
  await click(90);
  expect(await readerOf(page)).toMatchObject({ state: "hold", id: idOf(90) });
  await close(page);
});

test("four things release a hold", async () => {
  const { page, click } = await plotOf();
  const rest = { state: "rest", id: "", said: "" };
  await click(700);
  await click(700);
  expect(await readerOf(page), "the same square").toMatchObject(rest);

  // The link leaves the page with the answer, so the focus goes to the plot.
  await click(700);
  await page.locator(".unit-answer a").focus();
  await page.keyboard.press("Escape");
  expect(await readerOf(page), "Escape").toMatchObject({
    ...rest,
    focus: "plot",
  });

  await click(700);
  await page.locator(".source").click();
  expect(await readerOf(page), "a press outside").toMatchObject(rest);

  await click(700);
  await page.getByRole("button", { name: "Clear the selection" }).click();
  expect(await readerOf(page), "the cross").toMatchObject({
    ...rest,
    focus: "plot",
  });

  // Escape on another part of the page does not take its focus.
  await click(700);
  await page.locator("summary").focus();
  await page.keyboard.press("Escape");
  expect(await readerOf(page)).toMatchObject({ ...rest, focus: "SUMMARY" });

  // The key and the answer are parts of the plot.
  await click(700);
  await page.getByRole("button", { name: "Shipped" }).click();
  await page.locator(".unit-title").click();
  expect((await readerOf(page)).state).toBe("hold");
  await close(page);
});

test("a dialog over the page releases nothing", async () => {
  const { page, click } = await plotOf();
  await click(700);
  await page.evaluate(() => {
    const dialog = document.createElement("dialog");
    dialog.innerHTML = "<p>Text</p>";
    document.body.append(dialog);
    dialog.showModal();
  });
  await page.locator("dialog p").click();
  expect((await readerOf(page)).state).toBe("hold");
  await page.keyboard.press("Escape");
  expect(await page.locator("dialog[open]").count()).toBe(0);
  expect((await readerOf(page)).state).toBe("hold");
  await page.keyboard.press("Escape");
  expect((await readerOf(page)).state).toBe("rest");
  await close(page);
});

test("a press on the key fades the other states", async () => {
  const { page } = await plotOf();
  const faded = () =>
    page.evaluate(() =>
      [
        ...document.querySelectorAll<HTMLElement>(".chart-marks [data-off]"),
      ].map(({ dataset }) => dataset.state),
    );
  const stopped = page.getByRole("button", { name: "Stopped" });
  await stopped.click();
  expect(await faded()).toEqual(["running", "review", "shipped"]);
  await page.getByRole("button", { name: "Shipped" }).click();
  expect(await faded()).toEqual(["running", "review", "stopped"]);
  await page.getByRole("button", { name: "Shipped" }).click();
  expect(await faded()).toEqual([]);
  expect((await readerOf(page)).state).toBe("rest");
  await close(page);
});

test("a finger taps, slides, and scrolls the page", async () => {
  const { page, at } = await plotOf();
  const none = { state: "rest", id: "" };
  await finger(page, await at(700), null);
  expect(await readerOf(page)).toMatchObject({ state: "hold", id: idOf(700) });
  await finger(page, await at(700), null);
  expect(await readerOf(page)).toMatchObject(none);

  // A sideways drag peeks, and its lift holds.
  const [from, to] = [await at(300), await at(900)];
  const step = { x: (from.x + to.x) / 2, y: from.y };
  await finger(page, from, step, { ...to, y: from.y });
  expect((await readerOf(page)).state).toBe("peek");
  await close(page);

  const other = await plotOf();
  await finger(other.page, from, step, to, null);
  expect(await readerOf(other.page)).toMatchObject({
    state: "hold",
    id: idOf(900),
  });
  await other.page.keyboard.press("Escape");
  // A drag down is the scroll of the page, with no answer.
  const low = await other.at(700);
  const places = [0, 40, 80, 120, 160].map((by) => ({ ...low, y: low.y - by }));
  await finger(other.page, ...places, null);
  await expect
    .poll(() => other.page.evaluate(() => scrollY))
    .toBeGreaterThan(60);
  expect(await readerOf(other.page)).toMatchObject(none);
  await close(other.page);
});

/** The view of a grid that scrolls, and whether the ring is whole in it. */
const viewOf = (page: Page) =>
  page.evaluate(() => {
    const view = document.querySelector(".unit-view") as HTMLElement;
    const box = view.getBoundingClientRect();
    const ring = view.querySelector(".unit-now")?.getBoundingClientRect();
    const [older, newer] =
      document.querySelectorAll<HTMLButtonElement>(".unit-row button");
    return {
      left: view.scrollLeft,
      toEnd: view.scrollWidth - view.clientWidth - view.scrollLeft,
      names: [...document.querySelectorAll(".unit-row span")].map(
        ({ textContent }) => textContent,
      ),
      off: [older!.disabled, newer!.disabled],
      // The box of a path is its line without the width.
      isIn: !!ring && ring.left - 1 >= box.left && ring.right + 1 <= box.right,
    };
  });

test("the keys go to each square, and the grid follows", async () => {
  const count = 2500;
  const items = unitItems(count);
  const page = await pageWith({ count });
  const { rows } = unitGrid(count, 350, 260);
  await page.locator(".chart-plot").focus();
  let i = 0;
  const press = async (key: string, to: number) => {
    await page.keyboard.press(key);
    i = to;
    expect(await readerOf(page), `${key} to ${to}`).toMatchObject({
      state: "hold",
      id: items[i]!.id,
      focus: "plot",
    });
    expect((await viewOf(page)).isIn, `${key} to ${to}`).toBe(true);
  };
  await press("End", count - 1);
  await press("ArrowUp", count - 2);
  await press("ArrowDown", count - 1);
  expect((await viewOf(page)).toEnd).toBe(0);
  for (let turn = 0; turn < 60; turn += 1) await press("ArrowLeft", i - rows);
  expect((await viewOf(page)).toEnd).toBeGreaterThan(0);
  await press("Home", 0);
  expect((await viewOf(page)).left).toBe(0);
  await press("ArrowLeft", 0);
  for (let turn = 0; turn < 55; turn += 1) await press("ArrowRight", i + rows);
  // The first item of the last column: the key stops at the newest item.
  await press("End", count - 1);
  await press("ArrowRight", count - 1);
  await page.keyboard.press("Escape");
  expect(await readerOf(page)).toMatchObject({ state: "rest", focus: "plot" });
  await close(page);
});

test("a grid that scrolls opens at its newest end, and two buttons move it", async () => {
  const count = 20000;
  const items = unitItems(count);
  const page = await pageWith({ count });
  const { rows } = unitGrid(count, 350, 260);
  const columns = Math.ceil(count / rows);
  const start = await viewOf(page);
  const view = Math.floor(346 / 7);
  expect(start).toMatchObject({
    toEnd: 0,
    off: [false, true],
    names: [items[(columns - view) * rows]!.id, items.at(-1)!.id],
  });
  const older = page.getByRole("button", { name: "Older" });
  await older.click();
  // The last column that was in view stays in view.
  await expect
    .poll(async () => (await viewOf(page)).names[1])
    .toBe(items[(columns - view + 1) * rows - 1]!.id);
  expect((await viewOf(page)).off).toEqual([false, false]);
  await page.getByRole("button", { name: "Newer" }).click();
  await expect.poll(() => viewOf(page)).toEqual(start);

  await page.locator(".unit-view").evaluate((own) => {
    own.scrollLeft = 0;
  });
  await expect
    .poll(async () => (await viewOf(page)).off)
    .toEqual([true, false]);
  expect((await viewOf(page)).names[0]).toBe(items[0]!.id);

  await page.locator(".unit-view").evaluate((own) => {
    own.scrollLeft = own.scrollWidth;
  });
  await expect.poll(() => viewOf(page)).toEqual(start);
  await page.setViewportSize({ width: 340, height: 700 });
  const narrow = Math.floor((340 - 40 - 4) / 7);
  await expect
    .poll(() => viewOf(page))
    .toMatchObject({
      toEnd: 0,
      off: [false, true],
      names: [items[(columns - narrow) * rows]!.id, start.names[1]],
    });
  // The scroll event can come after the change of the width and before the new
  // grid.
  await page.evaluate(() => {
    document.body.style.width = "260px";
    document.querySelector(".unit-view")!.dispatchEvent(new Event("scroll"));
  });
  const least = Math.floor((260 - 40 - 4) / 7);
  await expect
    .poll(() => viewOf(page))
    .toMatchObject({
      toEnd: 0,
      off: [false, true],
      names: [items[(columns - least) * rows]!.id, start.names[1]],
    });
  await close(page);
});

test("a click just after a scroll of the grid holds", async () => {
  const count = 2500;
  const page = await pageWith({ count });
  const { x, y } = await placeOf(page, count - 40, count);
  // The grid scrolls to its newest end when it opens, and a slow page gives the
  // event of that scroll late.
  await page.evaluate(
    (at) =>
      new Promise<void>((done) => {
        const view = document.querySelector(".unit-view")!;
        const mouse = { bubbles: true, isPrimary: true, pointerType: "mouse" };
        const press = () => {
          for (const type of ["pointerdown", "pointerup"])
            view.dispatchEvent(
              new PointerEvent(type, { ...mouse, pointerId: 1, ...at }),
            );
          done();
        };
        view.addEventListener("scroll", press, { once: true });
        view.scrollBy({ left: -1, behavior: "instant" });
      }),
    { clientX: x, clientY: y },
  );
  expect(await readerOf(page)).toMatchObject({
    state: "hold",
    id: unitItems(count)[count - 40]!.id,
  });
  await close(page);
});

test("a finger scrolls the grid, and a tap or a pen that stops it answers nothing", async () => {
  const count = 2500;
  const page = await pageWith({ count });
  const start = await placeOf(page, count - 1300, count);
  const places = [0, 30, 60, 90, 120].map((by) => ({
    ...start,
    x: start.x + by,
  }));
  await finger(page, ...places, null);
  await expect.poll(async () => (await viewOf(page)).toEnd).toBeGreaterThan(60);
  expect((await readerOf(page)).state).toBe("rest");

  const tapAfter = (wait: number, type = "touch") =>
    page.evaluate(
      async ([time, pointerType]) => {
        const view = document.querySelector(".unit-view") as HTMLElement;
        const { left, top } = view.getBoundingClientRect();
        const at = {
          bubbles: true,
          isPrimary: true,
          pointerType,
          pointerId: 9,
          clientX: left + 100,
          clientY: top + 100,
        };
        const isOver = new Promise<void>((done, fail) => {
          view.addEventListener("scroll", () => done(), { once: true });
          setTimeout(() => fail(new Error("the grid did not scroll")), 5000);
        });
        // At the oldest end a step back changes nothing, and no event comes.
        const by = view.scrollLeft < 7 ? 7 : -7;
        view.scrollTo({ left: view.scrollLeft + by, behavior: "instant" });
        await isOver;
        if (time) await new Promise((done) => setTimeout(done, time));
        for (const type of ["pointerdown", "pointerup"])
          view.dispatchEvent(new PointerEvent(type, at));
      },
      [wait, type] as const,
    );
  await tapAfter(0);
  expect((await readerOf(page)).state).toBe("rest");
  await tapAfter(0, "pen");
  expect((await readerOf(page)).state).toBe("rest");
  await tapAfter(200);
  await expect.poll(async () => (await readerOf(page)).state).toBe("hold");
  await close(page);
});

/** Puts the end of the grid at the end of the window, so the answer is under
 * it. */
const hideAnswer = (page: Page) =>
  page.evaluate(async () => {
    const { top } = document
      .querySelector(".unit-answer")!
      .getBoundingClientRect();
    scrollBy({ top: top - innerHeight + 4, behavior: "instant" });
    // The event of this scroll comes with the next frame.
    await new Promise(requestAnimationFrame);
    await new Promise(requestAnimationFrame);
    const places = ((globalThis as { places?: number[] }).places = [scrollY]);
    addEventListener("scroll", () => places.push(scrollY));
  });
/** How far the answer stands under the window, and the places of the page. */
const sightOf = (page: Page) =>
  page.evaluate(() => {
    const { bottom } = document
      .querySelector(".unit-answer")!
      .getBoundingClientRect();
    const { places } = globalThis as unknown as { places: number[] };
    return { under: Math.max(0, bottom - innerHeight), steps: places.length };
  });

test("the answer of a hold comes into the window", async () => {
  // With less motion it comes at once.
  const { page, at, move } = await plotOf({ below: true });
  await hideAnswer(page);
  await move(700);
  expect((await sightOf(page)).under, "a peek moves nothing").toBeGreaterThan(
    0,
  );
  await page.mouse.down();
  await page.mouse.up();
  await expect.poll(() => sightOf(page)).toEqual({ under: 0, steps: 2 });
  const top = await page.evaluate(() => scrollY);
  await finger(page, await at(300), null);
  await page.waitForTimeout(600);
  expect(await page.evaluate(() => scrollY), "it is in the window").toBe(top);
  await close(page);

  const moving = await plotOf(
    { below: true, level: "quiet" },
    { motion: true },
  );
  await hideAnswer(moving.page);
  await finger(moving.page, await moving.at(700), null);
  await expect.poll(async () => (await sightOf(moving.page)).under).toBe(0);
  expect((await sightOf(moving.page)).steps).toBeGreaterThan(3);

  // A finger that lands stops the move.
  await hideAnswer(moving.page);
  await moving.page.evaluate(() => {
    const ways = ((globalThis as { ways?: unknown[] }).ways = [] as unknown[]);
    globalThis.scrollBy = (options?: unknown) =>
      void ways.push((options as ScrollToOptions).behavior);
  });
  const ways = () =>
    moving.page.evaluate(() => (globalThis as { ways?: unknown[] }).ways);
  await finger(moving.page, await moving.at(300), null);
  await expect.poll(async () => (await ways())?.at(-1)).toBe("smooth");
  await finger(moving.page, { x: 40, y: 40 });
  expect((await ways())?.at(-1)).toBe("instant");
  await close(moving.page);
});

test.each(["mouse", "touch"])(
  "the move to the answer goes on after a press on the key: %s",
  async (pointerType) => {
    const { page, at } = await plotOf(
      { below: true, level: "quiet" },
      { motion: true },
    );
    await hideAnswer(page);
    // The press comes at the first step of the move.
    await page.evaluate((type) => {
      const press = () => {
        const button = document.querySelector<HTMLElement>(".unit-key button")!;
        const own = { bubbles: true, isPrimary: true, pointerId: 5 };
        for (const name of ["pointerdown", "pointerup"])
          button.dispatchEvent(
            new PointerEvent(name, { ...own, pointerType: type }),
          );
        button.click();
      };
      addEventListener("scroll", press, { once: true });
    }, pointerType);
    const { x, y } = await at(700);
    await page.mouse.click(x, y);
    await expect
      .poll(() => page.locator(".unit-key [aria-pressed=true]").count())
      .toBe(1);
    await expect.poll(async () => (await sightOf(page)).under).toBe(0);
    expect(await readerOf(page)).toMatchObject({
      state: "hold",
      id: idOf(700),
    });
    await close(page);
  },
);

test("the link opens in the page, and a modifier key goes to the address", async () => {
  const { page, click } = await plotOf({ opens: true });
  await click(700);
  const link = page.locator(".unit-answer a");
  const count = () => page.evaluate(() => live.opened.length);
  const hash = () => page.evaluate(() => location.hash);
  expect(await link.getAttribute("aria-haspopup")).toBe("dialog");
  await link.click();
  await link.press("Enter");
  await link.press(" ");
  await page.locator(".chart-plot").focus();
  // Enter in the plot is the whole press. A keypress after it would press the
  // control that has the focus when the item is open.
  await page.evaluate(() =>
    addEventListener("keypress", () =>
      document.body.setAttribute("data-typed", ""),
    ),
  );
  await page.keyboard.press("Enter");
  expect(await count()).toBe(4);
  expect(
    await page.evaluate(() => document.body.hasAttribute("data-typed")),
  ).toBe(false);
  expect(await hash()).toBe("");
  for (const press of [
    { modifiers: ["Control" as const] },
    { button: "middle" as const },
  ]) {
    const opens = page.context().waitForEvent("page");
    await link.click(press);
    const other = await opens;
    await other.waitForURL(`**/#${idOf(700)}`);
    await other.close();
  }
  expect(await count()).toBe(4);
  expect(await hash()).toBe("");
  await close(page);

  // With no caller it is a plain link.
  const plain = await plotOf();
  await plain.click(700);
  const own = plain.page.locator(".unit-answer a");
  expect(await own.getAttribute("aria-haspopup")).toBeNull();
  await own.click();
  expect(await plain.page.evaluate(() => location.hash)).toBe(`#${idOf(700)}`);
  await close(plain.page);
});

test("the grid draws once from the oldest square, and a press ends it", async () => {
  const plotted = { level: "plotted" as const, below: true };
  const { page, at } = await plotOf(plotted, { motion: true });
  const strokes = () =>
    page.evaluate(() =>
      [...document.querySelector(".figure")!.querySelectorAll("*")]
        .flatMap((each) => each.getAnimations())
        .filter((each) => !(each instanceof CSSTransition))
        .map((each) => {
          const effect = each.effect as KeyframeEffect;
          return [
            effect.target?.getAttribute("class"),
            effect.getTiming().duration,
            each.playState,
          ];
        }),
    );
  expect(await strokes()).toEqual([["chart-marks", 700, "paused"]]);
  await page.evaluate(() => {
    document.querySelector(".figure")!.scrollIntoView({ block: "center" });
    // A slow draw gives the test the time for its press.
    for (const each of document.getAnimations()) each.playbackRate = 0.05;
  });
  await expect.poll(strokes).toEqual([["chart-marks", 700, "running"]]);
  const { x, y } = await at(700);
  await page.mouse.move(x, y);
  expect((await readerOf(page)).state, "the mouse waits").toBe("rest");
  await page.mouse.down();
  await page.mouse.up();
  expect(await strokes()).toEqual([]);
  expect(await readerOf(page)).toMatchObject({ state: "hold", id: idOf(700) });
  await page.evaluate(
    (given) => live.units({ ...given, count: 1400 }),
    plotted,
  );
  expect(await strokes(), "it draws once").toEqual([]);
  await close(page);

  for (const [level, motion] of [
    ["quiet", true],
    ["plotted", false],
  ] as const) {
    const still = await pageWith({ count: COUNT, level }, { motion });
    expect(
      await still.evaluate(() =>
        document
          .querySelector(".chart-marks")!
          .getAnimations()
          .map(({ playState }) => playState),
      ),
      `${level}, motion ${motion}`,
    ).toEqual([]);
    await close(still);
  }
});

test.each([390, 1360])(
  "the page keeps its height with each answer, %i px",
  async (width) => {
    const other = {
      700: { title: "One" },
      701: { title: "A long title that goes on ".repeat(12), facts: [] },
    };
    const { page, move, click } = await plotOf({ other }, { width });
    const high = () =>
      page.evaluate(() => [
        document.querySelector(".figure")!.getBoundingClientRect().height,
        document.querySelector(".unit-answer")!.getBoundingClientRect().height,
      ]);
    const rest = await high();
    for (const i of [700, 701, 20]) {
      await move(i);
      expect(await high(), `a peek at ${i}`).toEqual(rest);
    }
    await click(701);
    expect(await high(), "a hold").toEqual(rest);
    await close(page);
  },
);

test("an item that leaves the list takes its answer away", async () => {
  const { page, click } = await plotOf();
  await click(700);
  await page.evaluate(() => live.units({ count: 1300 }));
  expect(await readerOf(page)).toMatchObject({ state: "hold", id: idOf(700) });
  await page.evaluate(() => live.units({ count: 300 }));
  expect(await readerOf(page)).toMatchObject({ state: "rest", id: "" });
  await close(page);
});

test("20,000 items are quick", async () => {
  const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js));
  const times = await page.evaluate(async () => {
    const afterPaint = () =>
      new Promise<number>((done) =>
        requestAnimationFrame(() => {
          const { port1, port2 } = new MessageChannel();
          port1.onmessage = () => done(performance.now());
          port2.postMessage(0);
        }),
      );
    live.makeList(20000);
    await afterPaint();
    const start = performance.now();
    live.units({ count: 20000 });
    const built = performance.now() - start;
    const paint = (await afterPaint()) - start;

    // 60 peeks, each with its paint.
    const view = document.querySelector(".unit-view") as HTMLElement;
    const { left, top } = view.getBoundingClientRect();
    const work: number[] = [];
    const seen = new Set<string | null>();
    const first = await afterPaint();
    for (let i = 0; i < 60; i += 1) {
      const from = performance.now();
      const isOver = new Promise((done) => {
        const eye = new MutationObserver(() => {
          eye.disconnect();
          done(0);
        });
        eye.observe(document.body, {
          childList: true,
          subtree: true,
          characterData: true,
          attributes: true,
        });
      });
      view.dispatchEvent(
        new PointerEvent("pointermove", {
          bubbles: true,
          pointerType: "mouse",
          clientX: left + 20 + i * 5,
          clientY: top + 20 + ((i * 7) % 200),
        }),
      );
      await isOver;
      view.getBoundingClientRect();
      work.push(performance.now() - from);
      seen.add(document.querySelector(".unit-answer code")!.textContent);
      await afterPaint();
    }
    const painted = (performance.now() - first) / 60;
    work.sort((a, b) => a - b);
    return {
      built,
      paint,
      peek: work[30]!,
      slowest: work[59]!,
      painted,
      seen: seen.size,
    };
  });
  console.log(
    `20,000 items: ${Object.entries(times)
      .map(([name, time]) => `${name} ${time.toFixed(1)}`)
      .join(", ")} (ms)`,
  );
  expect(times.seen).toBe(60);
  // A busy executor is slow, so these limits only catch a list that React
  // builds, or a drawing that it makes again for each peek.
  expect(times.paint).toBeLessThan(1500);
  expect(times.peek).toBeLessThan(50);
  await close(page);
});

for (const [width, theme] of [
  [390, "light"],
  [1360, "dark"],
] as [number, Theme][])
  test(`pictures of the plot, ${width} px, ${theme}`, async () => {
    for (const [name, props] of Object.entries<Props>({
      whole: { count: COUNT },
      open: { count: COUNT, leads: "open" },
      scrolls: { count: 20000 },
      "open-scrolls": { count: 20000, leads: "open", dense: true },
      thread: {
        count: COUNT,
        links: [[idOf(COUNT - 200), linksFrom(LIST, COUNT - 200, 5)]],
      },
      forty: {
        count: COUNT,
        links: [[idOf(COUNT - 200), linksFrom(LIST, COUNT - 200, 40)]],
      },
    })) {
      const page = await pageWith(props, { width, theme });
      const { y: top, height } = (await page
        .locator(".section")
        .first()
        .boundingBox())!;
      const clip = { x: 0, y: top - 8, width, height: height + 24 };
      // The window has room for the picture. For a picture of the full page the
      // browser changes the size of the window, and then the mouse leaves the
      // grid, and a press can land beside it.
      await page.setViewportSize({
        width,
        height: Math.ceil(top + height) + 16,
      });
      const shot = async (state: string) =>
        keep(
          `units-${name}-${state}-${width}-${theme}`,
          await page.screenshot({ clip }),
        );
      await shot("rest");
      const { x, y } = await placeOf(page, props.count - 200, props.count);
      await page.mouse.move(x, y);
      await shot("peek");
      await page.mouse.down();
      await page.mouse.up();
      expect((await readerOf(page)).state).toBe("hold");
      await shot("hold");
      await close(page);
    }
  });
