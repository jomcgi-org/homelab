// Lists of things that are no work, and their sheet: the pictures beside those
// of the kit, and what the columns, the folds and the marks do.
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { bareSheet, listMarkup } from "../../kit/test/row-forms.mjs";
import { sheet } from "../../kit/test/sheet-page.mjs";
import {
  APP,
  keep,
  KIT,
  LIVE,
  openPage,
  pageOf,
  type Theme,
} from "./browser.ts";
import type { Live } from "./live.tsx";
import { LIST_NAMES, ReactList, ReactSheet } from "./parts.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;
type Name = (typeof LIST_NAMES)[number];

/** A page of the server with the style of the package, and no script. */
const served = (body: React.ReactNode) =>
  pageOf(
    LIVE.css + APP,
    renderToStaticMarkup(<div className="page">{body}</div>),
  );
const plain = (body: string) =>
  pageOf(KIT.css, `<div class="page">${body}</div>`);
const openLive = (options: object) =>
  openPage(pageOf(LIVE.css + APP, "", LIVE.js), options);

for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[]) {
    const pictures = async (
      name: string,
      [kit, react]: [string, string],
      act = async (_: Page) => {},
    ) => {
      const shots = [];
      for (const html of [kit, react]) {
        const page = await openPage(html, { width, theme });
        await act(page);
        shots.push(await page.screenshot({ fullPage: true }));
        await page.context().close();
      }
      const file = `${width}-${theme}-${name.replaceAll(/\W+/g, "-")}`;
      keep(`rows-kit-${file}`, shots[0]!);
      keep(`rows-react-${file}`, shots[1]!);
      return shots[0]!.equals(shots[1]!);
    };

    test(`each list has the picture of the kit, ${width} px, ${theme}`, async () => {
      for (const name of LIST_NAMES) {
        const kit = plain(listMarkup(name));
        const react = served(<ReactList name={name} />);
        expect(await pictures(name, [kit, react]), name).toBe(true);
        // The comparison sees one changed value.
        const other = react.replace('class="row-title"', "$& hidden");
        expect(await pictures("changed", [kit, other]), name).toBe(false);
      }
    });

    test(`a sheet with no state and no key has the picture of the kit, ${width} px, ${theme}`, async () => {
      const react = <ReactSheet state={undefined} id={undefined} />;
      const open = (page: Page) =>
        page
          .locator(".sheet")
          .evaluate((dialog: HTMLDialogElement) => dialog.showModal());
      // The package has no `dl.spec`, so an app gives it a look.
      const pair = [plain(bareSheet()), served(react)].map((html) =>
        html.replace(/<dl class="spec">.*?<\/dl>/, ""),
      ) as [string, string];
      expect(await pictures("sheet", pair, open)).toBe(true);
    });
  }

/** The rules of the Astryx reset that can reach an element of a row. A site loads
 * them before the package, in a layer of their own. */
const RESET = `@layer reset, astryx-base, astryx-theme;
  @layer reset {
    :where(*), :where(*)::before, :where(*)::after {
      box-sizing: border-box;
      border-width: 0;
      border-style: solid;
      border-color: currentColor;
    }
    :where(html) { line-height: 1.5; tab-size: 4; }
    :where(p, dl, dd) { margin: 0; }
    :where(a) { color: inherit; text-decoration: inherit; }
    :where(ol, ul, menu) { list-style: none; margin: 0; padding: 0; }
    :where(img, svg) { display: block; vertical-align: middle; }
    :where(summary) { display: list-item; }
    :where([hidden]:not([hidden="until-found" i])) { display: none; }
  }`;

test("each list has the same picture under the reset of a site", async () => {
  const isSame = async (body: React.ReactNode, width: number) => {
    const html = served(body);
    const shots = [];
    for (const each of [html, html.replace("<style>", `$&${RESET}`)]) {
      const page = await openPage(each, { width });
      shots.push(await page.screenshot({ fullPage: true }));
      await page.context().close();
    }
    return shots[0]!.equals(shots[1]!);
  };
  for (const width of [390, 1360]) {
    for (const name of LIST_NAMES)
      expect(
        await isSame(<ReactList name={name} />, width),
        `${name}, ${width} px`,
      ).toBe(true);
    // The reset is there: a drawing in plain text gets a line of its own.
    const drawing = <svg width={14} height={14} />;
    expect(await isSame(<p>One {drawing} two</p>, width)).toBe(false);
  }
});

test("the title of a sheet stands at one place, with a state and without", async () => {
  for (const width of [390, 1360]) {
    const places = [];
    for (const html of [sheet(), bareSheet()]) {
      const page = await openPage(plain(html), { width });
      places.push(
        await page.locator(".sheet").evaluate((dialog: HTMLDialogElement) => {
          dialog.showModal();
          return [".sheet-title", ".sheet-back", ".sheet-next"].map(
            (part) => dialog.querySelector(part)!.getBoundingClientRect().x,
          );
        }),
        await page.locator(".sheet-title").boundingBox(),
      );
      await page.context().close();
    }
    expect(places.slice(2)).toEqual(places.slice(0, 2));
  }
});

/** Where the parts of each row stand, from the corner of the row. */
const placesIn = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll(".row")].map((row) => {
      const from = row.getBoundingClientRect();
      const placeOf = (part: string) => {
        const element = row.querySelector(part);
        if (!element) return undefined;
        const { x, y, width } = element.getBoundingClientRect();
        return { x: x - from.x, y: y - from.y, width };
      };
      return {
        title: placeOf(".row-title")!,
        tag: placeOf(".row-tag"),
        bar: placeOf(".row-bar"),
        height: from.height,
      };
    }),
  );

test("a list has a column for the parts of its rows, and no other one", async () => {
  const open = async (name: Name, width: number) => {
    const page = await openPage(served(<ReactList name={name} />), { width });
    const places = await placesIn(page);
    await page.context().close();
    return places;
  };
  const titles = async (name: Name, width: number) => [
    ...new Set((await open(name, width)).map(({ title }) => title.x)),
  ];
  for (const width of [390, 1360]) {
    expect(await titles("no state and no key", width)).toEqual([0]);
    expect(await titles("a ranked list", width)).toEqual([0]);
  }
  // With some states and some keys, the titles start on one line.
  expect(await titles("a state in some rows", 390)).toEqual([0]);
  expect(await titles("a state in some rows", 1360)).toEqual([240]);
  expect(await titles("a date as the tag", 1360)).toEqual([160]);

  // On a phone a row with no state has no line for it: only its padding.
  const [first] = await open("no state and no key", 390);
  expect(first!.title.y).toBeLessThanOrEqual(12);
  const mixed = await open("a state in some rows", 390);
  expect(mixed[1]!.title.y).toBeLessThanOrEqual(12);
  expect(mixed[0]!.title.y).toBeGreaterThan(24);

  // A long tag takes a second line, and it never gets wider than 9rem.
  for (const { tag } of await open("a tag of the page", 390))
    expect(tag!.width).toBeLessThanOrEqual(144);

  // Each bar of a list starts at one zero line and has one length to fill.
  for (const width of [390, 1360]) {
    const bars = (await open("a ranked list", width)).map(({ bar }) => bar!);
    expect(new Set(bars.map(({ x, width }) => `${x} ${width}`)).size).toBe(1);
    expect(bars[0]!.width).toBeGreaterThan(150);
  }
});

test("the row of the claim has the focal hue, and with none each bar has it", async () => {
  const hues = async (name: Name) => {
    const page = await openPage(served(<ReactList name={name} />));
    const found = await page.evaluate(() => {
      const probe = document.createElement("i");
      document.body.append(probe);
      const roles = ["--focal", "--context"].map((role) => {
        probe.style.color = `var(${role})`;
        return [getComputedStyle(probe).color, role];
      });
      return [...document.querySelectorAll(".row-bar > .bar")].map(
        (bar) => Object.fromEntries(roles)[getComputedStyle(bar).fill],
      );
    });
    await page.context().close();
    return found;
  };
  const [focal, context] = ["--focal", "--context"];
  expect(await hues("a ranked list")).toEqual([
    context,
    focal,
    context,
    context,
  ]);
  expect(await hues("a ranked list with no focal row")).toEqual([focal, focal]);
});

test("the mark of a row says what a press does", async () => {
  const marks = async (name: Name) => {
    const page = await openPage(served(<ReactList name={name} />));
    const found = await page.evaluate(() =>
      [...document.querySelectorAll(".row")].map((row) => {
        const mark = row.querySelector(".chev");
        return mark && getComputedStyle(mark).rotate;
      }),
    );
    await page.context().close();
    return found;
  };
  // Down, up for the row that is open, right, and none.
  expect(await marks("folds, one open")).toEqual(["none", "180deg", "none"]);
  expect(new Set(await marks("no state and no key"))).toEqual(
    new Set(["-90deg"]),
  );
  expect(await marks("a ranked list with no focal row")).toEqual([null, null]);
});

test("with no script a fold opens, and another one stays open", async () => {
  const page = await openPage(served(<ReactList name="folds, one open" />), {
    script: false,
  });
  const bodies = page.locator(".row-body:visible > p");
  expect(await bodies.count()).toBe(1);
  await page.getByText("Old hub").click();
  expect(await bodies.allTextContents()).toEqual([
    "It ran in one room.",
    "It wrote a plan for each day, and nobody read it.",
  ]);
  await page.locator("summary").nth(2).press("Enter");
  expect(await bodies.count()).toBe(3);
  await page.context().close();
});

test("a fold that opened before the script stays open after it", async () => {
  const markup = renderToStaticMarkup(<ReactList name="folds, one open" />);
  const page = await openPage(pageOf(LIVE.css + APP, markup, LIVE.js));
  await page.getByText("Old hub").click();
  await page.evaluate(() => live.hydrateList("folds, one open"));
  await page.waitForTimeout(50);
  expect(await page.locator(".row-body:visible").count()).toBe(2);
  await page.getByText("First planner").click();
  expect(await page.locator(".row-body:visible").count()).toBe(1);
  await page.context().close();
});

test("the copy of a row in a move has the columns of its list", async () => {
  for (const width of [390, 1360])
    for (const [name, item] of [
      ["no state and no key", 0],
      ["a state in some rows", 1],
      ["a state in some rows", 2],
      ["a ranked list", 0],
      ["a ranked list", 1],
    ] as [Name, number][]) {
      const page = await openLive({ width, motion: true });
      const [row, copy] = await page.evaluate(
        ([list, at]) => {
          live.list(list, at);
          return [
            document.querySelectorAll(".rows > .row")[at]!,
            document.querySelector(".sheet-ghost > .row")!,
          ].map((each) =>
            [
              ...each.querySelectorAll(
                ".state, .row-id, .row-title, .row-facts, .row-bar, .bar, .chev",
              ),
            ].map((part) => {
              const { x, y, width } = part.getBoundingClientRect();
              const { fill, fontWeight } = getComputedStyle(part);
              return [x, y, width].map(Math.round).join() + fill + fontWeight;
            }),
          );
        },
        [name, item] as const,
      );
      expect(row!.length).toBeGreaterThan(2);
      expect(copy, `${name}, ${item}, ${width} px`).toEqual(row);
      await page.context().close();
    }
});

test("a sheet with no key cuts over at a new title", async () => {
  const page = await openLive({});
  const turnTo = (title: string) =>
    page.evaluate((words) => {
      live.list("no state and no key", 0, words);
      return document.querySelector(".sheet-view")!.scrollTop;
    }, title);
  await turnTo("One");
  await page.locator(".sheet-view").evaluate((view) => view.scrollTo(0, 200));
  expect(await turnTo("One")).toBe(200);
  expect(await turnTo("Two")).toBe(0);
  await page.context().close();
});
