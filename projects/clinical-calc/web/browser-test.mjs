// The built site in Chromium, served with the policy of public/_headers.
// Usage: node browser-test.mjs <dist>; CI target :browser_test.
import assert from "node:assert/strict";
import {
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import axe from "axe-core";
import { chromium } from "playwright";
import { preview } from "vite";
import {
  checkUrl,
  faultLine,
} from "../../shared/design-system/check/check.mjs";

const dist = resolve(process.argv[2] ?? "dist");
const [, policy] = readFileSync(join(dist, "_headers"), "utf8").match(
  /Content-Security-Policy: (.+)/,
);
const bundle = JSON.parse(
  readFileSync(
    new URL("./src/generated/verification-bundle.json", import.meta.url),
  ),
);
// The engine is one file, named by its content, with the bytes that Bazel built.
const engines = readdirSync(dist, { recursive: true }).filter((path) =>
  path.endsWith(".wasm"),
);
assert.equal(engines.length, 1, String(engines));
assert.match(engines[0], /^assets\/clinical_calc-[\w-]{8,}\.wasm$/);
assert.ok(
  readFileSync(join(dist, engines[0])).equals(
    readFileSync(
      new URL("./src/generated/clinical_calc.wasm", import.meta.url),
    ),
  ),
);
// The address, the link to it, the part of the page with that link, the title.
const VIEWS = [
  ["/", "Calculator", "Views", "Local anaesthetic calculator"],
  ["/docs/", "Scenarios & formulas", "Views", "Scenarios & formulas"],
  ["/docs/api/", "Rust API", "On this page", "Rust API and architecture"],
];
/** The HTML file that a static host serves for an address. */
const fileOf = (path) =>
  readFileSync(
    join(dist, path.endsWith("/") ? `${path}index.html` : path),
    "utf8",
  );
const titleOf = (path) =>
  fileOf(path)
    .match(/<title>(.+)<\/title>/)[1]
    .replaceAll("&amp;", "&");
const DESKTOP = { width: 1280, height: 800 };
const PHONE = { width: 375, height: 812 };
const SMALL = { width: 320, height: 568 };
const LANDSCAPE = { width: 667, height: 375 };
const SCREENS = [
  SMALL,
  PHONE,
  { width: 390, height: 844 },
  { width: 430, height: 932 },
  LANDSCAPE,
  { width: 768, height: 1024 },
  { width: 1024, height: 768 },
  DESKTOP,
];
const optionsFor = (viewport) => ({
  viewport,
  hasTouch: viewport.width < 1100,
});

const scratch = mkdtempSync(join(tmpdir(), "clinical-calc-browser-"));
// As in projects/jomcgi-site/web/home-browser.mjs: Chromium, its libraries and
// its fonts come from the npm archive, and nothing downloads.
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

const server = await preview({
  configFile: false,
  // As the production host: a file for each address, and no other answer.
  appType: "mpa",
  build: { outDir: dist },
  preview: {
    host: "127.0.0.1",
    port: 0,
    headers: { "Content-Security-Policy": policy },
  },
});
const origin = `http://127.0.0.1:${server.httpServer.address().port}`;
let browser;

/** A page that reports each error, violation and request to another origin. */
async function open(options, path = "/") {
  const context = await browser.newContext(options);
  const page = await context.newPage();
  page.faults = [];
  page.on("console", (message) => {
    if (["error", "warning"].includes(message.type()))
      page.faults.push(message.text());
  });
  page.on("pageerror", (error) => page.faults.push(String(error)));
  page.on("requestfailed", (request) => page.faults.push(request.url()));
  page.on("request", (request) => {
    if (!request.url().startsWith(`${origin}/`))
      page.faults.push(request.url());
  });
  const response = await page.goto(origin + path);
  assert.equal(response.status(), 200, path);
  await page.locator("h1").waitFor();
  return page;
}
async function close(page) {
  assert.deepEqual(page.faults, [], "console, page and network errors");
  await page.context().close();
}
/** The part of the address after the origin. */
const address = (page) => page.url().slice(origin.length);
/** The links from the calculator are in its rules. */
const FROM_RULES = { "/docs/": "Scenarios & verification" };
async function go(page, [path, name, place, title]) {
  if (new URL(page.url()).pathname === "/") {
    await page.getByRole("button", { name: "Rules" }).click();
    await page
      .locator("#rules")
      .getByRole("link", { name: FROM_RULES[path] ?? name, exact: true })
      .click();
  } else
    await page
      .getByRole("navigation", { name: place })
      .getByRole("link", { name, exact: true })
      .click();
  await page.getByRole("heading", { level: 1, name: title }).waitFor();
  assert.equal(address(page), path);
  assert.equal(await page.title(), titleOf(path));
}
const focused = (page, id) =>
  page.waitForFunction((id) => document.activeElement?.id === id, id);

/** No sideways scroll. The fault names the elements that are too wide. */
async function fits(page, label) {
  const wide = await page.evaluate(() => {
    const { scrollWidth } = document.documentElement;
    if (scrollWidth <= innerWidth) return [];
    const items = [...document.querySelectorAll("#root *")].filter(
      (item) =>
        item.getBoundingClientRect().right > innerWidth &&
        !item.closest(".scroll, pre"),
    );
    return [
      `${scrollWidth} px in ${innerWidth} px`,
      ...items.slice(-4).map((item) => item.outerHTML.slice(0, 120)),
    ];
  });
  assert.deepEqual(wide, [], label);
}
/** Axe with the real colours, no inline style, and no sideways scroll. */
async function sound(page, label) {
  await page.evaluate(() => document.fonts.ready);
  if (!(await page.evaluate(() => "axe" in window)))
    await page.evaluate(axe.source);
  const { violations, contrast } = await page.evaluate(async () => {
    const result = await window.axe.run(document, {
      rules: { "label-content-name-mismatch": { enabled: true } },
    });
    return {
      violations: result.violations.map(({ id, nodes }) => ({
        id,
        targets: nodes.map((node) => node.target),
      })),
      contrast: result.passes.some(({ id }) => id === "color-contrast"),
    };
  });
  assert.deepEqual(violations, [], label);
  assert.ok(contrast, `${label}: axe measured the contrast`);
  assert.equal(await page.locator("#root [style], style").count(), 0, label);
  await fits(page, label);
}
/** The same checks in light and in dark, with the button of the page. */
async function soundInBoth(page, label) {
  const ground = () =>
    page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  const seen = new Set();
  for (const theme of ["Dark theme", "Light theme"]) {
    await page.getByRole("button", { name: theme }).click();
    seen.add(await ground());
    await sound(page, `${label}, ${theme}`);
  }
  assert.deepEqual([...seen], ["rgb(13, 20, 32)", "rgb(252, 252, 250)"]);
}

/** The remaining volume of one strength, as its row shows it. */
const volume = (page, drug, strength) =>
  page
    .locator(`[data-drug="${drug}"][data-strength="${strength}"] .remaining`)
    .innerText();
const volumes = (page) => page.locator(".remaining").allInnerTexts();
const button = (page, name) => page.getByRole("button", { name, exact: true });
const answer = (page, name) =>
  page.getByRole("radio", { name, exact: true }).click();
const weight = (page) => page.getByLabel("Weight (kg)");
const spoken = (page) => page.locator('.calculator [role="status"]');
const warning = (page) => page.locator(".limit .status");
const isNarrow = (page) => page.viewportSize().width < 1000;
/** Goes to the doses or the results: one tap on a phone, and none if open. */
async function show(page, pane) {
  const way = page
    .getByRole("button", {
      name:
        pane === "history"
          ? /^(Manage doses|Review previous doses)$/
          : "Back to results",
    })
    .filter({ visible: true });
  assert.ok((await way.count()) <= 1, `one way to the ${pane}`);
  if (await way.count()) await way.click();
}
async function fillDose(page, drug, strength, ml) {
  await page.getByLabel("Drug", { exact: true }).selectOption({ label: drug });
  await page.getByLabel("Strength (% w/v)").selectOption(strength);
  await page.getByLabel("Volume (ml)").fill(ml);
}
/** Opens the form for a new dose, with one way to it at each width. */
async function startDose(page) {
  await show(page, "history");
  await button(page, "Add previous dose").filter({ visible: true }).click();
}
async function addDose(page, drug, strength, ml) {
  if (!(await page.locator(".dose-editor").count())) await startDose(page);
  await fillDose(page, drug, strength, ml);
  await button(page, "Save previous dose").click();
}
/** 69 kg, and doses that are exactly the limit at 70 kg. */
async function exceeded(page) {
  await weight(page).fill("70");
  await answer(page, "Yes");
  await addDose(page, "Lidocaine", "1", "10");
  await addDose(page, "Ropivacaine", "0.2", "55");
  await warning(page).getByText("Limit reached").waitFor();
  await weight(page).fill("69");
  await warning(page).getByText("Limit exceeded").waitFor();
}
const ZEROS = Array(9).fill("0.00 ml");

/** No volume, for the eye or for a screen reader. */
async function noVolume(page, label) {
  assert.deepEqual(await volumes(page), [], label);
  assert.equal(await page.getByRole("meter").count(), 0, label);
  const tree = await page.locator("main").ariaSnapshot();
  assert.doesNotMatch(tree, /\d ml remaining|% remaining|rounds? down/, label);
}
/** The control is on the screen, and nothing covers it after a focus. */
async function reachable(page, locator, label) {
  await locator.focus();
  const { covered, box } = await locator.evaluate((element) => {
    const { left, top, width, height } = element.getBoundingClientRect();
    const [x, y] = [left + width / 2, top + height / 2];
    return {
      covered: !element.contains(document.elementFromPoint(x, y)),
      box: { left, top, right: left + width, bottom: top + height },
    };
  });
  assert.ok(!covered, `${label} is under another element`);
  const { width, height } = page.viewportSize();
  assert.ok(
    box.left >= 0 &&
      box.right <= width &&
      box.top >= -1 &&
      box.bottom <= height + 1,
    `${label} is on the screen: ${JSON.stringify(box)}`,
  );
}

/** A1 to A3, A5 and A6: a case from its start to each boundary. */
async function calculator(options, label) {
  const page = await open(options);
  await sound(page, `${label}, empty`);
  assert.equal(await button(page, "New case").count(), 0);
  const header = await page.locator(".masthead").boundingBox();
  assert.ok(
    header.height <= (isNarrow(page) ? 52 : 64),
    `${label}: one row in the top bar`,
  );

  // A1: no volume for a case that is not complete.
  await weight(page).fill("70");
  await noVolume(page, `${label}, unanswered`);
  await answer(page, "Unknown");
  await page.getByText("Unknown does not count as No.").waitFor();
  await noVolume(page, `${label}, unknown`);
  await soundInBoth(page, `${label}, unknown`);
  await answer(page, "No");
  await page.locator(".formulation").first().waitFor();
  for (const invalid of ["120.01", "4.99", "seventy", "-70"]) {
    await weight(page).fill(invalid);
    await page
      .locator("#weight-note")
      .getByText("Please enter a weight between 5 and 120 kg")
      .waitFor();
    await noVolume(page, `${label}, ${invalid}`);
  }
  await soundInBoth(page, `${label}, refused weight`);
  await weight(page).fill("70");

  // A2: compare, open one result, and come back to its row.
  assert.equal(await volume(page, "lidocaine", "1"), "21.00 ml");
  assert.equal(await volume(page, "lidocaine", "2"), "10.50 ml");
  assert.equal(
    await volume(page, "lidocaine_with_adrenaline", "1"),
    "49.00 ml",
  );
  assert.equal(
    await volume(page, "lidocaine_with_adrenaline", "2"),
    "24.50 ml",
  );
  assert.equal(await volume(page, "levobupivacaine", "0.25"), "56.00 ml");
  assert.equal(await volume(page, "ropivacaine", "0.2"), "105.00 ml");
  const minRow = options.viewport.width < 1000 ? 43.9 : 47.9;
  for (const row of await page.locator(".formulation").all())
    assert.ok((await row.boundingBox()).height >= minRow, "a row for a finger");
  await soundInBoth(page, `${label}, no earlier dose`);
  const row = page.getByRole("button", { name: /^Ropivacaine 0.2%/ });
  await row.scrollIntoViewIfNeeded();
  const before = await page.evaluate(() => scrollY);
  await row.click();
  await focused(page, "volumes");
  assert.equal(
    await page.locator("#volumes").innerText(),
    "Ropivacaine 0.2% w/v",
  );
  assert.deepEqual(await volumes(page), ["105.00 ml"]);
  assert.ok(await button(page, "Back to all formulations").isVisible());
  await reachable(
    page,
    button(page, "Back to all formulations"),
    `${label}, Back`,
  );
  await soundInBoth(page, `${label}, one result`);
  await button(page, "Back to all formulations").click();
  await focused(page, "row-ropivacaine-0.2");
  assert.ok(
    Math.abs((await page.evaluate(() => scrollY)) - before) <= 1,
    `${label}: Back restores the scroll`,
  );

  // Yes needs a dose. On a phone its form takes the place of the results.
  await answer(page, "Yes");
  await page.locator(".dose-editor").waitFor();
  assert.ok(await weight(page).isVisible(), `${label}: weight above the form`);
  assert.equal(await page.locator(".answer").isVisible(), !isNarrow(page));
  if (isNarrow(page)) {
    const form = await page.locator(".dose-editor").boundingBox();
    assert.ok(
      form.y + form.height <= 500,
      `${label}: first-dose editor fits above keyboard (${Math.ceil(form.y + form.height)} px)`,
    );
  }
  await noVolume(page, `${label}, yes`);
  for (const name of ["Save previous dose", "Save & add another", "Cancel"])
    await reachable(page, button(page, name), `${label}, ${name}`);
  await addDose(page, "Lidocaine", "1", "ten");
  await focused(page, "volume");
  await page.getByText("Please enter a volume greater than 0 ml.").waitFor();
  await noVolume(page, `${label}, refused dose`);
  await soundInBoth(page, `${label}, refused dose`);
  await page.getByLabel("Volume (ml)").fill("7");
  await page.getByLabel("Volume (ml)").press("Enter");
  await focused(page, "volumes");
  await page.getByText("33.34% used").first().waitFor();
  // One way to the recorded doses: their list, or on a phone the bar.
  for (const [name, count] of [
    ["Add previous dose", isNarrow(page) ? 0 : 1],
    ["Manage doses", isNarrow(page) ? 1 : 0],
  ])
    assert.equal(
      await button(page, name).filter({ visible: true }).count(),
      count,
      `${label}: ${name}`,
    );
  assert.equal(await volume(page, "lidocaine", "1"), "14.00 ml");
  assert.equal(
    await volume(page, "lidocaine_with_adrenaline", "1"),
    "32.66 ml",
  );
  const [bar, used] = await page.evaluate(() =>
    [".bar-all", ".bar-used"].map(
      (part) => document.querySelector(part).getBoundingClientRect().width,
    ),
  );
  assert.ok(Math.abs(used / bar - 0.3334) < 0.005, "the bar shows the share");
  // On a phone the details are in the view of one result.
  const details = page.locator(".calculation > summary");
  assert.equal(await details.isVisible(), !isNarrow(page));
  if (isNarrow(page))
    await page.getByRole("button", { name: /^Lidocaine 1%/ }).click();
  await details.click();
  assert.ok(
    await page.locator(".calculation").getByText("98/3").first().isVisible(),
  );
  await soundInBoth(page, `${label}, calculation details`);
  if (isNarrow(page)) await button(page, "Back to all formulations").click();

  // A6: one question, and both answers.
  await addDose(page, "Levobupivacaine", "0.25", "");
  await page.getByLabel("Volume (ml)").fill("3");
  await answer(page, "No");
  await page
    .getByText("1 dose recorded and an unsaved dose in the form.")
    .waitFor();
  await focused(page, "decision-keep");
  await noVolume(page, `${label}, question`);
  await soundInBoth(page, `${label}, question`);
  await button(page, "Keep history").click();
  await focused(page, "volume");
  assert.ok(
    await page.getByLabel("Volume (ml)").isVisible(),
    `${label}: Keep history restores the visible draft editor`,
  );
  assert.equal(await page.getByLabel("Volume (ml)").inputValue(), "3");
  await button(page, "Cancel").click();
  await show(page, "history");
  await page.getByRole("button", { name: /^Remove dose 1/ }).click();
  await focused(page, "decision-keep");
  await page.getByText("Remove Lidocaine 1%, 7 ml?").waitFor();
  await soundInBoth(page, `${label}, remove`);
  await button(page, "Remove dose").click();
  await noVolume(page, `${label}, no dose left`);
  assert.ok(await button(page, "Add previous dose").first().isVisible());

  // A5: every volume rounds down to zero, below the limit.
  await addDose(page, "Lidocaine", "1", "20.999");
  assert.deepEqual(await volumes(page), ZEROS);
  assert.equal(
    await page.getByRole("meter").getAttribute("aria-valuetext"),
    "Below limit, 100.00% used, rounded up from 20999/21000, 0.00% remaining",
  );
  for (const place of [page.locator(".share"), spoken(page)])
    assert.match(
      (await place.textContent()).replace(/\s+/g, " "),
      /All remaining volumes round down to 0\.00 ml.*The exact limit has not been reached: 100\.00% used, rounded up from 20999\/21000\./,
    );
  assert.equal(await warning(page).count(), 0);
  await soundInBoth(page, `${label}, rounded to zero`);
  // Opening a focused formulation in A5 explains rounding before 0.00 ml.
  await page.getByRole("button", { name: /^Lidocaine 1%/ }).click();
  assert.ok(
    await page.evaluate(() => {
      const share = document
        .querySelector(".answer .share")
        .getBoundingClientRect();
      const rem = document
        .querySelector(".focused .remaining")
        .getBoundingClientRect();
      return share.top < rem.top;
    }),
    `${label}: A5 focused explanation precedes 0.00 ml`,
  );
  assert.match(
    await spoken(page).textContent(),
    /^All remaining volumes round down to 0\.00 ml\..*Lidocaine 1%: 0\.00 ml remaining\./,
  );
  await button(page, "Back to all formulations").click();
  await answer(page, "No");
  await button(page, "Clear history and select No").click();
  await focused(page, "volumes");
  assert.equal(await volume(page, "lidocaine", "1"), "21.00 ml");

  // A new case leaves nothing.
  await button(page, "New case").click();
  await button(page, "Clear and start new case").click();
  await focused(page, "weight");
  assert.equal(await weight(page).inputValue(), "");
  await noVolume(page, `${label}, new case`);

  // A3: the limit, and above it.
  await exceeded(page);
  assert.deepEqual(await volumes(page), ZEROS);
  assert.equal(
    await page.getByRole("meter").getAttribute("aria-valuetext"),
    "Limit exceeded, 101.45% used, 0.00% remaining",
  );
  assert.match(
    await spoken(page).textContent(),
    /^Limit exceeded\. 101\.45% used\. 0\.00 ml remaining for all/,
  );
  assert.equal(await page.getByRole("alert").count(), 0, "one announcement");
  await soundInBoth(page, `${label}, exceeded`);
  // Opening a lower row in exceeded state keeps the exceeded status visible before 0.00 ml.
  const lower = page.getByRole("button", { name: /^Ropivacaine 0\.2%/ });
  await lower.scrollIntoViewIfNeeded();
  await lower.click();
  await focused(page, "volumes");
  assert.ok(
    await page.evaluate(() => {
      const share = document.querySelector(".answer .share");
      const rem = document.querySelector(".focused .remaining");
      const limitBox = document.querySelector(".limit").getBoundingClientRect();
      const sBox = share.getBoundingClientRect();
      const rBox = rem.getBoundingClientRect();
      const limitInView = limitBox.top >= 0 && limitBox.bottom <= innerHeight;
      const shareInView = sBox.top >= 0 && sBox.top < innerHeight;
      return (
        share.textContent.includes("Limit exceeded · 101.45% used") &&
        sBox.top < rBox.top &&
        (limitInView || shareInView)
      );
    }),
    `${label}: focused exceeded explanation stays visible above 0.00 ml`,
  );
  assert.ok(
    await warning(page).evaluate((item) => {
      const { top, bottom } = item.getBoundingClientRect();
      return top >= 0 && bottom <= innerHeight;
    }),
    `${label}: global exceeded warning stays in viewport on open`,
  );
  await button(page, "Back to all formulations").click();
  await button(page, "Review previous doses").click();
  await focused(page, "history");
  await close(page);
}

/** A4: no volume above 0.00 ml at any moment before the correction is saved. */
async function corrections(options, label) {
  const page = await open(options);
  await exceeded(page);
  await page.evaluate(() => {
    const seen = new Set();
    const hear = (words) => {
      for (const [, ml] of (words ?? "").matchAll(/([\d.]+ ml) remaining/g))
        seen.add(ml);
    };
    const look = (root) => {
      for (const item of root.querySelectorAll?.(".remaining") ?? [])
        seen.add(item.textContent.trim());
      hear(document.querySelector('.calculator [role="status"]')?.textContent);
    };
    // A node that came and went in one step is still in the records.
    new MutationObserver((records) => {
      look(document);
      for (const { addedNodes, removedNodes, target, oldValue } of records) {
        for (const node of [...addedNodes, ...removedNodes]) look(node);
        if (target.parentElement?.closest(".remaining")) seen.add(oldValue);
        if (target.parentElement?.closest('[role="status"]')) hear(oldValue);
      }
    }).observe(document.body, {
      childList: true,
      subtree: true,
      characterData: true,
      characterDataOldValue: true,
    });
    window.volumesSeen = () => {
      const all = [...seen];
      seen.clear();
      return all;
    };
  });
  const original = await page.locator(".doses").textContent();
  const paused = async (step) => {
    assert.equal(
      (await warning(page).innerText()).trim(),
      "Recorded doses: Limit exceeded · 101.45% used",
      step,
    );
    assert.ok(await warning(page).isVisible(), step);
    await noVolume(page, step);
  };
  const back = async (step) => {
    assert.deepEqual(await volumes(page), ZEROS, step);
    assert.equal(
      (await warning(page).innerText()).trim(),
      "Limit exceeded · 101.45% used",
    );
    assert.equal(
      (await page.locator(".doses").textContent()).replaceAll("EditRemove", ""),
      original.replaceAll("EditRemove", ""),
    );
  };
  const edit = page.getByRole("button", { name: /^Edit dose 2, Ropivacaine/ });

  await startDose(page);
  await paused("add");
  await fillDose(page, "Lidocaine", "1", "5");
  await paused("add, filled");
  await soundInBoth(page, `${label}, draft above the limit`);
  await button(page, "Cancel").click();
  await back("add, cancelled");
  await show(page, "history");
  await edit.click();
  await focused(page, "drug");
  await paused("edit");
  if (options.viewport.height > 540)
    assert.ok(
      await warning(page).evaluate((item) => {
        const { top, bottom } = item.getBoundingClientRect();
        return top >= 0 && bottom <= innerHeight;
      }),
      `${label}: the warning is in view above the form`,
    );
  const box = page.getByLabel("Volume (ml)");
  await box.fill("");
  await paused("edit, empty");
  await box.pressSequentially("5.5");
  await paused("edit, typed");
  await button(page, "Cancel").click();
  await focused(page, "edit-1");
  await back("edit, cancelled");
  await edit.click();
  await box.fill("20");
  await paused("edit, corrected");
  assert.deepEqual(
    await page.evaluate(() => window.volumesSeen()),
    ["0.00 ml"],
    `${label}: no higher volume before the save`,
  );
  await button(page, "Save changes").click();
  await focused(page, "volumes");
  const final = await volumes(page);
  assert.equal(final[0], "6.70 ml");
  const after = await page.evaluate(() => window.volumesSeen());
  assert.deepEqual(
    after.filter((ml) => !final.includes(ml)),
    [],
    `${label}: one step to the new volumes`,
  );
  assert.equal(await page.locator(".doses > li").count(), 2);
  await close(page);
}

/** A7: the rules and a test scenario leave the working case as it is. */
async function isolation(options, label) {
  const page = await open(options);
  await weight(page).fill("64");
  await answer(page, "Yes");
  await addDose(page, "Lidocaine", "1", "7");
  await addDose(page, "Ropivacaine", "0.2", "");
  await page.getByLabel("Volume (ml)").fill("9");
  const mine = async (step) => {
    assert.equal(await page.locator(".banner").count(), 0, step);
    assert.equal(await weight(page).inputValue(), "64", step);
    assert.equal(await page.locator("#volume").inputValue(), "9", step);
    assert.equal(await page.locator(".doses > li").count(), 1, step);
    await noVolume(page, step);
  };
  await button(page, "Rules").click();
  await page.getByRole("heading", { level: 1, name: "Rules" }).waitFor();
  await soundInBoth(page, `${label}, rules`);
  await button(page, "Back to calculator").click();
  assert.equal(
    await page.evaluate(() => document.activeElement.textContent),
    "Rules",
  );
  await mine("after the rules");

  await go(page, VIEWS[1]);
  await page.getByLabel("Search scenarios").fill("negative 142.86%");
  await button(page, "Try in calculator").click();
  const banner = page.locator(".banner");
  const example = async (step, kg, words) => {
    await banner.getByText(words, { exact: true }).waitFor();
    assert.ok(await banner.isVisible(), step);
    assert.equal(
      await page.locator(".answer .example-tag").innerText(),
      `${words} · Test values, not a patient case`,
      `${step}: result context carries example tag`,
    );
    assert.match(
      await spoken(page).textContent(),
      new RegExp(`^${words}\\.`),
      `${step}: announcement identifies example`,
    );
    assert.equal(await weight(page).inputValue(), kg, step);
    assert.deepEqual(
      await page.evaluate(() => history.state),
      { mode: "example" },
      "the history has the mode only",
    );
    assert.equal(address(page), "/");
  };
  await example("loaded", "70", "Test scenario");
  await soundInBoth(page, `${label}, test scenario`);
  // Opening a lower formulation keeps the example marker visible in the focused result.
  const lowerExample = page.getByRole("button", { name: /^Ropivacaine 0\.2%/ });
  await lowerExample.scrollIntoViewIfNeeded();
  await lowerExample.click();
  assert.ok(
    await page.locator(".answer .example-tag").isVisible(),
    `${label}: example marker stays visible in focused result`,
  );
  assert.match(await spoken(page).textContent(), /^Test scenario\./);
  await button(page, "Back to all formulations").click();
  await weight(page).fill("80");
  await example("changed", "80", "Modified test scenario");
  await button(page, "Return to my case").click();
  await mine("returned");
  await page.goBack();
  await example("Back", "80", "Modified test scenario");
  await page.goForward();
  await banner.waitFor({ state: "detached" });
  await mine("Forward");

  // A reload removes both cases, and no step brings the example back.
  await page.goBack();
  await example("Back again", "80", "Modified test scenario");
  const blank = async (step) => {
    assert.equal(await banner.count(), 0, step);
    assert.equal(await weight(page).inputValue(), "", step);
    assert.equal(await button(page, "New case").count(), 0, step);
    await noVolume(page, step);
  };
  await page.reload();
  await page.locator("h1").waitFor();
  await blank("reload");
  assert.deepEqual(
    await page.evaluate(() => [
      Object.keys(localStorage).filter((key) => key !== "clinical-calc-theme"),
      Object.keys(sessionStorage),
      history.state,
    ]),
    [[], [], null],
  );

  // A new case in the example clears both.
  await weight(page).fill("64");
  await go(page, VIEWS[1]);
  await button(page, "Try in calculator").first().click();
  await banner.waitFor();
  await button(page, "New case").click();
  await page.getByText("your own case").waitFor();
  await button(page, "Clear and start new case").click();
  await focused(page, "weight");
  await blank("new case");
  await page.goBack();
  await blank("Back after a new case");
  await close(page);
}

/** A8: one dose for a double click, and one case at each width. */
async function oneStep() {
  const page = await open(optionsFor(PHONE));
  await weight(page).fill("70");
  await answer(page, "Yes");
  await fillDose(page, "Lidocaine", "1", "7");
  await button(page, "Save previous dose").dblclick();
  await page.locator(".remaining").first().waitFor();
  assert.equal(await page.locator(".doses > li").count(), 1);
  assert.equal((await volumes(page)).length, 9, "no row opened");
  await addDose(page, "Ropivacaine", "0.2", "");
  await page.getByLabel("Volume (ml)").fill("9");
  for (const viewport of [DESKTOP, LANDSCAPE, SMALL, DESKTOP, PHONE]) {
    await page.setViewportSize(viewport);
    assert.equal(await page.locator("#volume").count(), 1, "one form");
    assert.equal(await page.getByLabel("Volume (ml)").inputValue(), "9");
    await noVolume(page, "after a resize");
    assert.ok(await weight(page).isVisible(), "the patient at each width");
    assert.ok(await page.locator(".dose-editor").isVisible());
    assert.equal(
      await page.locator(".answer").isVisible(),
      viewport === DESKTOP,
      "the form or the results on a narrow screen, and both on a wide one",
    );
  }
  await close(page);
}

/** The text size of the browser at 200%, as its settings change it. */
async function largeText(viewport) {
  const label = `200% text, ${viewport.width} px`;
  const page = await open(optionsFor(viewport));
  const session = await page.context().newCDPSession(page);
  await session.send("Page.setFontSizes", {
    fontSizes: { standard: 32, fixed: 26 },
  });
  await page.waitForFunction(
    () => getComputedStyle(document.documentElement).fontSize === "32px",
  );
  const check = async (state, ...names) => {
    await fits(page, `${label}, ${state}`);
    for (const name of names)
      await reachable(
        page,
        button(page, name).filter({ visible: true }).first(),
        `${label}, ${state}, ${name}`,
      );
  };
  await check("empty");
  await weight(page).fill("70");
  await answer(page, "Yes");
  await check("form", "Save previous dose", "Save & add another", "Cancel");
  await addDose(page, "Lidocaine with Adrenaline", "1", "10");
  await check(
    "comparison",
    "New case",
    isNarrow(page) ? "Manage doses" : "Add previous dose",
  );
  for (const row of await page.locator(".formulation").all())
    await reachable(page, row, `${label}, row`);
  await page.getByRole("button", { name: /^Levobupivacaine 0.125%/ }).click();
  await check("one result", "Back to all formulations");
  await show(page, "history");
  await page.getByRole("button", { name: /^Remove dose 1/ }).click();
  await check("remove", "Keep", "Remove dose");
  await button(page, "Keep").click();
  await button(page, "Rules").click();
  await check("rules", "Back to calculator");
  await close(page);
}

/** A long history does not make the results longer, and stays one tap away. */
async function longHistory() {
  for (const viewport of [PHONE, SMALL, LANDSCAPE]) {
    const label = `long history, ${viewport.width} px`;
    const page = await open(optionsFor(viewport));
    await weight(page).fill("70");
    await answer(page, "Yes");
    await addDose(page, "Levobupivacaine", "0.1", "1");
    const short = await contentHeight(page);
    await startDose(page);
    for (let count = 0; count < 11; count++) {
      await fillDose(page, "Levobupivacaine", "0.1", "1");
      await button(page, "Save & add another").click();
    }
    await button(page, "Cancel").click();
    await page.getByText("12 doses recorded").first().waitFor();
    assert.equal(await contentHeight(page), short, label);
    await show(page, "history");
    await focused(page, "history");
    assert.ok(!(await page.locator(".answer").isVisible()), label);
    for (const name of [/^Edit dose 12/, /^Remove dose 1,/])
      await reachable(
        page,
        page.getByRole("button", { name }),
        `${label}, ${name}`,
      );
    await show(page, "results");
    await focused(page, "volumes");
    assert.ok(!(await page.locator(".history").isVisible()), label);
    assert.equal((await volumes(page)).length, 9);
    await close(page);
  }
}

/** The height of the page without the empty space below it. */
const contentHeight = (page) =>
  page.evaluate(() =>
    Math.ceil(document.body.getBoundingClientRect().bottom + scrollY),
  );

/**
 * The patient, the scope and all nine volumes are on one phone screen. The
 * scrollHeight of a page is never less than its window, so each limit is the
 * height of a window in which the page does not scroll.
 */
async function onePhoneScreen() {
  const phone = { width: 390, height: 844 };
  for (const colorScheme of ["light", "dark"]) {
    const page = await open({ ...optionsFor(phone), colorScheme });
    await page.evaluate(() => document.fonts.ready);
    const within = async (limit, state, ...visible) => {
      const label = `${state}, ${phone.width} px, ${colorScheme}`;
      const height = await contentHeight(page);
      console.log(`${label}: ${height} px of ${limit} px`);
      assert.ok(height <= limit, `${label}: ${height} px, not ${limit} px`);
      await page.setViewportSize({ width: phone.width, height: limit });
      const seen = await page.evaluate(
        (selectors) => ({
          scrollHeight: document.documentElement.scrollHeight,
          cut: selectors.filter((selector) => {
            const items = [...document.querySelectorAll(selector)];
            return (
              items.length === 0 ||
              items.some((item) => {
                const { top, bottom, height } = item.getBoundingClientRect();
                return height === 0 || top < 0 || bottom > innerHeight;
              })
            );
          }),
        }),
        visible,
      );
      assert.deepEqual(seen, { scrollHeight: limit, cut: [] }, label);
      await page.setViewportSize(phone);
      assert.equal(
        await page.evaluate(() => document.documentElement.scrollHeight),
        phone.height,
        label,
      );
    };
    const PATIENT = ["#weight", "#question .segments span"];
    const RESULT = [".scope", ".formulation", "#row-ropivacaine-0\\.2"];
    const header = await page.locator(".masthead").boundingBox();
    console.log(`top bar, ${colorScheme}: ${header.height} px of 52 px`);
    assert.ok(header.height <= 52, "one row in the top bar");
    await within(340, "blank", ...PATIENT);
    await weight(page).fill("70");
    await answer(page, "No");
    await page.locator(".formulation").first().waitFor();
    await within(650, "no earlier dose", ...PATIENT, "#new-case", ...RESULT);
    await answer(page, "Yes");
    await page.locator(".dose-editor").waitFor();
    await within(560, "first dose", ...PATIENT, ".dose-editor");
    await addDose(page, "Lidocaine", "1", "7");
    await within(720, "one dose", ...PATIENT, ".doses-bar", ...RESULT);
    await close(page);
  }
}

async function verification(options, label) {
  const page = await open(options);
  await go(page, VIEWS[1]);
  const scenarios = page.locator("[data-scenario]");
  assert.equal(await scenarios.count(), 65);
  for (const row of await scenarios.all()) assert.ok(await row.isVisible());
  assert.equal(await page.locator("[data-invariant]").count(), 8);
  assert.equal(await page.locator("[data-theorem]").count(), 9);
  assert.equal(
    (await page.locator(".summary").innerText()).replace(/\s+/g, " ").trim(),
    "65 scenarios passed · 318 steps · 9 proofs of the Lean model · 8 safety checks · 231,245 cases",
  );
  assert.equal(await page.getByRole("alert").count(), 0, "the engine matches");
  await soundInBoth(page, label);
  await page.getByRole("button", { name: "Expand all" }).click();
  for (const id of ["formal-proofs", "safety"])
    await page.locator(`#${id} > summary`).click();
  for (const row of await page
    .locator("[data-theorem], [data-invariant]")
    .all())
    assert.ok(await row.isVisible());
  assert.ok(await page.getByText("Expected").first().isVisible());
  await soundInBoth(page, `${label}, open`);

  await page.getByRole("radio", { name: "Regression" }).check();
  assert.equal(await scenarios.count(), 14);
  await page.getByLabel("Search scenarios").fill("negative 142.86%");
  assert.equal(await scenarios.count(), 1);
  const id = await scenarios.getAttribute("data-scenario");
  await scenarios.getByRole("button", { name: "Try in calculator" }).click();
  await page.getByText("Test scenario", { exact: true }).waitFor();
  assert.equal(address(page), "/");
  assert.equal(await weight(page).inputValue(), "70");
  await warning(page).getByText("142.86%").waitFor();
  assert.equal((await volumes(page)).length, 9);
  await soundInBoth(page, `${label}, loaded scenario`);

  await page.getByRole("link", { name: "Back to scenario" }).click();
  await focused(page, id);
  assert.equal(address(page), `/docs/#${id}`);
  assert.ok(await page.locator(`#${id} details`).evaluate((item) => item.open));
  await page.goBack();
  await page.getByText("Test scenario", { exact: true }).waitFor();
  await close(page);
}

async function reference(options, label) {
  const page = await open(options, "/docs/api/");
  const trait = page.locator('[data-item="engine::ClinicalCalculator"]');
  await trait.getByText("fn evaluate_json(&self, input_json: &str)").waitFor();
  for (const part of await page.locator(".part:not([open]) > summary").all())
    assert.ok(await part.isVisible());
  await page
    .locator(".part > summary")
    .evaluateAll((all) => all.forEach((summary) => summary.click()));
  for (const { name } of bundle.api_reference.wasm_abi.exports)
    assert.ok(
      await page.locator("#wasm-abi").getByText(`fn ${name}(`).isVisible(),
      name,
    );
  await page.getByText("impl ClinicalCalculator for DoseToVolume").waitFor();
  assert.ok(await page.locator(".figure svg").isVisible());
  await soundInBoth(page, label);
  await page
    .locator("#rust details:not([open]) summary")
    .evaluateAll((all) => all.forEach((summary) => summary.click()));
  await sound(page, `${label}, open`);
  await close(page);
}

/** Each address on its own, as from a bookmark, and again after a reload. */
async function direct(options, label) {
  for (const [path, , , title] of VIEWS) {
    const page = await open(options, path);
    const heading = page.getByRole("heading", { level: 1, name: title });
    await heading.waitFor();
    assert.equal(await page.title(), titleOf(path));
    await sound(page, `${label}, ${path}`);
    assert.equal((await page.reload()).status(), 200);
    await heading.waitFor();
    assert.equal(address(page), path);
    await close(page);
  }
  for (const [from, to] of [
    ["/docs/#how-it-works", "/docs/#how-it-works"],
    ["/docs/#bdd-specs", "/docs/#bdd-specs"],
    ["/docs/#formal-proofs", "/docs/#formal-proofs"],
    ["/docs/#safety", "/docs/#safety"],
    ["/docs/api/#wasm-abi", "/docs/api/#wasm-abi"],
    ["/#/verification", "/docs/"],
    ["/#/verification/how", "/docs/#how-it-works"],
    ["/#/api/wasm", "/docs/api/#wasm-abi"],
  ]) {
    const page = await open(options, from);
    const id = to.split("#")[1];
    if (id) {
      await focused(page, id);
      assert.ok(
        await page.locator(`#${id}`).evaluate(
          (part) =>
            part.open !== false &&
            // The last parts of a page cannot reach the top of the screen.
            (Math.abs(part.getBoundingClientRect().top) < 80 ||
              Math.ceil(scrollY + innerHeight) >=
                document.documentElement.scrollHeight),
        ),
        `${from} scrolls to its part`,
      );
    }
    assert.equal(address(page), to);
    await close(page);
  }
}

/** The links change the view without a load, so the form keeps its values. */
async function clientSide(options) {
  const page = await open(options);
  const loads = [];
  page.on("request", (request) => {
    if (request.isNavigationRequest() || request.url().endsWith(".wasm"))
      loads.push(request.url());
  });
  await weight(page).fill("70");
  await go(page, VIEWS[1]);
  await page
    .getByRole("navigation", { name: "On this page" })
    .getByRole("link", { name: "Safety checks" })
    .click();
  await focused(page, "safety");
  assert.equal(address(page), "/docs/#safety");
  await go(page, VIEWS[2]);
  await page.goBack();
  await focused(page, "safety");
  assert.equal(address(page), "/docs/#safety");
  await go(page, VIEWS[0]);
  assert.equal(await weight(page).inputValue(), "70");
  assert.deepEqual(loads, [], "no page load and no second engine");
  await close(page);
}

/** The page for an unknown address. The host can serve it at any depth. */
async function notFound(options, label) {
  const html = fileOf("/404.html");
  assert.doesNotMatch(html, /<script/);
  for (const [, link] of html.matchAll(/(?:href|src)="([^"]*)"/g))
    assert.match(link, /^\//, "an address from the root");
  for (const colorScheme of ["light", "dark"]) {
    const page = await open({ ...options, colorScheme }, "/404.html");
    await page.getByRole("heading", { name: "Page not found" }).waitFor();
    await sound(page, `${label}, ${colorScheme}`);
    for (const [name, path] of [
      ["Calculator", "/"],
      ["Scenarios & formulas", "/docs/"],
    ]) {
      await page.getByRole("link", { name }).click();
      await page
        .getByRole("heading", {
          level: 1,
          name: VIEWS.find(([view]) => view === path)[3],
        })
        .waitFor();
      assert.equal(address(page), path);
      // A font that still loads would fail when the page closes.
      await page.evaluate(() => document.fonts.ready);
      await page.goto(`${origin}/404.html`);
    }
    await close(page);
  }
}

/** The keyboard and the system's own dark theme. */
async function keyboardAndSystemTheme() {
  const page = await open({ viewport: DESKTOP, colorScheme: "dark" });
  assert.equal(
    await page.evaluate(() => getComputedStyle(document.body).backgroundColor),
    "rgb(13, 20, 32)",
  );
  await page.keyboard.press("Tab");
  await page.keyboard.press("Enter");
  assert.equal(await page.evaluate(() => document.activeElement.id), "main");
  assert.equal(address(page), "/");
  await weight(page).focus();
  await page.keyboard.type("20");
  await page.keyboard.press("Tab");
  await page.keyboard.press("Space");
  await page.locator(".remaining").first().waitFor();
  assert.equal(await volume(page, "lidocaine", "1"), "6.00 ml");
  // The arrow keys go through the three answers, and the focus stays on them.
  await page.keyboard.press("ArrowRight");
  assert.ok(await page.getByRole("radio", { name: "Yes" }).isChecked());
  await page.keyboard.press("ArrowRight");
  const unknown = page.getByRole("radio", { name: "Unknown" });
  assert.ok(await unknown.isChecked());
  assert.ok(await unknown.evaluate((item) => item === document.activeElement));
  await page.keyboard.press("ArrowLeft");
  // A dose, a result and the way back, all without a pointer.
  await page.keyboard.press("Tab");
  await focused(page, "drug");
  await page.keyboard.type("Lidocaine");
  await page.keyboard.press("Tab");
  await page.keyboard.type("1");
  await page.keyboard.press("Tab");
  await page.keyboard.type("2");
  await page.keyboard.press("Enter");
  await focused(page, "volumes");
  assert.equal(await volume(page, "lidocaine", "1"), "4.00 ml");
  await page.keyboard.press("Tab");
  await focused(page, "row-lidocaine-1");
  await page.keyboard.press("Enter");
  await focused(page, "volumes");
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Enter");
  await focused(page, "row-lidocaine-1");
  await button(page, "Clear doses").focus();
  await page.keyboard.press("Enter");
  await focused(page, "decision-keep");
  await page.keyboard.press("Escape");
  await focused(page, "clear-doses");
  // Print keeps entry, recorded doses and volumes visible even at A4 width.
  await page.setViewportSize({ width: 794, height: 1123 });
  await page.emulateMedia({ media: "print" });
  for (const part of [".entry", ".history", ".answer"])
    assert.ok(
      await page.locator(part).isVisible(),
      `print keeps ${part} visible`,
    );
  // The buttons between the two parts of a phone are not on paper.
  for (const control of ["Manage doses", "Back to results"])
    assert.ok(!(await button(page, control).isVisible()), control);
  await page.emulateMedia({ media: "screen" });
  await close(page);
}

/** The shared page check: text size, touch targets, cut text and more. */
async function house() {
  const faults = [];
  const states = [
    ...VIEWS.map(([path, , , title]) => [
      path,
      (page) => page.getByRole("heading", { level: 1, name: title }).waitFor(),
      path,
    ]),
    [
      "formal proofs",
      async (page) => {
        await page.locator("#formal-proofs > summary").click();
        await page.locator("[data-theorem]").last().waitFor();
      },
      "/docs/",
    ],
    ["404", undefined, "/404.html"],
    [
      "comparison",
      async (page) => {
        await weight(page).fill("70");
        await answer(page, "No");
        await page.locator(".formulation").first().waitFor();
      },
    ],
    [
      "one result",
      async (page) => {
        await weight(page).fill("70");
        await answer(page, "Yes");
        await addDose(page, "Lidocaine", "1", "7");
        await page.getByRole("button", { name: /with Adrenaline 1%/ }).click();
        await page.locator(".focused").waitFor();
      },
    ],
    [
      "unknown history",
      async (page) => {
        await weight(page).fill("70");
        await answer(page, "Unknown");
      },
    ],
    [
      "draft above the limit",
      async (page) => {
        await exceeded(page);
        await show(page, "history");
        await page.getByRole("button", { name: /^Edit dose 2/ }).click();
      },
    ],
    [
      "recorded doses",
      async (page) => {
        await weight(page).fill("70");
        await answer(page, "Yes");
        await addDose(page, "Lidocaine", "1", "7");
        await show(page, "history");
      },
    ],
    ["above the limit", exceeded],
    [
      "question",
      async (page) => {
        await exceeded(page);
        await show(page, "history");
        await page.getByRole("button", { name: /^Remove dose 2/ }).click();
      },
    ],
    [
      "maximum dose",
      async (page) => {
        await weight(page).fill("120");
        await answer(page, "Yes");
        await addDose(page, "Levobupivacaine", "0.125", "500.5");
        await warning(page).waitFor();
      },
    ],
    [
      "rounded to zero",
      async (page) => {
        await weight(page).fill("70");
        await answer(page, "Yes");
        await addDose(page, "Lidocaine", "1", "20.999");
        await page.getByRole("button", { name: /^Lidocaine 1%/ }).click();
        await page.getByText("Calculation details").click();
      },
    ],
    [
      "rules",
      async (page) => {
        await button(page, "Rules").click();
        await page.locator("#rules").waitFor();
      },
    ],
  ];
  for (const [name, ready, path = "/"] of states) {
    const report = await checkUrl(origin + path, {
      browser,
      fonts: ["Source Sans 3", "Source Serif 4"],
      ready,
    });
    faults.push(...report.faults.map((fault) => `${name} ${faultLine(fault)}`));
  }
  assert.deepEqual(faults, [], "the page check of the design system");
}

try {
  browser = await chromium.launch({
    executablePath: await chromiumPath(),
    headless: true,
    args: ["--disable-dev-shm-usage"],
  });
  for (const viewport of SCREENS) {
    const label = `${viewport.width} by ${viewport.height}`;
    await calculator(optionsFor(viewport), `calculator, ${label}`);
    await corrections(optionsFor(viewport), `corrections, ${label}`);
  }
  for (const viewport of [PHONE, LANDSCAPE, DESKTOP])
    await isolation(
      optionsFor(viewport),
      `isolation, ${viewport.width} by ${viewport.height}`,
    );
  await oneStep();
  await longHistory();
  await onePhoneScreen();
  for (const viewport of [SMALL, PHONE, LANDSCAPE, DESKTOP])
    await largeText(viewport);
  for (const [viewport, label] of [
    [DESKTOP, "desktop"],
    [PHONE, "phone"],
    [SMALL, "small phone"],
  ]) {
    const options = optionsFor(viewport);
    await verification(options, `verification, ${label}`);
    await reference(options, `reference, ${label}`);
    await direct(options, `direct, ${label}`);
    await clientSide(options);
    await notFound(options, `not found, ${label}`);
  }
  await keyboardAndSystemTheme();
  await house();
  console.log("The calculator, docs, API and 404 pages passed.");
} finally {
  await browser?.close();
  await server.close();
  rmSync(scratch, { recursive: true, force: true });
}
