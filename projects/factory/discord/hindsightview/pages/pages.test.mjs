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
  GARDEN,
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
const rows = (page) => page.locator(".mem-row").count();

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
async function visit(t, url, { change, ...options } = {}) {
  const context = await browser.newContext(options);
  t.after(() => context.close());
  const page = await context.newPage();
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
  // The policy of the pages permits no image of the block.
  assert.doesNotMatch(css, /url\(|outline: none/);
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
    await page.getByRole("button", { name: "Details" }).nth(1).click();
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
  for (const n of [1, 2, 3])
    await page.getByRole("button", { name: "Details" }).nth(n).click();
  await reads("Bosun put this together from more than one memory.");
  await reads("Something that Bosun itself said or did.");
  const facts = await page.locator(".details:visible dt").allInnerTexts();
  assert.deepEqual(facts, ["Kind", "Kind", "Kind"]);
  await page.getByRole("tab", { name: "Days" }).click();
  await reads(/^24 December( 2026)?$/);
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
});

test("days and names", async () => {
  await look("days-member", member(), async (page) => {
    await loaded(page);
    await page.getByRole("tab", { name: "Days" }).click();
    await shows(page, "Saved on request");
  });
  await look("names-admin", admin(), async (page) => {
    await loaded(page);
    await page.getByRole("tab", { name: "Names" }).click();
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
  await look("channel-further", member(), async (page) => {
    await loaded(page);
    await page.locator("#channel-select").selectOption({ label: "#events" });
    await shows(page, /^\d+ from #events, in the first 200 of 239 memories\.$/);
  });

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
  const named = page
    .locator(".mem-row")
    .filter({ has: page.getByRole("button", { name: "greenhouse" }) });
  await loaded(page);
  // The list of names does not have this name.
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
  await page.getByRole("button", { name: "Ravi" }).click();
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
        await page.clock.runFor(300);
        await shows(page, "Loading");
        await page.clock.runFor(14_000);
        assert.equal(await readout(page), "Loading");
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
      await shows(page, "Loading");
      await page.clock.runFor(34_000);
      assert.equal(await readout(page), "Loading");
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
      assert.equal(await page.locator("#tools").isVisible(), false);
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
  const again = page.getByRole("button", { name: "Try again" });
  assert.equal(await again.isDisabled(), true);
  limited = false;
  await page.clock.runFor(7_000);
  await shows(page, /You can ask again now\.$/);
  await again.click();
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
            "50 of 239. The next 50 did not load. The source has a fault.",
          );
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
  const notice = page.locator("#notice");
  await loaded(page);
  await withStore(
    (path) => /\/(recall|documents)$/.test(path),
    async () => {
      await press(page, "Try a question");
      await page.locator("#q").fill("Which tomatoes did well?");
      await press(page, "Run");
      await notice.getByText("The source has a fault.").waitFor();
      // A search in the days would hide their rows.
      await page.locator("#q").fill("");
      await page.getByRole("tab", { name: "Days" }).click();
      await notice.getByText("The source has a fault.").waitFor();
    },
  );
  assert.deepEqual([count("/recall"), count("/documents")], [1, 1]);
  await press(page, "Try again");
  await shows(page, "Saved on request");
  assert.deepEqual([count("/recall"), count("/documents")], [1, 2]);
  await page.getByRole("tab", { name: "Memories" }).click();
  assert.equal(await notice.innerText(), "");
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

test("a server page without script says so", async (t) => {
  const { page } = await visit(t, member(), { javaScriptEnabled: false });
  const words = page.locator("noscript p");
  assert.equal(await words.isVisible(), true);
  assert.equal(
    await words.textContent(),
    "This page needs its script to show memories.",
  );
});
