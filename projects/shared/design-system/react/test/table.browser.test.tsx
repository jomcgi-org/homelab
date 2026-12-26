// The flow, the key and the table beside those of the kit and its script: their
// pictures, the sort, the page of the server, and the draw of the bars.
import { renderToString } from "react-dom/server";
import { expect, test } from "vitest";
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
import {
  TableScene,
  tableSceneMarkup,
  type TableSceneProps,
} from "./parts.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;
type Name = TableSceneProps["scene"];

const levelOf = (html: string, level?: string) =>
  html.replace("<html", `<html${level ? ` data-motion="${level}"` : ""}`);
/** The page of the kit, after its script. */
const openKit = (props: TableSceneProps, options = {}) =>
  openPage(
    levelOf(
      pageOf(
        `${KIT.css}.room { height: 1500px; }`,
        tableSceneMarkup(props),
        KIT.js,
      ),
      props.level,
    ),
    options,
  );
/** The page of an app. */
async function openReact(props: TableSceneProps, options = {}) {
  const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), options);
  // The first text of a page starts the load of its fonts.
  await page.evaluate(async (given) => {
    live.table(given);
    document.body.getBoundingClientRect();
    await document.fonts.ready;
  }, props);
  return page;
}
/** The page that the server made, before React runs. */
const openBuilt = (props: TableSceneProps, options = {}) =>
  openPage(
    pageOf(LIVE.css + APP, renderToString(<TableScene {...props} />), LIVE.js),
    options,
  );

/** Each element of the figure with its attributes and its own words. */
const markupIn = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll(".figure *")].map((element) => {
      const attributes = [...element.attributes].map(
        ({ name, value }) => `${name}="${value}"`,
      );
      const words = [...element.childNodes]
        .filter((node) => node.nodeType === Node.TEXT_NODE)
        .map((node) => node.nodeValue)
        .join("");
      return [
        element.parentElement?.localName,
        element.localName,
        ...attributes.sort(),
        words,
      ].join(" ");
    }),
  );
const headOf = (page: Page, name: string) =>
  page.getByRole("button", { name, exact: true });
const picture = (page: Page) => page.screenshot({ fullPage: true });
const close = (...pages: Page[]) =>
  Promise.all(pages.map((page) => page.context().close()));

const PICTURES: [name: string, scene: Name, presses: string[]][] = [
  ["a flow with a group and its key", "flow", []],
  ["a plain table", "plain", []],
  ["a table that stacks", "stack", []],
  ["bars with a focal row", "focal", []],
  ["bars with no focal row", "bars", []],
  ["one press on a head", "focal", ["Median wait"]],
  ["two presses on a head", "focal", ["Median wait", "Median wait"]],
  ["one press on the names", "sort", ["Work"]],
];
for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[])
    test.each(PICTURES)(
      `%s: the picture of the kit, ${width} px, ${theme}`,
      async (_, scene, presses) => {
        const pages = [
          await openKit({ scene }, { width, theme }),
          await openReact({ scene }, { width, theme }),
        ] as const;
        for (const page of pages)
          for (const name of presses) await headOf(page, name).click();
        const [kit, react] = [await picture(pages[0]), await picture(pages[1])];
        const name = `${scene}-${presses.length}-${width}-${theme}`;
        keep(`${name}-kit`, kit);
        keep(`${name}-react`, react);
        expect(await markupIn(pages[1])).toEqual(await markupIn(pages[0]));
        expect(react.equals(kit), "the two pictures differ").toBe(true);

        // The page never scrolls sideways, and a flow has no box that does.
        const beyond = await pages[1].evaluate(
          () => document.documentElement.scrollWidth - innerWidth,
        );
        expect(beyond).toBe(0);
        // The comparison sees one changed value.
        await pages[1].addStyleTag({ content: ".figure { opacity: 0.98; }" });
        expect((await picture(pages[1])).equals(kit)).toBe(false);
        await close(...pages);
      },
    );

test("a flow runs from top to bottom on a phone", async () => {
  const page = await openReact({ scene: "flow" });
  const places = await page.evaluate(() =>
    [...document.querySelectorAll(".node, .edge")].map((part) => {
      const { top, bottom } = part.getBoundingClientRect();
      return { top, bottom };
    }),
  );
  expect(places).toHaveLength(11);
  places
    .slice(1)
    .forEach(({ top }, i) =>
      expect(top).toBeGreaterThanOrEqual(places[i]!.bottom - 1),
    );
  await close(page);
});

const AUTHOR = [
  "Job 10",
  "Deps",
  "Job 9",
  "Conflicts on the one lock file",
  "a/path/with/no/space.test.mjs",
];
const [TEN, DEPS, NINE, LOCK, PATH] = AUTHOR as [
  string,
  string,
  string,
  string,
  string,
];
/** A press on a head, the names of the rows after it, and what the status
 * says. The table starts with the sort by merged PRs, largest first. */
const STEPS: [head: string, names: string[], said: string][] = [
  // The author's order is this sort, so the first press turns it.
  [
    "Merged PRs",
    [PATH, LOCK, DEPS, NINE, TEN],
    "Sorted by Merged PRs, smallest first.",
  ],
  ["Merged PRs", AUTHOR, "Sorted by Merged PRs, largest first."],
  // Two rows have 7, and one has no number.
  [
    "Median wait",
    [LOCK, DEPS, PATH, NINE, TEN],
    "Sorted by Median wait, largest first.",
  ],
  [
    "Median wait",
    [NINE, DEPS, PATH, LOCK, TEN],
    "Sorted by Median wait, smallest first.",
  ],
  // A minus sign is a number under zero, and "none" is no number.
  ["Share", [TEN, DEPS, NINE, PATH, LOCK], "Sorted by Share, largest first."],
  ["Share", [PATH, DEPS, NINE, TEN, LOCK], "Sorted by Share, smallest first."],
  // Job 9 is before Job 10.
  ["Work", [PATH, LOCK, DEPS, NINE, TEN], "Sorted by Work, A to Z."],
  ["Work", [TEN, NINE, DEPS, LOCK, PATH], "Sorted by Work, Z to A."],
];
const namesIn = (page: Page) =>
  page.locator("tbody th").allTextContents() as Promise<string[]>;

for (const way of ["a mouse", "Enter", "Space"])
  test(`a sort has the rules of the kit, with ${way}`, async () => {
    const pages = [
      await openKit({ scene: "focal" }),
      await openReact({ scene: "focal" }),
    ] as const;
    const [kit, react] = pages;
    // Each text that the status gets, for a screen reader.
    await react.evaluate(() => {
      const all: string[] = [];
      const status = document.querySelector(".sort-status")!;
      new MutationObserver(() => all.push(status.textContent)).observe(status, {
        characterData: true,
        childList: true,
        subtree: true,
      });
      Object.assign(globalThis, { said: all });
    });
    expect(await namesIn(react)).toEqual(AUTHOR);
    expect(await react.locator(".sort-status").textContent()).toBe("");
    for (const [head, names, said] of STEPS) {
      for (const page of pages) {
        const button = headOf(page, head);
        if (way === "a mouse") await button.click();
        else await button.press(way);
        // The head keeps the focus, for the next press.
        expect(
          await button.evaluate((each) => each === document.activeElement),
        ).toBe(true);
      }
      expect(await namesIn(react), said).toEqual(names);
      expect(await react.locator(".sort-status").textContent()).toBe(said);
      expect(await markupIn(react), said).toEqual(await markupIn(kit));
    }
    expect(
      await react.evaluate(
        () => (globalThis as unknown as { said: string[] }).said,
      ),
    ).toEqual(STEPS.map(([, , said]) => said));
    await close(...pages);
  });

test("Tab goes from the box of a table to each head", async () => {
  const page = await openReact({ scene: "focal" });
  await page.locator(".table-wrap").focus();
  const heads: string[] = [];
  for (let i = 0; i < 4; i += 1) {
    await page.keyboard.press("Tab");
    heads.push(await page.evaluate(() => document.activeElement!.textContent));
  }
  expect(heads).toEqual(["Work", "Merged PRs", "Share", "Median wait"]);
  await close(page);
});

test("a column with a number under zero has no bars, and says why", async () => {
  const errorsOf = async (page: Page, run: () => Promise<unknown>) => {
    const errors: string[] = [];
    page.on("console", (message) => errors.push(message.text()));
    await run();
    await page.evaluate(() => new Promise(requestAnimationFrame));
    return errors;
  };
  const kit = await openPage(pageOf(KIT.css, ""));
  const kitErrors = await errorsOf(kit, () =>
    kit.setContent(
      pageOf(KIT.css, tableSceneMarkup({ scene: "fault" }), KIT.js),
    ),
  );
  const react = await openPage(pageOf(LIVE.css + APP, "", LIVE.js));
  const errors = await errorsOf(react, () =>
    react.evaluate(() => live.table({ scene: "fault" })),
  );
  expect(kitErrors).toHaveLength(2);
  expect(errors.flatMap((text) => text.split("\n"))).toEqual(kitErrors);
  expect(await markupIn(react)).toEqual(await markupIn(kit));
  expect(await react.locator(".cell-bar, .gap").count()).toBe(0);
  await close(kit, react);
});

for (const width of [390, 1360])
  test.each(["flow", "plain", "stack", "focal", "bars"] as const)(
    `React changes no pixel of the page of the server: %s, ${width} px`,
    async (scene) => {
      const still = await openBuilt({ scene }, { width, script: false });
      const page = await openBuilt({ scene }, { width });
      const faults: string[] = [];
      page.on("console", (message) => faults.push(message.text()));
      page.on("pageerror", (error) => faults.push(error.message));
      const [before, markup] = [await picture(page), await markupIn(page)];
      expect(before.equals(await picture(still))).toBe(true);
      await page.evaluate((name) => {
        live.hydrateTable({ scene: name });
        return new Promise((done) => setTimeout(done, 100));
      }, scene);
      expect(faults).toEqual([]);
      expect(await markupIn(page)).toEqual(markup);
      expect((await picture(page)).equals(before)).toBe(true);
      if (scene === "focal") {
        await headOf(page, "Merged PRs").click();
        expect(await namesIn(page)).toEqual(STEPS[0]![1]);
      }
      await close(still, page);
    },
  );

/** Presses a head in one task, and holds the rows at 80 ms of their move.
 * Returns each row that moves, with the way that it has and its place then. */
const slideOf = async (page: Page, head: string) =>
  page.evaluate(async (name) => {
    [...document.querySelectorAll<HTMLElement>(".sort")]
      .find((button) => button.textContent === name)!
      .click();
    // The two scripts start the move before the next paint.
    await new Promise(requestAnimationFrame);
    return document
      .getAnimations()
      .flatMap((animation) => {
        const effect = animation.effect as KeyframeEffect;
        if (!effect.target?.matches("tbody tr")) return [];
        animation.pause();
        animation.currentTime = 80;
        const { duration, easing } = effect.getTiming();
        const [from, to] = effect.getKeyframes();
        const row = effect.target as HTMLTableRowElement;
        return [
          {
            row: row.cells[0]!.textContent,
            from: String(from!.transform),
            top: row.getBoundingClientRect().top,
            to: String(to!.transform),
            duration,
            easing: String(easing),
          },
        ];
      })
      .sort((a, b) => (a.row < b.row ? -1 : 1));
  }, head);
/** Lets the held rows go on, and waits for the end of each move. */
const letGo = async (page: Page) => {
  await page.evaluate(() => {
    for (const animation of document.getAnimations()) animation.play();
  });
  await settled(page);
};

for (const level of ["quiet", "plotted"] as const)
  test(`the rows slide as in the kit, ${level}`, async () => {
    const props = { scene: "focal", level } as const;
    const pages = [
      await openKit(props, { motion: true }),
      await openReact(props, { motion: true }),
    ] as const;
    const [kit, react] = pages;
    // At Plotted the page arrives and the bars draw first.
    await Promise.all(pages.map((page) => page.waitForTimeout(100)));
    await Promise.all(pages.map(settled));
    // The second press comes in the middle of the first move.
    for (const [head, , said] of [STEPS[2]!, STEPS[6]!]) {
      const wanted = await slideOf(kit, head);
      const own = await slideOf(react, head);
      expect(wanted.length).toBeGreaterThan(1);
      expect(own, said).toEqual(wanted);
      for (const { duration, to } of own)
        expect([duration, to]).toEqual([200, "none"]);
    }
    expect(await namesIn(react)).toEqual(STEPS[6]![1]);
    const moving = await picture(react);
    await Promise.all(pages.map(letGo));
    // In the move a browser can round the place of a text by one pixel, so the
    // pictures are equal at the end, and the places above at each moment.
    const end = await picture(react);
    expect(end.equals(await picture(kit))).toBe(true);
    expect(end.equals(moving)).toBe(false);
    expect(await react.locator(".figure [style]").count()).toBe(0);
    await close(...pages);
  });

test("in a long table the nearest rows slide, as in the kit", async () => {
  const props = { scene: "long", level: "quiet" } as const;
  const kit = await openKit(props, { motion: true });
  const react = await openReact(props, { motion: true });
  const wanted = await slideOf(kit, "Median wait");
  expect(wanted.length).toBeGreaterThan(20);
  expect(wanted.length).toBeLessThanOrEqual(100);
  expect(await slideOf(react, "Median wait")).toEqual(wanted);
  await close(kit, react);
});

test.each([
  ["at Still", undefined, true],
  ["with less motion asked", "quiet", false],
] as const)("no row slides %s, as in the kit", async (_, level, motion) => {
  const props = { scene: "focal", level } as const;
  const kit = await openKit(props, { motion });
  const react = await openReact(props, { motion });
  for (const page of [kit, react]) {
    expect(await slideOf(page, "Median wait")).toEqual([]);
    expect(await namesIn(page)).toEqual(STEPS[2]![1]);
  }
  expect((await picture(react)).equals(await picture(kit))).toBe(true);
  await close(kit, react);
});

test("a bar stays beside its number under a reset", async () => {
  const markup = renderToString(<TableScene scene="focal" />);
  const pictureOf = async (reset: string, css = LIVE.css) => {
    const page = await openPage(pageOf(reset + css + APP, markup));
    const image = await picture(page);
    await close(page);
    return image;
  };
  // A reset, such as the one of Astryx, stands in a layer before the parts.
  const reset = "@layer reset { svg { display: block; } }";
  const plain = await pictureOf("");
  keep("reset-390", await pictureOf(reset));
  expect((await pictureOf(reset)).equals(plain)).toBe(true);

  // Without its display the bar goes under the number.
  const bare = LIVE.css.replace(
    /(\.cell-bar\s*\{[^}]*?)display:\s*inline-block;?/,
    "$1",
  );
  expect(bare).not.toBe(LIVE.css);
  expect((await pictureOf(reset, bare)).equals(plain)).toBe(false);
});

/** Each animation of a bar: its row, its frames and its times. The blocks of the
 * first screen arrive with animations of their own. */
const strokesIn = (page: Page) =>
  page.evaluate(() =>
    document
      .getAnimations()
      .filter(({ effect }) =>
        (effect as KeyframeEffect).target?.matches(".bar"),
      )
      .map((animation) => {
        const effect = animation.effect as KeyframeEffect;
        const { delay, duration, easing } = effect.getTiming();
        const bar = effect.target as Element;
        return {
          row: bar.closest("tr")?.sectionRowIndex ?? -1,
          cell: bar.closest("td")?.cellIndex ?? -1,
          state: animation.playState,
          delay: Math.round(Number(delay) * 100) / 100,
          duration: Number(duration),
          easing: String(easing),
          frames: effect
            .getKeyframes()
            .map(({ transform }) => String(transform)),
        };
      })
      .sort((a, b) => a.row - b.row || a.cell - b.cell),
  );
/** Scrolls until this share of the table is in the window, and returns the states
 * of the bars that draw. */
const showShare = async (page: Page, share: number) => {
  await page.evaluate(async (part) => {
    const { top, height } = document
      .querySelector(".table")!
      .getBoundingClientRect();
    scrollBy(0, top + height * part - innerHeight);
    for (let i = 0; i < 4; i += 1) await new Promise(requestAnimationFrame);
  }, share);
  return [...new Set((await strokesIn(page)).map(({ state }) => state))];
};
const settled = (page: Page) =>
  page.waitForFunction(() => document.getAnimations().length === 0);
const MOVES = { level: "plotted", below: true } as const;

test.each([
  ["focal", 9],
  ["long", 100],
] as const)("the bars have the draw of the kit: %s", async (scene, count) => {
  const kit = await openKit({ ...MOVES, scene }, { motion: true });
  await kit.waitForFunction(() => document.getAnimations().length > 0);
  const react = await openReact({ ...MOVES, scene }, { motion: true });
  const strokes = await strokesIn(react);
  expect(strokes).toHaveLength(count);
  expect(strokes).toEqual(await strokesIn(kit));
  for (const { state, delay, duration } of strokes) {
    expect(state).toBe("paused");
    expect(delay + duration).toBeLessThanOrEqual(1000);
  }
  await close(kit, react);
});

test("the bars draw once, when 35% of the table is in the window", async () => {
  const page = await openReact({ ...MOVES, scene: "focal" }, { motion: true });
  expect(await showShare(page, 0.33)).toEqual(["paused"]);
  expect(await showShare(page, 0.37)).toContain("running");
  await settled(page);
  await showShare(page, -2);
  expect(await showShare(page, 1)).toEqual([]);
  // The order of a sort does not draw them again.
  await headOf(page, "Median wait").click();
  expect(await strokesIn(page)).toEqual([]);
  await close(page);
});

test.each([0.2, 1])(
  "a sort ends the draw, with %s of the table in view",
  async (share) => {
    const page = await openReact(
      { ...MOVES, scene: "focal" },
      { motion: true },
    );
    expect(await showShare(page, share)).not.toEqual([]);
    const left = await page.evaluate(() => {
      for (const each of document.getAnimations()) each.playbackRate = 0.001;
      document.querySelectorAll<HTMLElement>(".sort")[3]!.click();
      return document
        .getAnimations()
        .filter(({ effect }) =>
          (effect as KeyframeEffect).target?.matches(".bar"),
        ).length;
    });
    expect(left).toBe(0);
    expect(await namesIn(page)).toEqual(STEPS[2]![1]);
    await close(page);
  },
);

test("nothing draws below Plotted, or with less motion asked", async () => {
  for (const [props, options] of [
    [{ below: true, level: "quiet" }, { motion: true }],
    [{ below: true }, { motion: true }],
    [MOVES, { motion: false }],
  ] as const) {
    const page = await openReact({ ...props, scene: "focal" }, options);
    expect(await strokesIn(page)).toEqual([]);
    expect(await showShare(page, 1)).toEqual([]);
    await close(page);
  }
});

test("the bars of a page of the server draw only when nobody saw them", async () => {
  for (const [below, count] of [
    [true, 9],
    [false, 0],
  ] as const) {
    const props = { scene: "focal", level: "plotted", below } as const;
    const page = await openBuilt(props, { motion: true });
    await settled(page);
    // Before its first paint nobody saw the page, and each bar draws.
    await page.waitForFunction(
      () => performance.getEntriesByName("first-contentful-paint").length > 0,
    );
    await page.evaluate((given) => {
      live.hydrateTable(given);
      return new Promise((done) => setTimeout(done, 100));
    }, props);
    expect(await strokesIn(page)).toHaveLength(count);
    await close(page);
  }
});
