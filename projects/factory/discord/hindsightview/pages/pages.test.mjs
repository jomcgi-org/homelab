// Opens the pages of the real memory viewer in headless Chromium, with an
// invented store (fake.mjs). It measures each page with the house page check
// and writes its pictures at 390 px and 1360 px, light and dark.
// VIEWER is the program of the viewer.
import assert from "node:assert/strict";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../../../shared/design-system/check/browser.mjs";
import {
  checkUrl,
  faultLine,
} from "../../../../shared/design-system/check/check.mjs";
import {
  ALLOTMENTS,
  BEDS,
  EVENTS,
  GARDEN,
  KITCHEN,
  MARKET,
  POND,
  ROWING,
  startViewer,
} from "./fake.mjs";

const out = resolve(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "pictures");
mkdirSync(out, { recursive: true });

let browser;
let viewer;
before(async () => {
  viewer = await startViewer(resolve(process.env.VIEWER));
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  await viewer?.close();
});

/** Waits until the page shows these words. */
const shows = (page, words) =>
  page.getByText(words).filter({ visible: true }).first().waitFor();

/**
 * One page: its pictures, and no fault. `steps` brings the page to the state
 * of the picture. The browser logs each answer that is an error, so `fails`
 * says that the page asks for one.
 */
async function look(name, url, steps, { fails = false } = {}) {
  const { faults, screenshots } = await checkUrl(url, {
    browser,
    ready: steps,
    screenshots: true,
  });
  for (const { width, theme, png } of screenshots)
    writeFileSync(join(out, `${name}-${width}-${theme}.png`), png);
  assert.deepEqual(
    faults
      .filter((f) => !(fails && /^Failed to load resource/.test(f.value)))
      .map(faultLine),
    [],
  );
}

const member = (server = GARDEN) => `${viewer.member}/${server}/`;
const admin = () => `${viewer.admin}/admin/${GARDEN}/`;
const loaded = (page) => shows(page, /seed swap is on/);
const press = (page, name) => page.getByRole("button", { name }).click();
const readout = (page) => page.locator("#readout").innerText();
/** The rows of the memories, or of the answers to a question. */
const memoryRows = (page) => page.locator(".row > details:visible");
const rows = (page) => memoryRows(page).count();
const openRow = (page, n) => memoryRows(page).nth(n).locator("summary").click();
/** The kit writes the state of a part here, and the reason of a failure. */
const partState = (page, part) =>
  page.locator(`[data-part="${part}"] .load`).innerText();
const failure = (page, part) => page.locator(`[data-part="${part}"] .fail`);
const activeRow = (page) =>
  page.evaluate(() =>
    [...document.querySelectorAll(".row > details > summary")].indexOf(
      document.activeElement,
    ),
  );

/** Runs these steps while the store fails for these requests. */
async function withStore(fault, steps) {
  viewer.faults.store = fault;
  try {
    return await steps();
  } finally {
    viewer.faults.store = () => false;
  }
}

/** A page of its own, for a test of what the page does. */
async function visit(t, url, { change, before, ...options } = {}) {
  const context = await browser.newContext(options);
  t.after(() => context.close());
  const page = await context.newPage();
  await before?.(page);
  const asked = [];
  await page.route("**/api/**", async (route) => {
    const address = new URL(route.request().url());
    asked.push(address);
    if (!change || !(await change(address, route))) await route.continue();
  });
  await page.goto(url);
  return { page, asked };
}

test("the style has the values of the house", () => {
  const css = readFileSync(
    new URL("../static/app.css", import.meta.url),
    "utf8",
  );
  const own = css.replace(/^\/\* kit-block:begin[^]*kit-block:end \*\/$/m, "");
  assert.notEqual(own, css);
  assert.doesNotMatch(own, /#[\da-f]{3,8}\b|\b(?:rgb|hsl|oklch)a?\(/i);
  assert.doesNotMatch(own, /url\(|outline: none/);
  // The policy of the pages permits an image from a file, and no data image.
  const images = [...css.matchAll(/url\(([^)]*)\)/g)].map(([, at]) => at);
  assert.ok(images.length);
  for (const at of images) assert.match(at, /^"mark-[a-z]+\.svg"$/);
});

test("the root page", async () => {
  await look("root-member", `${viewer.member}/`, (page) =>
    shows(page, /Last change 24 December/),
  );
  await look("root-admin", `${viewer.admin}/`);
  await look("root-nobody", `${viewer.nobody}/`);
});

test("a server page", async () => {
  await look("server-member", member(), async (page) => {
    await loaded(page);
    await shows(page, /239 memories from 4 channels and threads/);
  });
  await look("server-admin", admin(), async (page) => {
    await loaded(page);
    await openRow(page, 1);
    await shows(page, "document_id");
    await shows(page, /^Stored$/);
  });
});

test("a member reads no word and no field of the store", async (t) => {
  const { page } = await visit(t, member());
  const words =
    /bank|entit|ingested|allowlisted|authentik|document_id|\btags\b/i;
  const reads = async (sign) => {
    await shows(page, sign);
    assert.doesNotMatch(await page.locator("html").innerText(), words);
  };
  await reads(/seed swap is on/);
  for (const n of [1, 2, 3]) await openRow(page, n);
  await reads("Bosun put this together from more than one memory.");
  await reads("Something that Bosun itself said or did.");
  for (const n of [1, 2, 3]) {
    const facts = memoryRows(page).nth(n).locator("dt");
    assert.deepEqual(await facts.allInnerTexts(), ["Where", "Kind"]);
  }
  await page.getByRole("tab", { name: "Days" }).click();
  await reads(/^24 Dec( 2026)?$/);
  await press(page, "Try a question");
  await reads(/Bosun looks up memories/);
  assert.equal(await page.getByRole("tab", { name: "Names" }).count(), 0);
});

test("a search", async () => {
  await look("search", member(), async (page) => {
    await loaded(page);
    await page.locator("#q").fill("tomatoes");
    await shows(page, "2 memories with “tomatoes”.");
  });
  await look("search-empty", member(), async (page) => {
    await loaded(page);
    await page.locator("#q").fill("lanterns");
    await shows(page, "Clear the search");
  });
});

test("days and names", async () => {
  // The check of a page keeps the address, so it opens the one of the view.
  await look("days-member", `${member()}?view=days`, async (page) => {
    await shows(page, "Saved on request");
  });
  await look("names-admin", `${admin()}?view=names`, async (page) => {
    await shows(page, "41 mentions");
  });
});

test("the question tool", async () => {
  await look("question", member(), async (page) => {
    await loaded(page);
    await press(page, "Try a question");
    await page.locator("#q").fill("Which tomatoes did well?");
    await press(page, "Run");
    await shows(page, "2 memories for “Which tomatoes did well?”.");
  });
});

test("the channel choice says how much it read", async (t) => {
  await look(
    "channel-further",
    `${member()}?channel=${EVENTS}`,
    async (page) => {
      await shows(
        page,
        /^\d+ from #events, in the first 200 of 239 memories\.$/,
      );
    },
  );

  // The only memory of this channel is row 201.
  const { page } = await visit(t, member());
  await loaded(page);
  await page.locator("#channel-select").selectOption(POND);
  await shows(page, "None from #pond in the first 200 of 239 memories.");
  assert.doesNotMatch(await page.locator("body").innerText(), /No memories/);
  await press(page, "Look further");
  await shows(page, "1 memory from #pond.");
  assert.equal(await readout(page), "1 memory from #pond.");
  assert.equal(await rows(page), 1);
  assert.equal(await page.locator("#further").isVisible(), false);
});

test("a page without every channel says so after a channel choice", async (t) => {
  const { page } = await visit(t, `${viewer.market}/${MARKET}/`);
  await shows(page, "The first stall sells bread.");
  // The lists read 400 channels, and a question reads all 401.
  await press(page, "Try a question");
  await page.locator("#q").fill("Who sells lanterns?");
  await press(page, "Run");
  await shows(page, "The last stall sells lanterns.");
  await page.locator("#channel-select").selectOption({ label: "#stall-401" });
  assert.equal(await rows(page), 1);
  await page.locator("#q").fill("");
  await page.getByRole("button", { name: "Search", exact: true }).click();
  await shows(page, /^No memories from #stall-401\./);
  assert.equal(
    await readout(page),
    "No memories from #stall-401. The lists do not have every channel of this server.",
  );
});

test("a name without an id shows only its memories", async (t) => {
  const { page, asked } = await visit(t, admin());
  const reads = () =>
    asked
      .filter((address) => address.pathname.endsWith("/memories"))
      .map(({ searchParams: q }) => [
        q.get("limit"),
        q.get("offset"),
        q.get("entity_id"),
      ]);
  const named = memoryRows(page).filter({
    has: page.locator("button", { hasText: /^greenhouse$/ }),
  });
  await loaded(page);
  // The list of names does not have this name.
  await openRow(page, 3);
  await press(page, "greenhouse");
  await shows(
    page,
    "1 with the name “greenhouse”, in the first 200 of 240 memories.",
  );
  assert.deepEqual([await rows(page), await named.count()], [1, 1]);
  await press(page, "Look further");
  await shows(page, "2 memories with the name “greenhouse”.");
  assert.deepEqual([await rows(page), await named.count()], [2, 2]);
  assert.equal(await page.locator("#further").isVisible(), false);
  assert.deepEqual(reads(), [
    ["50", "0", null],
    ["200", "0", null],
    ["200", "200", null],
  ]);

  // The store finds a name that has an id.
  await page.getByRole("tab", { name: "Names" }).click();
  await page.getByRole("link", { name: "Ravi" }).click();
  await shows(page, "1 memory with the name “Ravi”.");
  assert.deepEqual(reads().at(-1), ["50", "0", "name-1"]);
});

test("the next read starts after the rows that the store read", async (t) => {
  // The viewer drops a row that a member must not see.
  const { page, asked } = await visit(t, member(), {
    async change(address, route) {
      if (!address.pathname.endsWith("/memories")) return false;
      const response = await route.fetch();
      const answer = await response.json();
      answer.items.pop();
      await route.fulfill({ response, json: answer });
      return true;
    },
  });
  await loaded(page);
  await press(page, "Show 50 more");
  await shows(page, "98 of 239.");
  const starts = asked
    .filter((address) => address.pathname.endsWith("/memories"))
    .map((address) => address.searchParams.get("offset"));
  assert.deepEqual(starts, ["0", "50"]);
});

test("the store fails", () =>
  withStore(
    (path) => path.endsWith("/list"),
    () =>
      look(
        "failed-store",
        member(),
        async (page) => {
          await shows(page, /^The source has a fault\.$/);
          await shows(page, /^The count did not load\./);
        },
        { fails: true },
      ),
  ));

test("the store does not answer in time", async () => {
  await look("failed-timeout", member(), async (page) => {
    await loaded(page);
    await page.clock.install();
    await withStore(
      () => "hang",
      async () => {
        await page.locator("#q").fill("tomatoes");
        await page.clock.runFor(700);
        await shows(page, "Loading");
        await page.clock.runFor(13_600);
        assert.equal(await partState(page, "memories"), "Loading");
        await page.clock.runFor(1_000);
        await shows(page, "The source did not answer in time.");
      },
    );
  });
});

test("a question has a longer time for its answer", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  await page.clock.install();
  await press(page, "Try a question");
  await page.locator("#q").fill("Which tomatoes did well?");
  await withStore(
    () => "hang",
    async () => {
      await press(page, "Run");
      await page.clock.runFor(400);
      await shows(page, "Loading");
      await page.clock.runFor(33_600);
      assert.equal(await partState(page, "answers"), "Loading");
      await page.clock.runFor(1_000);
      await shows(page, "The source did not answer in time.");
    },
  );
});

test("the device is offline", async () => {
  await look(
    "failed-offline",
    member(),
    async (page) => {
      await loaded(page);
      await page.context().setOffline(true);
      await page.locator("#q").fill("tomatoes");
      await shows(page, "This device is offline.");
    },
    { fails: true },
  );
});

test("the sign-in ended", async (t) => {
  const steps = async (page) => {
    await loaded(page);
    viewer.faults.signedOut = true;
    try {
      await page.getByRole("button", { name: "Show 50 more" }).click();
      await shows(page, "Your sign-in ended.");
      await page.getByRole("button", { name: "Load the page again" }).waitFor();
    } finally {
      viewer.faults.signedOut = false;
    }
    assert.equal(await rows(page), 50);
  };
  await look("failed-sign-in", member(), steps);

  const { page } = await visit(t, member());
  await page.evaluate(() => (globalThis.first = true));
  await steps(page);
  // The page does not load itself again. The button does it.
  assert.equal(await page.evaluate(() => globalThis.first), true);
  await press(page, "Load the page again");
  await page.waitForFunction(() => !globalThis.first);
  await loaded(page);
});

test("the open channels are not known", () =>
  look(
    "failed-channels",
    member(ALLOTMENTS),
    async (page) => {
      await shows(page, /does not know which channels are open/);
      assert.equal(await page.locator("#lists").isVisible(), false);
    },
    { fails: true },
  ));

test("too many questions", async () => {
  await look(
    "failed-questions",
    member(ROWING),
    async (page) => {
      await press(page, "Try a question");
      await page.locator("#q").fill("When does the training start?");
      const run = page.getByRole("button", { name: "Run" });
      const full = page.getByText(/Try again in \d+ seconds?\.$/);
      const found = page.locator("#readout", { hasText: "for “When" });
      for (let n = 0; n < 9 && !(await full.isVisible()); n++) {
        await run.click();
        await found.or(full).first().waitFor();
      }
      await full.waitFor();
      assert.equal(await run.isDisabled(), true);
    },
    { fails: true },
  );
});

test("a question can go again after the seconds of the limit", async (t) => {
  let limited = true;
  const { page } = await visit(t, member(), {
    async change(address, route) {
      if (!limited || !address.pathname.endsWith("/recall")) return false;
      await route.fulfill({
        status: 429,
        headers: { "retry-after": "7" },
        json: {},
      });
      return true;
    },
  });
  await loaded(page);
  await page.clock.install();
  await press(page, "Try a question");
  await page.locator("#q").fill("Which tomatoes did well?");
  await press(page, "Run");
  await shows(
    page,
    "Too many questions on this server. Try again in 7 seconds.",
  );
  const run = page.getByRole("button", { name: "Run" });
  assert.equal(await run.isDisabled(), true);
  limited = false;
  await page.clock.runFor(7_000);
  await shows(page, /You can ask again now\.$/);
  await run.click();
  await shows(page, "2 memories for “Which tomatoes did well?”.");
});

test("a failed read of more rows keeps the rows", async () => {
  await look(
    "failed-more",
    member(),
    async (page) => {
      await loaded(page);
      await withStore(
        (path) => path.endsWith("/list"),
        async () => {
          await press(page, "Show 50 more");
          await shows(
            page,
            /^The next 50 did not load\. The source has a fault\.$/,
          );
          await page.getByRole("button", { name: "Try again" }).waitFor();
        },
      );
      assert.equal(await rows(page), 50);
    },
    { fails: true },
  );
});

test("a read can start again after a failure", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  await withStore(
    (path) => path.endsWith("/list"),
    async () => {
      await press(page, "Show 50 more");
      await shows(page, /The next 50 did not load/);
    },
  );
  await press(page, "Try again");
  await shows(page, "100 of 239.");
  assert.equal(await rows(page), 100);
});

test("a new try does not send a question that is not in view", async (t) => {
  const { page, asked } = await visit(t, member());
  const count = (list) =>
    asked.filter((address) => address.pathname.endsWith(list)).length;
  await loaded(page);
  await withStore(
    (path) => /\/(recall|documents)$/.test(path),
    async () => {
      await press(page, "Try a question");
      await page.locator("#q").fill("Which tomatoes did well?");
      await press(page, "Run");
      const words = "The source has a fault.";
      await failure(page, "answers").getByText(words).waitFor();
      // A search in the days would hide their rows.
      await page.locator("#q").fill("");
      await page.getByRole("tab", { name: "Days" }).click();
      await failure(page, "days").getByText(words).waitFor();
    },
  );
  assert.deepEqual([count("/recall"), count("/documents")], [1, 1]);
  await press(page, "Try again");
  await shows(page, "Saved on request");
  assert.deepEqual([count("/recall"), count("/documents")], [1, 2]);
  await page.getByRole("tab", { name: "Memories" }).click();
  assert.equal(await page.locator("#notice").innerText(), "");
  assert.equal(await page.locator(".fail").count(), 0);
});

test("an older question does not replace a newer one", async (t) => {
  let release;
  const held = new Promise((done) => (release = done));
  const { page } = await visit(t, member(), {
    async change(address, route) {
      if (address.searchParams.get("q") !== "pond") return false;
      await held;
      await route.continue();
      return true;
    },
  });
  await loaded(page);
  await page.locator("#q").fill("pond");
  await shows(page, "Loading");
  await page.locator("#q").fill("tomatoes");
  await shows(page, "2 memories with “tomatoes”.");
  const late = page.waitForResponse((response) =>
    response.url().includes("q=pond"),
  );
  release();
  await (await late).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await readout(page), "2 memories with “tomatoes”.");
  assert.equal(await rows(page), 2);
});

test("a memory of 600 letters stands whole in its row", () =>
  look("long-memory", member(ROWING), (page) =>
    shows(page, /^The blue boat .* behind the oars\.$/),
  ));

test("a row says its day, its words, its channel and its kind", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  const texts = (part) =>
    memoryRows(page)
      .locator(part)
      .evaluateAll((all) => all.slice(0, 4).map((one) => one.textContent));
  assert.deepEqual(
    (await texts(".row-tag")).map((day) => day.replace(/ 2026$/, "")),
    ["24 Dec", "23 Dec", "22 Dec", "19 Dec"],
  );
  assert.deepEqual(await texts(".row-facts"), [
    "#events",
    "#garden · Saved on request",
    "#events / Seed swap table · By Bosun",
    "#garden · Summary",
  ]);
  assert.equal(
    (await texts(".row-title"))[2],
    "Bosun gave Ravi the list of the seeds that nobody took last year.",
  );
});

test("a phone shows the field and a row, and keeps the field in view", async (t) => {
  const phone = { viewport: { width: 390, height: 844 }, hasTouch: true };
  const box = (page, part) =>
    page
      .locator(part)
      .first()
      .evaluate((one) => {
        const { top, bottom, height } = one.getBoundingClientRect();
        return { top, bottom, height };
      });
  const stays = async (page) => {
    await page.evaluate(() => scrollTo(0, 1500));
    const { top, height } = await box(page, ".find");
    assert.equal(top, 0);
    assert.ok(height <= 120, `${height} px`);
  };
  const { page } = await visit(t, member(), phone);
  await loaded(page);
  await shows(page, "239 memories.");
  assert.ok((await box(page, "#q")).bottom <= 844);
  assert.ok((await box(page, ".row > details")).bottom <= 844);
  await stays(page);

  // A name without an id brings each button that can stand there.
  const { page: more } = await visit(t, admin(), phone);
  await loaded(more);
  await openRow(more, 3);
  await press(more, "greenhouse");
  await shows(more, /^1 with the name “greenhouse”/);
  for (const name of ["Look further", "All memories"])
    assert.ok(await more.getByRole("button", { name }).isVisible());
  // One row gives nothing to scroll.
  assert.ok((await box(more, ".find")).height <= 120);
});

test("the browser refuses nothing of a page", async (t) => {
  for (const url of [member(), admin()]) {
    const faults = [];
    let file;
    const { page } = await visit(t, url, {
      async before(page) {
        // The resource timings of the browser do not always have this file.
        file = page.waitForResponse(/\/mark-chevron\.svg$/);
        page.on("pageerror", (error) => faults.push(error.message));
        page.on("console", (message) => {
          if (message.type() === "error") faults.push(message.text());
        });
        await page.addInitScript(() =>
          document.addEventListener("securitypolicyviolation", (event) =>
            console.error(event.effectiveDirective, event.blockedURI),
          ),
        );
      },
    });
    await loaded(page);
    await openRow(page, 0);
    await page.getByRole("tab", { name: "Days" }).click();
    await shows(page, "Saved on request");
    await page.getByRole("tab", { name: "Memories" }).click();
    const chevron = memoryRows(page).first().locator(".chev");
    const { width, image } = await chevron.evaluate((one) => ({
      width: one.getBoundingClientRect().width,
      image: /url\("([^"]+)"\)/.exec(getComputedStyle(one).maskImage)[1],
    }));
    assert.ok(width > 0);
    assert.equal(image, `${url}_static/mark-chevron.svg`);
    assert.equal((await file).status(), 200);
    assert.deepEqual(faults, []);
  }
});

test("the keys open the lists and a row", async (t) => {
  const { page } = await visit(t, admin());
  await loaded(page);
  const views = { Memories: "memories", Names: "names", Days: "days" };
  const open = async (name) => {
    const tab = page.getByRole("tab", { name, selected: true });
    assert.equal(
      await tab.evaluate((one) => one === document.activeElement),
      true,
    );
    assert.deepEqual(
      await page
        .locator('[role="tab"]')
        .evaluateAll((all) => all.map((one) => one.tabIndex).sort()),
      [-1, -1, 0],
    );
    const view = `view-${views[name]}`;
    assert.equal(await tab.getAttribute("aria-controls"), view);
    assert.deepEqual(
      await page
        .locator('[role="tabpanel"]:visible')
        .evaluateAll((all) => all.map((one) => one.id)),
      [view],
    );
  };
  await page.getByRole("tab", { name: "Memories" }).focus();
  for (const [key, name] of [
    ["ArrowRight", "Names"],
    ["ArrowRight", "Days"],
    ["ArrowRight", "Memories"],
    ["ArrowLeft", "Days"],
    ["Home", "Memories"],
    ["End", "Days"],
    ["Home", "Memories"],
  ]) {
    await page.keyboard.press(key);
    await open(name);
  }

  await memoryRows(page).nth(1).locator("summary").focus();
  for (const isOpen of [true, false]) {
    await page.keyboard.press("Enter");
    // A row closes at the end of its move.
    await page.waitForFunction(
      (isOpen) => document.activeElement.parentElement.open === isOpen,
      isOpen,
    );
    assert.equal(await activeRow(page), 1);
  }
});

test("a row and a tab move, and reduced motion stops each move", async (t) => {
  /** What moves for each input, and the words of the page at the end. */
  const moves = async (reducedMotion) => {
    const { page } = await visit(t, member(), {
      reducedMotion,
      before: (page) =>
        page.addInitScript(() => {
          globalThis.moved = [];
          const { animate } = Element.prototype;
          Element.prototype.animate = function (...all) {
            moved.push(this.closest(".rows") ? "row" : "page");
            return animate.apply(this, all);
          };
        }),
    });
    await loaded(page);
    await shows(page, "239 memories.");
    const during = async (steps) => {
      await page.evaluate(() => void (moved.length = 0));
      await steps();
      return page.evaluate(() => [
        ...new Set(moved),
        ...(document.getAnimations().length ? ["running"] : []),
      ]);
    };
    const seen = {
      row: await during(() => openRow(page, 1)),
      tab: await during(async () => {
        await page.getByRole("tab", { name: "Days" }).click();
        await shows(page, "Saved on request");
        await page.getByRole("tab", { name: "Memories" }).click();
      }),
      more: await during(async () => {
        await press(page, "Show 50 more");
        await shows(page, "100 of 239.");
      }),
      search: await during(async () => {
        await page.locator("#q").fill("tomatoes");
        await shows(page, "2 memories with “tomatoes”.");
      }),
    };
    return { seen, words: await page.locator("body").innerText() };
  };
  const full = await moves("no-preference");
  const calm = await moves("reduce");
  assert.ok(full.seen.row.includes("row"));
  assert.ok(full.seen.tab.includes("page"));
  // New rows and the results of a search stand at once.
  assert.ok(!full.seen.more.includes("row"));
  assert.ok(!full.seen.search.includes("row"));
  assert.deepEqual(calm.seen, { row: [], tab: [], more: [], search: [] });
  assert.equal(calm.words, full.words);
});

test("the focus goes to the first new row", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  await press(page, "Show 50 more");
  await shows(page, "100 of 239.");
  await page.waitForFunction(() => document.activeElement.matches("summary"));
  assert.equal(await activeRow(page), 50);
});

test("an empty list has the button that helps", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  await page.locator("#q").fill("lanterns");
  await shows(page, "No memories with “lanterns”.");
  await press(page, "Clear the search");
  await shows(page, "239 memories.");
  assert.equal(await page.locator("#q").inputValue(), "");
  assert.equal(await rows(page), 50);

  await page.locator("#kind-select").selectOption("experience");
  await page.locator("#channel-select").selectOption(POND);
  await shows(page, "No memories by Bosun from #pond.");
  await press(page, "All channels");
  await shows(page, /^\d+ memories by Bosun\.$/);
  assert.equal(await page.locator("#channel-select").inputValue(), "all");
});

test("the kinds have the numbers of the store", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  await shows(page, /^239 memories from/);
  const kinds = page.locator("#kind-select option");
  const words = (await kinds.allTextContents()).join(", ");
  const [, ...numbers] =
    /^All \(239\), Facts \((\d+)\), By Bosun \((\d+)\), Summaries \((\d+)\)$/.exec(
      words,
    ) ?? [];
  assert.equal(
    numbers.reduce((sum, one) => sum + Number(one), 0),
    239,
    words,
  );
  await page.locator("#kind-select").selectOption("world");
  await shows(page, `${numbers[0]} facts.`);
});

test("one button removes the day and the name", async (t) => {
  const { page } = await visit(t, admin());
  await loaded(page);
  const all = page.getByRole("button", { name: "All memories" });
  assert.equal(await all.isVisible(), false);
  await openRow(page, 2);
  await press(page, "Ravi");
  await shows(page, "1 memory with the name “Ravi”.");
  await openRow(page, 0);
  await press(page, "Show this day");
  await shows(
    page,
    /^1 memory with the name “Ravi” from #events \/ Seed swap table on 22 December( 2026)?\.$/,
  );
  await all.click();
  await shows(page, "240 memories.");
  assert.equal(await all.isVisible(), false);
  assert.equal(await rows(page), 50);
});

test("a new try reads only its part", async (t) => {
  const { page, asked } = await visit(t, "about:blank");
  await withStore(
    (path) => path.endsWith("/stats"),
    async () => {
      await page.goto(admin());
      await shows(page, "The count did not load.");
      await loaded(page);
    },
  );
  await press(page, "Try again");
  await shows(page, "240 memories from all channels.");
  assert.deepEqual(
    asked.map(({ pathname }) => pathname.split("/").at(-1)).sort(),
    ["entities", "memories", "stats", "stats"],
  );
});

test("a list that loads", () =>
  look("loading", member(), async (page) => {
    await loaded(page);
    await withStore(
      () => "hang",
      async () => {
        await page.locator("#q").fill("seeds");
        await shows(page, "Loading");
      },
    );
  }));

test("a list says its age after one hour", async (t) => {
  const { page } = await visit(t, member(), {
    before: (page) => page.clock.install(),
  });
  await loaded(page);
  await page.clock.fastForward("59:00");
  assert.equal(await partState(page, "memories"), "");
  await page.clock.fastForward("02:00");
  assert.match(await partState(page, "memories"), /^1 h old/);
});

/** The query of the address, and the place of the focus and of the list. */
const query = (page) => page.evaluate(() => location.search);
const placeOf = (page) =>
  page.evaluate(() => {
    const rows = [...document.querySelectorAll(".row")].filter(
      (row) => row.getClientRects().length,
    );
    return {
      rows: rows.length,
      open: rows.flatMap((row, i) => (row.querySelector("[open]") ? [i] : [])),
      focus: rows.indexOf(document.activeElement.closest(".row")),
      scroll: scrollY,
    };
  });
/** Presses this button of row `n`, and gives the place of that moment. */
async function pressIn(page, n, name, role = "button") {
  await page.evaluate(() =>
    addEventListener("click", () => (globalThis.pressedAt = scrollY), {
      capture: true,
      once: true,
    }),
  );
  const { rows, open } = await placeOf(page);
  await page.locator(".row:visible").nth(n).getByRole(role, { name }).click();
  const scroll = await page.evaluate(() => globalThis.pressedAt);
  return { rows, open, focus: n, scroll };
}

test("a reload keeps the place and the words of a search", async (t) => {
  const { page } = await visit(t, member());
  await loaded(page);
  await page.locator("#kind-select").selectOption("observation");
  await page.locator("#channel-select").selectOption(BEDS);
  await page.locator("#q").fill("free");
  await shows(page, /^\d+ summar(y|ies) from #garden with “free”\.$/);
  const line = await readout(page);
  const count = await rows(page);
  for (const again of [false, true]) {
    if (again) await page.reload();
    await shows(page, line);
    assert.equal(await rows(page), count);
    assert.equal(await query(page), `?channel=${BEDS}&kind=summary`);
    assert.deepEqual(
      await page
        .locator("#channel-select, #kind-select, #q")
        .evaluateAll((all) => all.map((one) => one.value)),
      [BEDS, "observation", "free"],
    );
  }

  // A day, and a longer list than a load shows.
  await page.goto(`${member()}?view=days`);
  await shows(page, "Saved on request");
  await press(page, "Show 50 more");
  await shows(page, "100 of 122.");
  await page.reload();
  await shows(page, "50 of 122.");
  assert.equal((await placeOf(page)).rows, 50);
  assert.equal(await query(page), "?view=days");
  await pressIn(page, 0, "#events", "link");
  await shows(page, /^1 memory from #events on 24 December( 2026)?\.$/);
  const day = await query(page);
  assert.match(day, /^\?day=discord%3A\d+%3A2026-12-24$/);
  await page.reload();
  await shows(page, /^1 memory from #events on 24 December( 2026)?\.$/);
  assert.equal(await query(page), day);
  // The page has no rows of this entry now, so it reads them.
  await page.goBack();
  await shows(page, "50 of 122.");
  assert.equal(await query(page), "?view=days");
});

test("Back and Forward show the same rows and ask for nothing", async (t) => {
  const { page, asked } = await visit(t, member());
  await loaded(page);
  await shows(page, "239 memories.");
  await press(page, "Show 50 more");
  await shows(page, "100 of 239.");
  await openRow(page, 3);
  await openRow(page, 70);

  const memory = await pressIn(page, 70, "Show this day");
  await shows(page, /^\d+ memor(y|ies) from #\w+ on /);
  const line = await readout(page);
  let count = asked.length;
  await page.goBack();
  await shows(page, "100 of 239.");
  assert.deepEqual(memory.open, [3, 70]);
  assert.ok(memory.scroll > 0);
  assert.deepEqual(await placeOf(page), memory);
  assert.equal(await activeRow(page), 70);
  assert.equal(await readout(page), "239 memories.");
  await page.goForward();
  await shows(page, line);
  assert.equal(asked.length, count);

  await page.getByRole("tab", { name: "Days" }).click();
  await shows(page, "50 of 122.");
  await press(page, "Show 50 more");
  await shows(page, "100 of 122.");
  const day = await pressIn(page, 60, /#/, "link");
  await shows(page, /^\d+ memor(y|ies) from #\w+ on /);
  const other = await readout(page);
  count = asked.length;
  await page.goBack();
  await shows(page, "100 of 122.");
  assert.ok(day.scroll > 0);
  assert.equal(day.rows, 100);
  assert.deepEqual(await placeOf(page), day);
  await page.goForward();
  await shows(page, other);
  // Each entry from the first one on.
  for (const words of ["100 of 122.", line, "239 memories."]) {
    await page.goBack();
    await shows(page, words);
  }
  assert.deepEqual(await placeOf(page), memory);
  assert.equal(asked.length, count);
});

test("only a tab, a day, a name and all memories add an entry", async (t) => {
  const { page } = await visit(t, admin());
  await loaded(page);
  let length = await page.evaluate(() => history.length);
  const adds = async (more, steps) => {
    await steps();
    const now = await page.evaluate(() => history.length);
    assert.equal(now - length, more, String(steps));
    length = now;
  };
  await adds(0, async () => {
    await page.locator("#q").pressSequentially("tomatoes", { delay: 60 });
    await shows(page, "2 memories with “tomatoes”.");
    assert.equal(await page.evaluate(() => history.state.q), "tomatoes");
  });
  await adds(0, async () => {
    await page.locator("#q").fill("lanterns");
    await press(page, "Clear the search");
    await shows(page, "240 memories.");
    assert.equal(await page.evaluate(() => history.state.q), undefined);
  });
  await adds(0, async () => {
    await page.locator("#kind-select").selectOption("world");
    await shows(page, /^\d+ facts\.$/);
    assert.equal(await query(page), "?kind=fact");
    await page.locator("#kind-select").selectOption("all");
    await shows(page, "240 memories.");
  });
  await adds(1, async () => {
    await page.getByRole("tab", { name: "Days" }).click();
    await shows(page, "Saved on request");
  });
  await adds(0, () => page.getByRole("tab", { name: "Days" }).click());
  await adds(1, async () => {
    await pressIn(page, 0, "#events", "link");
    await shows(page, /^1 memory from #events on /);
  });
  const all = async () => {
    await press(page, "All memories");
    await shows(page, "240 memories.");
    assert.equal(await query(page), "");
  };
  await adds(1, all);
  await adds(1, async () => {
    await openRow(page, 2);
    await press(page, "Ravi");
    await shows(page, "1 memory with the name “Ravi”.");
    assert.equal(await query(page), "?name=name-1");
  });
  await adds(1, all);
  await adds(1, async () => {
    // This name has no id, so its text is in the entry.
    await openRow(page, 3);
    await press(page, "greenhouse");
    await shows(page, /^1 with the name “greenhouse”/);
    assert.equal(await query(page), "");
  });
  await page.reload();
  await shows(page, /^1 with the name “greenhouse”/);
});

test("no address has a word, and nothing keeps a question", async (t) => {
  const loads = [];
  const { page } = await visit(t, admin(), {
    before: (page) =>
      page.on("request", (request) => {
        if (request.isNavigationRequest()) loads.push(request.url());
      }),
  });
  const check = async () => {
    const { href, state } = await page.evaluate(() => ({
      href: decodeURIComponent(location.href),
      state: history.state,
    }));
    assert.doesNotMatch(href, /compost|which|tomato|well|ravi|\bann\b/i);
    const { n, q = "", name = "", ...rest } = state;
    assert.ok(Number.isInteger(n));
    assert.match(q, /^(compost)?$/);
    assert.match(name, /^(Ann|Ravi)?$/);
    assert.deepEqual(rest, {});
  };
  const step = async (steps, words) => {
    await steps();
    await check();
    await shows(page, words);
    await check();
  };
  const tab = (name) => () => page.getByRole("tab", { name }).click();
  const ask = async () => {
    await press(page, "Try a question");
    await page.locator("#q").fill("");
    await page.locator("#q").pressSequentially("Which tomatoes did well?");
    // The timer of a search has 250 ms.
    await page.waitForTimeout(300);
    await check();
    await press(page, "Run");
  };
  const answers = "2 memories for “Which tomatoes did well?”.";
  await step(() => {}, /seed swap is on/);
  await step(() => page.locator("#q").fill("compost"), /with “compost”\.$/);
  await step(ask, answers);
  await step(
    () => page.locator("#kind-select").selectOption("world"),
    /for “Which tomatoes did well\?”/,
  );
  await step(tab("Days"), "Days");
  await step(() => page.goBack(), /facts with “compost”\.$/);
  await step(ask, /for “Which tomatoes did well\?”/);
  await step(
    () => page.getByRole("button", { name: "Search", exact: true }).click(),
    /facts with “compost”\.$/,
  );
  await step(() => page.locator("#q").fill(""), /^\d+ facts\.$/);
  await step(
    () => page.locator("#kind-select").selectOption("all"),
    "240 memories.",
  );
  await step(ask, answers);
  await step(async () => {
    await openRow(page, 0);
    await press(page, "Ann");
  }, "1 memory with the name “Ann”.");
  assert.equal(await page.locator("#q").inputValue(), "");
  await step(() => page.goBack(), "240 memories.");
  await step(async () => {
    await openRow(page, 2);
    await press(page, "Ravi");
  }, "1 memory with the name “Ravi”.");
  await step(async () => {
    await openRow(page, 0);
    await press(page, "Show this day");
  }, /^1 memory with the name “Ravi” from /);

  assert.deepEqual(
    await page.evaluate(() => [
      localStorage.length,
      sessionStorage.length,
      document.cookie,
      window.name,
    ]),
    [0, 0, "", ""],
  );
  assert.deepEqual(loads, [admin()]);
});

test("a member has no address with a name", async (t) => {
  for (const wrong of ["?name=name-1", "?view=names", "?view=names&name=x"]) {
    const { page, asked } = await visit(t, member() + wrong);
    await loaded(page);
    await shows(page, "239 memories.");
    assert.equal(await query(page), "");
    assert.equal(await page.evaluate(() => history.state.name), undefined);
    const reads = asked.map(({ pathname, search }) => pathname + search);
    assert.doesNotMatch(reads.join(), /entit|name/);
  }
});

test("a wrong value in the address shows the plain list", async (t) => {
  for (const wrong of [
    "view=weeks",
    "view=memories",
    "channel=garden",
    "channel=999999999999999999",
    "kind=world",
    "day=yesterday",
    `day=discord:${BEDS}`,
    "name=name-99",
    "name=name-99&day=x&kind=all&channel=999999999999999999&view=0&more=1",
  ]) {
    const { page, asked } = await visit(t, `${admin()}?${wrong}`);
    await loaded(page);
    await shows(page, "240 memories.");
    assert.equal(await query(page), "", wrong);
    assert.equal(await rows(page), 50);
    assert.equal(await page.locator(".fail, .callout").count(), 0);
    // The page asks for what the plain list asks for.
    assert.deepEqual(
      asked
        .map(({ pathname, search }) => pathname.split("/").at(-1) + search)
        .sort(),
      ["entities?limit=100&offset=0", "memories?limit=50&offset=0", "stats"],
    );
  }

  // This page does not have every channel, so it keeps the value.
  const kept = "?channel=123456789012345678";
  const { page } = await visit(t, `${viewer.market}/${MARKET}/${kept}`);
  await shows(page, /^No memories from Channel …5678\./);
  assert.equal(await query(page), kept);
});

test("a copied address shows its day and its name", async (t) => {
  const { page } = await visit(t, admin());
  await loaded(page);
  await openRow(page, 0);
  await press(page, "Show this day");
  const words = /^1 memory from #events on 24 December( 2026)?\.$/;
  await shows(page, words);
  const { page: day } = await visit(t, page.url());
  await shows(day, words);
  assert.equal(day.url(), page.url());

  const { page: name, asked } = await visit(t, `${admin()}?name=name-1`);
  await shows(name, "1 memory with the name “Ravi”.");
  assert.equal(await query(name), "?name=name-1");
  assert.deepEqual(
    asked
      .filter(({ pathname }) => pathname.endsWith("/memories"))
      .map(({ search }) => search),
    ["?entity_id=name-1&limit=50&offset=0"],
  );
});

test("the page comes back to its view after a new sign-in", async (t) => {
  const { page } = await visit(t, `${member()}?view=days`);
  await shows(page, "50 of 122.");
  viewer.faults.signedOut = true;
  try {
    await press(page, "Show 50 more");
    await shows(page, "Your sign-in ended.");
  } finally {
    viewer.faults.signedOut = false;
  }
  await press(page, "Load the page again");
  await shows(page, "50 of 122.");
  assert.equal(await query(page), "?view=days");
  assert.equal(await page.locator(".callout").count(), 0);
});

const kitchen = () => `${viewer.kitchen}/${KITCHEN}/`;
/** The words of each row of Days or Names. */
const rowWords = (page) =>
  page.locator(".row:visible").evaluateAll((all) =>
    all.map((row) => {
      const text = (part) => row.querySelector(part)?.textContent ?? "";
      return {
        tag: text(".row-tag").replace(/ 2026$/, ""),
        title: text(".row-title"),
        facts: text(".row-facts").replace(/ 2026$/, ""),
        href: row.querySelector("a")?.getAttribute("href") ?? null,
      };
    }),
  );

test("a row of Days says when, where and how many", async (t) => {
  const url = `${kitchen()}?view=days`;
  await look("days-kinds", url, (page) => shows(page, "Saved on request"));
  const { page } = await visit(t, url, {
    viewport: { width: 1360, height: 900 },
  });
  await shows(page, "Saved on request");
  const all = await rowWords(page);
  assert.deepEqual(
    all.map(({ tag, title, facts }) => [tag, title, facts]),
    [
      ["23 Dec", "#recipes", "2 memories"],
      ["23 Dec", "#recipes", "1 memory · from the channel history"],
      ["Saved on request", "#recipes", "1 memory"],
      ["21 Dec", "#recipes", "1 memory"],
    ],
  );
  for (const tag of await page.locator(".row-tag").all())
    assert.ok((await tag.boundingBox()).width > 0);
  // The address refuses the id of the last document, so its row is no link.
  assert.deepEqual(
    all.map(({ href }) => Boolean(href)),
    [true, true, true, false],
  );
  assert.equal(await page.locator(".row-line").count(), 1);
});

test("the address of a row of Days opens its memories", async (t) => {
  for (const n of [0, 1, 2]) {
    const { page } = await visit(t, `${kitchen()}?view=days`);
    await shows(page, "Saved on request");
    // The words that found the row are no filter of its memories.
    await page.locator("#q").fill("recipes");
    await shows(page, "4 rows with “recipes”.");
    const { href } = (await rowWords(page))[n];
    await page.locator(".row > a").nth(n).click();
    await shows(page, /^\d memor(y|ies) (from|saved on request in) #recipes/);
    const line = await readout(page);
    const titles = page.locator(".row-title:visible");
    const texts = await titles.allTextContents();
    assert.equal(new URL(page.url()).pathname + (await query(page)), href);

    const { page: cold } = await visit(t, new URL(href, page.url()).href);
    await shows(cold, line);
    assert.deepEqual(
      await cold.locator(".row-title:visible").allTextContents(),
      texts,
    );
  }
});

test("a press with a key belongs to the browser", async (t) => {
  const { page } = await visit(t, `${member()}?view=days`);
  await shows(page, "Saved on request");
  const link = page.locator(".row > a").first();
  const opened = page.context().waitForEvent("page");
  await link.click({ modifiers: ["Control"] });
  await opened;
  assert.equal(await query(page), "?view=days");
  assert.equal((await placeOf(page)).rows, 50);
});

test("no row of Days or Names has the id of a document", async (t) => {
  const { page } = await visit(t, `${member()}?view=days`);
  await shows(page, "Saved on request");
  const { page: all } = await visit(t, `${admin()}?view=days`);
  await shows(all, "Saved on request");
  const { page: named } = await visit(t, `${admin()}?view=names`);
  await shows(named, "41 mentions");
  for (const one of [page, all, named])
    for (const words of await one.locator(".row:visible").allInnerTexts())
      assert.doesNotMatch(words, /discord:|\d{15}/);
});

test("a row of Names opens the memories with the name", async (t) => {
  const { page } = await visit(t, `${admin()}?view=names`);
  await shows(page, "41 mentions");
  const path = new URL(admin()).pathname;
  assert.deepEqual(await rowWords(page), [
    {
      tag: "Person",
      title: "Ann",
      facts: "41 mentions · last 23 December",
      href: `${path}?name=name-0`,
    },
    {
      tag: "Person",
      title: "Ravi",
      facts: "17 mentions",
      href: `${path}?name=name-1`,
    },
    {
      tag: "Place",
      title: "south wallThe warm wall behind the shed",
      facts: "9 mentions · last 23 December",
      href: `${path}?name=name-2`,
    },
  ]);
  await page.getByRole("link", { name: "south wall" }).click();
  await shows(page, "1 memory with the name “south wall”.");
  assert.equal(await query(page), "?name=name-2");
});

test("the root page asks for its style and nothing else", async (t) => {
  for (const url of [viewer.member, viewer.admin, viewer.nobody]) {
    const asked = [];
    const { page } = await visit(t, `${url}/`, {
      before: (page) =>
        page.on("request", (request) =>
          asked.push(new URL(request.url()).pathname),
        ),
    });
    await page.waitForLoadState("networkidle");
    assert.deepEqual(asked, ["/", "/_static/app.css"]);
    // A mark is a file that the edge does not open for this page.
    const files = await page.evaluate(() =>
      [...document.querySelectorAll("*")].flatMap((one) =>
        [null, "::before", "::after", "::marker"].flatMap((part) => {
          const style = getComputedStyle(one, part);
          return ["maskImage", "backgroundImage", "content", "listStyleImage"]
            .map((name) => style[name])
            .filter((value) => value.includes("url("));
        }),
      ),
    );
    assert.deepEqual(files, []);
  }
});

test("a server page without script says so", async (t) => {
  const { page } = await visit(t, member(), { javaScriptEnabled: false });
  const words = page.locator("noscript p");
  assert.equal(await words.isVisible(), true);
  assert.equal(
    await words.textContent(),
    "This page needs its script to show memories.",
  );
});
