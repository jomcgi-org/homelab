// Exercise the production bundle, CSS and portrait in Chromium (HOME-206:8/9).
// Usage: node home-browser.mjs <dist>; CI target :home_browser_test.
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { preview } from "vite";
import axe from "axe-core";
import { chromium } from "playwright";
import { latestPosts, posts } from "./site-inputs.mjs";

const dist = resolve(process.argv[2] ?? "dist");
const read = (file) => readFileSync(join(dist, file), "utf8");
const manifest = JSON.parse(read(".vite/manifest.json"));
const entry = manifest["index.html"].file;
const engine = manifest["src/home-portrait.js"].file;
const server = await preview({
  configFile: false,
  build: { outDir: dist },
  preview: {
    host: "127.0.0.1",
    port: 0,
    headers: {
      "Content-Security-Policy": read("_headers").match(
        /Content-Security-Policy: (.+)/,
      )[1],
    },
  },
});
const origin = `http://127.0.0.1:${server.httpServer.address().port}`;
let browser;
const scratch = mkdtempSync(join(tmpdir(), "home-browser-"));
// Chromium from @sparticuz/chromium, with its libraries and fonts unpacked into
// the scratch directory (as in leaderboard-browser.mjs).
async function chromiumPath() {
  if (process.env.SITE_CHROMIUM_EXECUTABLE)
    return process.env.SITE_CHROMIUM_EXECUTABLE;
  process.env.TMPDIR = scratch;
  const { default: chrome, inflate } = await import("@sparticuz/chromium");
  const pkg = createRequire(import.meta.url).resolve("@sparticuz/chromium");
  await inflate(join(dirname(pkg), "../bin/al2023.tar.br"));
  const executablePath = await chrome.executablePath();
  const xml = (path) => path.replaceAll("&", "&amp;").replaceAll("<", "&lt;");
  const conf = `<fontconfig><dir>${xml(join(scratch, "fonts"))}</dir><cachedir>${xml(join(scratch, "cache"))}</cachedir></fontconfig>`;
  process.env.FONTCONFIG_FILE = join(scratch, "fonts.conf");
  writeFileSync(process.env.FONTCONFIG_FILE, conf);
  const libs = [join(scratch, "al2023/lib"), process.env.LD_LIBRARY_PATH];
  process.env.LD_LIBRARY_PATH = libs.filter(Boolean).join(":");
  return executablePath;
}
async function accessible(page, label) {
  const violations = await page.evaluate(async () => {
    await document.fonts.ready;
    await new Promise(requestAnimationFrame);
    await Promise.all(
      document
        .getAnimations()
        .filter(
          (animation) => animation.effect.getTiming().iterations !== Infinity,
        )
        .map((animation) => animation.finished.catch(() => {})),
    );
    return (
      await window.axe.run(document, {
        rules: { "label-content-name-mismatch": { enabled: true } },
      })
    ).violations.map(({ id, nodes }) => ({
      id,
      targets: nodes.map((node) => node.target),
    }));
  });
  assert.deepEqual(violations, [], label); // Includes real CSS color-contrast.
  assert.equal(await page.locator("[style], style").count(), 0, label);
  assert.ok(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
    label,
  );
}
const row = (page, name) =>
  page.locator(".home-row").filter({
    has: page.locator(".home-name", { hasText: new RegExp(`^${name}$`) }),
  });
/** The words that the title block shows, and whether they are a row's. */
const shown = (page) =>
  page.evaluate(() => {
    const text = (selector) => document.querySelector(selector)?.textContent;
    const own = getComputedStyle(document.querySelector(".home-own"));
    return document.querySelector(".home-readout")
      ? {
          name: text(".home-readout-name"),
          note: text(".home-readout-note"),
          own: own.opacity === "1",
        }
      : {
          name: text(".home-own h1"),
          note: text(".home-own .commentary"),
          own: own.opacity === "1",
        };
  });
const HOME_NAME = "Joe McGinley, Scotland.";
/** What the page shows in the first frame after an event of this type. */
const nextFrame = (page, type) =>
  page.evaluate((type) => {
    window.frame = new Promise((done) =>
      window.addEventListener(
        type,
        () =>
          requestAnimationFrame(() => {
            const pressed = document.querySelector("[data-pressed]");
            const face = pressed?.querySelector(".home-face");
            const style = face && getComputedStyle(face);
            done({
              name: document.querySelector(".home-readout-name")?.textContent,
              pressed: pressed?.querySelector(".home-name").textContent,
              ink:
                style?.backgroundColor ===
                getComputedStyle(document.body).color,
              ground: style?.color,
              time: style?.transitionDuration,
              // The moves of the arrows, by the names of their rows.
              ripple: document
                .getAnimations()
                .filter(({ effect }) => effect.target.matches(".home-arrow"))
                .map(({ effect }) => [
                  effect.target.closest(".home-row").querySelector(".home-name")
                    .textContent,
                  effect.getTiming().delay,
                  effect.getTiming().duration,
                  effect.getKeyframes()[1].transform,
                ])
                .sort(([a], [b]) => (a < b ? -1 : 1)),
              wipe: document
                .getAnimations()
                .filter(({ animationName }) => animationName === "home-wipe")
                .map(({ effect }) => effect.getTiming().duration),
              joke: document
                .getAnimations()
                .filter(({ animationName }) =>
                  /strike|slop/.test(animationName),
                )
                .map(({ animationName, effect }) => {
                  const { delay, duration } = effect.getTiming();
                  return [animationName, delay, duration];
                }),
            });
          }),
        { once: true },
      ),
    );
  }, type);
const frame = (page) => page.evaluate(() => window.frame);

/** A page of its own for one device. A press on a link opens nothing there. */
async function device(options) {
  const context = await browser.newContext(options);
  const page = await context.newPage();
  await page.route(
    (url) => url.origin !== origin,
    (route) => route.fulfill({ contentType: "text/javascript", body: "" }),
  );
  await page.addInitScript(() => {
    window.addEventListener("click", (event) => event.preventDefault(), true);
    // Each animation of the page until it is at rest. The callback of a frame
    // sees an animation before its time starts, so a slow frame misses none.
    window.arrival = new Promise((done) => {
      const all = new Map();
      const look = () => {
        const running = document.getAnimations();
        for (const animation of running) {
          const { animationName, effect } = animation;
          const { delay, duration } = effect.getTiming();
          const end = delay + duration;
          all.set(animation, [effect.target.className, animationName, end]);
        }
        if (running.length || document.readyState !== "complete")
          requestAnimationFrame(look);
        else done([...all.values()]);
      };
      requestAnimationFrame(look);
    });
  });
  await page.goto(origin, { waitUntil: "networkidle" });
  return page;
}
const settled = (page) =>
  page.waitForFunction(() => !document.getAnimations().length);

/** The text of the page and of both lists starts on one edge, on each device. */
async function oneEdge(page) {
  const edges = await page.evaluate(() =>
    [
      ...document.querySelectorAll(
        ".home-key .home-name, .home-writing :is(h2, .home-mark, .home-name)",
      ),
    ].map((part) => part.getBoundingClientRect().left),
  );
  assert.ok(edges.length > 8);
  assert.equal(new Set(edges).size, 1, `one left edge: ${edges}`);
}

/** A small laptop shows the whole page with no scroll. */
async function noScroll() {
  for (const [width, height] of [
    [1280, 720],
    [1360, 768],
  ]) {
    const page = await device({ viewport: { width, height } });
    await settled(page);
    const seen = await page.evaluate(() => {
      const box = (part) =>
        document.querySelector(part).getBoundingClientRect();
      const [plate, lists] = [box(".home-plate"), box(".home-lists")];
      const [title, words] = [box(".home-title"), box(".home-words")];
      const style = getComputedStyle(document.querySelector(".home-words"));
      return {
        page: document.documentElement.scrollHeight,
        window: innerHeight,
        flush: [plate.top - lists.top, plate.bottom - lists.bottom],
        // What the title block has over its words, their margins and its border.
        extra:
          title.height -
          words.height -
          parseFloat(style.marginTop) -
          parseFloat(style.marginBottom) -
          4,
      };
    });
    console.log(`${width}x${height}: the page is ${seen.page} px high`);
    assert.ok(seen.page <= seen.window, `no scroll: ${JSON.stringify(seen)}`);
    for (const gap of [...seen.flush, seen.extra])
      assert.ok(Math.abs(gap) < 1, `on one edge: ${JSON.stringify(seen)}`);
    await page.context().close();
  }
}

/** The device that can hover: the title block answers a row. */
async function mouseAndKeys() {
  const page = await device({ viewport: { width: 1360, height: 900 } });
  const arrived = await page.evaluate(() => window.arrival);
  assert.deepEqual(
    arrived.filter(([, name]) => name === "home-arrive").map(([part]) => part),
    ["home-title", "home-plate", "home-key", "home-writing"],
  );
  assert.ok(
    arrived.every(([, , end]) => end <= 350),
    "all in at 350 ms",
  );
  await settled(page);
  await oneEdge(page);
  const box = () => page.locator(".home-title").boundingBox();
  const contact = await page.locator(".home-contact").innerHTML();
  const before = await box();
  const aside = await page.locator(".home-aside").boundingBox();
  assert.deepEqual(await page.locator(".home-contact a").allTextContents(), [
    "Mail",
    "GitHub",
    "LinkedIn",
  ]);

  for (const [name, note] of await page
    .locator(".home-row")
    .evaluateAll((rows) =>
      rows.map((row) =>
        [".home-name", ".home-note"].map(
          (part) => row.querySelector(part).textContent,
        ),
      ),
    )) {
    await nextFrame(page, "pointerover");
    await row(page, name).hover();
    const seen = await frame(page);
    const title =
      name === "Software factory" ? "Software Slop\u00a0factory" : name;
    assert.equal(seen.name, title, "the name is there in the next frame");
    assert.deepEqual(seen.wipe.slice(0, 2), [140, 140]);
    assert.deepEqual(await shown(page), { name: title, note, own: false });
    assert.deepEqual(await box(), before, `${name}: the block keeps its size`);
    // No word leaves the place of the words.
    assert.ok(
      await page.evaluate(() => {
        const words = document.querySelector(".home-words");
        const { right, bottom } = words.getBoundingClientRect();
        return [...document.querySelectorAll(".home-readout p")].every((p) => {
          const box = p.getBoundingClientRect();
          const pad = parseFloat(getComputedStyle(p).paddingBottom);
          return (
            box.right <= right + 1 &&
            box.bottom - pad <= bottom + 1 &&
            // A box that cuts lines has cut none.
            (getComputedStyle(p).overflowY === "visible" ||
              p.scrollHeight <= p.clientHeight + 1)
          );
        });
      }),
      `${name}: the words fit`,
    );
    // The row does not show its note, and a screen reader has it one time.
    const own = await row(page, name).locator(".home-note").boundingBox();
    assert.ok(own.width <= 1 && own.height <= 1, "no note in the row");
    assert.equal(
      await page.getByRole("link", { name: note }).count(),
      1,
      "the note is in the name of its link",
    );
    assert.equal(
      await page.locator('.home-readout:not([aria-hidden="true"])').count(),
      0,
    );
    assert.equal(
      await page.getByRole("heading", { level: 1, name: HOME_NAME }).count(),
      1,
    );
  }
  assert.equal(await page.locator(".home-contact").innerHTML(), contact);
  assert.deepEqual(await page.locator(".home-aside").boundingBox(), aside);
  await page.mouse.move(5, 5);
  assert.equal((await shown(page)).name, HOME_NAME, "the pointer left");
  assert.ok((await shown(page)).own);

  // The joke of the first row, with its times.
  await nextFrame(page, "pointerover");
  await row(page, "Software factory").hover();
  assert.deepEqual((await frame(page)).joke, [
    ["home-strike", 60, 220],
    ["home-slop-width", 240, 300],
    ["home-slop-ink", 260, 250],
  ]);

  // A press of the mouse: ink in the next frame, then the ripple.
  const ground = await page.evaluate(() => {
    return getComputedStyle(document.body).backgroundColor;
  });
  const ripple = [
    ["CV", 45, 90, "translateX(2px)"],
    ["Hikes", 90, 90, "translateX(2px)"],
    ["Scotland", 135, 90, "translateX(2px)"],
    ["Software factory", 90, 90, "translateX(2px)"],
    ["Stars", 45, 90, "translateX(2px)"],
  ];
  const face = await row(page, "Homelab").locator(".home-face").elementHandle();
  const scale = (value) =>
    page.waitForFunction(
      ([face, value]) => getComputedStyle(face).transform === value,
      [face, value],
    );
  await row(page, "Homelab").hover();
  await nextFrame(page, "pointerdown");
  await page.mouse.down();
  let seen = await frame(page);
  assert.equal(seen.pressed, "Homelab");
  assert.ok(seen.ink, "the row is ink");
  assert.equal(seen.ground, ground);
  assert.equal(seen.time, "0.09s");
  assert.deepEqual(seen.ripple, ripple);
  await scale("matrix(0.97, 0, 0, 0.97, 0, 0)");
  await page.mouse.up();
  assert.equal(await page.locator("[data-pressed]").count(), 0);
  assert.equal(
    await face.evaluate((face) => getComputedStyle(face).transitionDuration),
    "0.2s",
  );
  await scale("none");
  await page.mouse.move(5, 5);

  // The keys: Up and Down stay in the list, and Enter is a press.
  await row(page, "Software factory").focus();
  const focused = () =>
    page.evaluate(
      () => document.activeElement.querySelector(".home-name")?.textContent,
    );
  await page.keyboard.press("ArrowUp");
  assert.equal(await focused(), "Software factory");
  await page.keyboard.press("ArrowDown");
  assert.equal(await focused(), "CV");
  await page.keyboard.press("ArrowDown");
  assert.equal(await focused(), "Homelab");
  assert.equal((await shown(page)).name, "Homelab");
  await page.keyboard.press("ArrowUp");
  assert.equal(await focused(), "CV");
  await page.keyboard.press("ArrowDown");
  assert.deepEqual(
    await row(page, "Homelab").evaluate((row) => {
      const { outlineWidth, outlineOffset, outlineStyle } =
        getComputedStyle(row);
      return [outlineWidth, outlineOffset, outlineStyle];
    }),
    ["2px", "2px", "solid"],
  );
  await nextFrame(page, "keydown");
  await page.keyboard.down("Enter");
  seen = await frame(page);
  assert.equal(seen.pressed, "Homelab");
  assert.ok(seen.ink, "Enter makes the row ink");
  assert.deepEqual(seen.ripple, ripple);
  await page.keyboard.up("Enter");
  assert.equal(await page.locator("[data-pressed]").count(), 0);
  await row(page, "Scotland").focus();
  await page.keyboard.press("ArrowDown");
  assert.equal(await focused(), "Scotland", "Down does not leave the list");
  await page.evaluate(() => document.activeElement.blur());
  assert.equal((await shown(page)).name, HOME_NAME, "the focus left");
  await page.context().close();
}

/** The device that cannot hover: each row shows its note. */
async function touch() {
  const page = await device({
    viewport: { width: 390, height: 844 },
    isMobile: true,
    hasTouch: true,
  });
  await settled(page);
  await oneEdge(page);
  for (const name of ["Stars", latestPosts(posts)[0].title]) {
    const note = await row(page, name).locator(".home-note").boundingBox();
    const title = await row(page, name).locator(".home-name").boundingBox();
    assert.ok(note.height >= 14 && note.width > 100, "the note is in the row");
    assert.ok(note.y >= title.y + title.height - 1, "under the name");
  }
  // The links, the time and the switch are on one row, and none is cut.
  const cell = await page.locator(".home-aside").boundingBox();
  let end = cell.x;
  for (const part of await page
    .locator(".home-aside :is(a, .home-clock, button)")
    .all()) {
    const { x, y, width, height } = await part.boundingBox();
    assert.ok(x > end && x + width < cell.x + cell.width, "in its place");
    assert.ok(
      Math.abs(y + height / 2 - cell.y - cell.height / 2) <= 1,
      "on one row",
    );
    end = x + width;
  }
  // Each row, link and button takes a tap in 44px around its middle.
  assert.deepEqual(
    await page.evaluate(() => {
      const missed = [];
      for (const control of document.querySelectorAll(".home :is(a, button)")) {
        control.scrollIntoView({ block: "center" });
        const { left, top, width, height } = control.getBoundingClientRect();
        const [x, y] = [left + width / 2, top + height / 2];
        for (const [dx, dy] of [
          [-21.5, 0],
          [21, 0],
          [0, -21.5],
          [0, 21],
        ])
          if (!control.contains(document.elementFromPoint(x + dx, y + dy)))
            missed.push(`${control.textContent.trim()} at ${dx}, ${dy}`);
      }
      scrollTo(0, 0);
      return missed;
    }),
    [],
  );
  const stars = row(page, "Stars");
  await stars.scrollIntoViewIfNeeded();
  // What happens on the rows, with its time: the events of the pointer, the
  // press, the moves of the arrows, and each frame that paints ink.
  await page.evaluate(() => {
    window.log = [];
    const note = (what) => window.log.push([what, performance.now()]);
    for (const type of ["down", "up", "cancel"])
      window.addEventListener(`pointer${type}`, () => note(type), true);
    new MutationObserver(() =>
      note(document.querySelector("[data-pressed]") ? "press" : "release"),
    ).observe(document.querySelector(".home-lists"), {
      attributeFilter: ["data-pressed"],
      subtree: true,
    });
    const { animate } = Element.prototype;
    Element.prototype.animate = function (...move) {
      if (this.matches(".home-arrow")) note("ripple");
      return animate.apply(this, move);
    };
    const faces = [...document.querySelectorAll(".home-face")];
    const paint = () => {
      const ink = getComputedStyle(document.body).color;
      if (faces.some((face) => getComputedStyle(face).backgroundColor === ink))
        note("ink");
      requestAnimationFrame(paint);
    };
    paint();
  });
  const session = await page.context().newCDPSession(page);
  const send = (type, ...point) =>
    session.send("Input.dispatchTouchEvent", {
      type,
      touchPoints: point.length ? [{ x: point[0], y: point[1] }] : [],
    });
  const middle = async () => {
    const { x, y, height } = await stars.boundingBox();
    return [x + 60, y + height / 2];
  };
  /** Does a gesture, and gives the first time and the count of each note. */
  async function gesture(act) {
    await page.evaluate(() => (window.log.length = 0));
    await act(...(await middle()));
    await page.waitForTimeout(300);
    const log = await page.evaluate(() => window.log);
    return {
      at: Object.fromEntries([...log].reverse()),
      count: (what) => log.filter(([name]) => name === what).length,
    };
  }
  /** The same, for a pointer that must end before the wait of 90 ms. A slow
   * machine can be late: then the gesture was another one, so do it again. */
  async function short(act, end) {
    for (let i = 0; i < 5; i += 1) {
      const seen = await gesture(act);
      if (seen.at[end] - seen.at.down < 80) return seen;
    }
    assert.fail(`no ${end} in 80 ms`);
  }

  // A finger that scrolls: the row under it shows nothing.
  const from = await page.evaluate(() => scrollY);
  let seen = await short(async (x, y) => {
    const moves = [send("touchStart", x, y)];
    for (const step of [10, 20, 30]) {
      await page.waitForTimeout(10);
      moves.push(send("touchMove", x, y + step));
    }
    await Promise.all(moves);
    await page.waitForTimeout(150);
    await send("touchEnd");
  }, "cancel");
  assert.ok((await page.evaluate(() => scrollY)) < from, "the page scrolled");
  for (const what of ["press", "ripple", "ink"])
    assert.equal(seen.count(what), 0, `a finger that scrolls: no ${what}`);

  // A finger that stays: ink and ripple when the wait ends.
  seen = await gesture(async (x, y) => {
    await send("touchStart", x, y);
    await page.waitForTimeout(150);
    await send("touchEnd");
  });
  assert.ok(seen.at.press - seen.at.down >= 89, "the row waits");
  assert.ok(seen.at.press < seen.at.up, "the answer is there under the finger");
  assert.ok(seen.count("ink") > 0, "the row is ink under the finger");
  assert.equal(seen.count("ripple"), 5);
  assert.equal(seen.count("release"), 1);

  // A short tap: ink and ripple at the release, and the ink stays.
  seen = await short(async (x, y) => {
    const start = send("touchStart", x, y);
    await page.waitForTimeout(30);
    await Promise.all([start, send("touchEnd")]);
  }, "up");
  assert.ok(seen.at.press >= seen.at.up, "the answer is at the release");
  assert.ok(seen.count("ink") > 0, "the row is ink after the tap");
  assert.equal(seen.count("ripple"), 5);
  assert.ok(seen.at.release - seen.at.up >= 89, "the ink stays");

  // A pen that leaves the row before the wait ends.
  const pen = (type, x, y) =>
    session.send("Input.dispatchMouseEvent", {
      type,
      x,
      y,
      button: "left",
      buttons: type === "mouseReleased" ? 0 : 1,
      clickCount: 1,
      pointerType: "pen",
    });
  seen = await gesture(async (x, y) => {
    await Promise.all([
      pen("mousePressed", x, y),
      pen("mouseMoved", x, y + 70),
    ]);
    await page.waitForTimeout(150);
    await pen("mouseReleased", x, y + 70);
  });
  assert.equal(seen.count("down"), 1);
  for (const what of ["press", "ripple", "ink"])
    assert.equal(seen.count(what), 0, `a pen that leaves: no ${what}`);
  assert.equal((await shown(page)).name, HOME_NAME, "the title stays");
  await page.context().close();
}

/** A scroll down scatters the print. A scroll up stops at the top of the page,
 * and the print stands still there. */
async function scrollToTheTop() {
  const page = await device({ viewport: { width: 390, height: 844 } });
  assert.deepEqual(
    await page.evaluate(() =>
      [document.documentElement, document.body].map(
        (part) => getComputedStyle(part).overscrollBehaviorY,
      ),
    ),
    ["none", "none"],
  );
  // How far the strips stand from their place, at most, since the last look.
  await page.evaluate(() => {
    window.most = 0;
    // No glitch comes in the time of this test.
    Math.random = () => 0.999999;
    const { drawImage } = CanvasRenderingContext2D.prototype;
    CanvasRenderingContext2D.prototype.drawImage = function (...all) {
      if (all.length === 9)
        window.most = Math.max(window.most, Math.abs(all[6]));
      return drawImage.apply(this, all);
    };
  });
  await page.mouse.move(10, 10);
  await page.waitForSelector(".home-print.ready");
  const spread = async (from, to) => {
    // Two seconds bring the print to rest.
    await page.waitForTimeout(2_000);
    return page.evaluate(
      async ([from, to]) => {
        window.most = 0;
        for (let step = 1; step <= 10; step += 1) {
          scrollTo(0, from + ((to - from) * step) / 10);
          await new Promise(requestAnimationFrame);
        }
        for (let i = 0; i < 20; i += 1)
          await new Promise(requestAnimationFrame);
        return [scrollY, window.most];
      },
      [from, to],
    );
  };
  const [low, down] = await spread(0, 500);
  assert.ok(low > 100, "the page scrolls");
  assert.ok(down > 10, `a scroll down scatters the print: ${down} px`);
  const [top, up] = await spread(low, 0);
  assert.equal(top, 0);
  assert.ok(up < 3, `the print stands still on the way up: ${up} px`);
  await page.context().close();
}

/** A reader who asks for less motion: each answer is there, and none moves. */
async function lessMotion() {
  const page = await device({
    viewport: { width: 1360, height: 900 },
    reducedMotion: "reduce",
  });
  assert.deepEqual(await page.evaluate(() => window.arrival), []);
  const still = () => page.evaluate(() => document.getAnimations().length);
  await page.evaluate(() => {
    window.blinks = 0;
    new MutationObserver((changes) => {
      window.blinks += changes.filter(({ target }) =>
        target.matches(".home-cursor"),
      ).length;
    }).observe(document.body, { attributes: true, subtree: true });
  });
  await nextFrame(page, "pointerover");
  await row(page, "Stars").hover();
  assert.deepEqual((await frame(page)).name, "Stars");
  assert.equal(await still(), 0, "no wipe and no fade of the band");
  await nextFrame(page, "pointerdown");
  await page.mouse.down();
  const seen = await frame(page);
  assert.ok(seen.ink, "the row is ink");
  assert.deepEqual(seen.ripple, []);
  assert.equal(await still(), 0, "no Press");
  assert.equal(
    await row(page, "Stars")
      .locator(".home-face")
      .evaluate((face) => getComputedStyle(face).transform),
    "none",
  );
  await page.mouse.up();
  await page.waitForTimeout(2_000);
  assert.equal(await page.evaluate(() => window.blinks), 0, "a still cursor");
  assert.equal(await page.locator(".home-print.ready").count(), 0);
  await page.context().close();
}

try {
  browser = await chromium.launch({
    executablePath: await chromiumPath(),
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });
  for (const [width, height, intent] of [
    [1280, 900, "keyboard"],
    [390, 844, "move"],
    [844, 390, "press"],
  ]) {
    for (const colorScheme of ["light", "dark"]) {
      for (const reducedMotion of ["no-preference", "reduce"]) {
        const label = `${width}x${height}/${colorScheme}/${reducedMotion}`;
        const context = await browser.newContext({
          viewport: { width, height },
          colorScheme,
          reducedMotion,
        });
        const page = await context.newPage();
        const beacon = "https://static.cloudflareinsights.com/beacon.min.js";
        await page.route(beacon, (route) =>
          route.fulfill({ contentType: "text/javascript", body: "" }),
        );
        const errors = [],
          requests = [];
        page.on("pageerror", (error) => errors.push(error.message));
        page.on("console", (message) => {
          if (message.type() === "error") errors.push(message.text());
        });
        page.on("request", (request) => requests.push(request.url()));
        page.on("response", (response) => {
          if (response.status() >= 400)
            errors.push(`${response.status()} ${response.url()}`);
        });
        // Hold the real entry script while inspecting the server-rendered DOM.
        // Releasing it must hydrate those same nodes, without mounting afresh.
        let release;
        const held = new Promise((resolve) => {
          release = resolve;
        });
        await page.route(`${origin}/${entry}`, async (route) => {
          await held;
          await route.continue();
        });
        await page.goto(origin, { waitUntil: "commit" });
        const still = await page.waitForSelector(".portrait-still");
        await page.waitForFunction(
          () => document.querySelector(".portrait-still").naturalWidth > 0,
        );
        assert.equal(
          await page.locator(".home-clock").textContent(),
          "--:--:--",
        );
        release();
        await page.waitForLoadState("networkidle");
        await page.waitForFunction(
          () =>
            document.querySelector(".home-clock").textContent !== "--:--:--",
        );
        assert.ok(
          await still.evaluate(
            (node) => node === document.querySelector(".portrait-still"),
          ),
          "hydrate keeps server DOM",
        );
        const clock = await page.locator(".home-clock").textContent();
        await page.waitForFunction(
          (before) =>
            document.querySelector(".home-clock").textContent !== before,
          clock,
        );
        const loads = () =>
          requests.filter((url) => url === `${origin}/${engine}`).length;
        assert.equal(loads(), 0, "no portrait JS before intent");
        await page.evaluate(axe.source);
        await accessible(page, `${label}/initial`);
        if (intent === "keyboard") await page.keyboard.press("Tab");
        if (intent === "move") await page.mouse.move(10, 10);
        if (intent === "press") {
          await page.mouse.down();
          await page.mouse.up();
        }
        if (reducedMotion === "no-preference")
          await page.waitForSelector(".home-print.ready");
        await row(page, "Stars").focus();
        assert.match(
          (await shown(page)).note,
          width > 760 ? /Where the sky will be dark/ : /Semgrep/,
        );
        await accessible(page, `${label}/key-focus`);
        if (width > 760) {
          await page.locator(".home-writing .home-row").first().focus();
          assert.equal((await shown(page)).note, latestPosts(posts)[0].summary);
          await accessible(page, `${label}/post-focus`);
        }
        await page.getByRole("button", { name: /Switch to/ }).click();
        const next = colorScheme === "light" ? "dark" : "light";
        assert.equal(
          await page.evaluate(() => localStorage.getItem("td-theme")),
          next,
        );
        assert.equal(
          await page.locator("html").getAttribute("data-home-scheme"),
          next,
        );
        await accessible(page, `${label}/toggled`);
        assert.equal(
          loads(),
          reducedMotion === "reduce" ? 0 : 1,
          "one lazy load, none for reduced motion",
        );
        await page.reload({ waitUntil: "networkidle" });
        await page.waitForFunction(
          (saved) => document.documentElement.dataset.homeScheme === saved,
          next,
        );
        assert.deepEqual(errors, [], label);
        assert.ok(
          requests.every(
            (url) => url === beacon || url.startsWith(`${origin}/`),
          ),
          "no hub/API requests",
        );
        console.log(`ok ${label}`);
        await context.close();
      }
    }
  }
  for (const check of [
    noScroll,
    mouseAndKeys,
    touch,
    scrollToTheTop,
    lessMotion,
  ]) {
    await check();
    console.log(`ok ${check.name}`);
  }
  console.log(`Chromium ${browser.version()}: HOME-206 browser checks passed`);
} finally {
  await browser?.close();
  await new Promise((resolve) => server.httpServer.close(resolve));
  rmSync(scratch, { recursive: true, force: true });
}
