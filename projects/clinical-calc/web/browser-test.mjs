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
const SMALL = { width: 360, height: 740 };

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
async function go(page, [path, name, place, title]) {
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
  const [scroll, width] = await page.evaluate(() => [
    document.documentElement.scrollWidth,
    innerWidth,
  ]);
  assert.ok(scroll <= width, `${label}: ${scroll} px in ${width} px`);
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

/** The remaining volume of one strength, as the page shows it. */
const volume = (page, drug, strength) =>
  page
    .locator(`[data-drug="${drug}"] [data-strength="${strength}"] .remaining`)
    .innerText();
const volumes = (page) => page.locator(".remaining").allInnerTexts();
const answer = (page, name) => page.getByRole("radio", { name }).check();
const weight = (page) => page.getByLabel("Weight (kg)");
async function addDose(page, drug, strength, ml) {
  await page.getByLabel("Drug", { exact: true }).selectOption({ label: drug });
  await page.getByLabel("Strength (% w/v)").selectOption(strength);
  await page.getByLabel("Volume (ml)").fill(ml);
  await page.getByRole("button", { name: "Add dose" }).click();
}

async function calculator(options, label) {
  const page = await open(options);
  await sound(page, `${label}, empty`);

  await weight(page).fill("70");
  await answer(page, "No");
  assert.equal(await volume(page, "lidocaine", "1"), "21.00");
  assert.equal(await volume(page, "levobupivacaine", "0.25"), "56.00");
  assert.equal(await volume(page, "ropivacaine", "0.2"), "105.00");
  await soundInBoth(page, `${label}, no earlier dose`);

  await answer(page, "Yes");
  await page
    .getByText("Please enter each local anaesthetic dose given")
    .waitFor();
  assert.deepEqual(await volumes(page), []);

  await addDose(page, "Lidocaine", "1", "7");
  await page.getByText("33.34% used", { exact: false }).first().waitFor();
  assert.equal(await volume(page, "lidocaine", "1"), "14.00");
  assert.equal(await volume(page, "lidocaine_with_adrenaline", "1"), "32.66");
  assert.equal(await volume(page, "levobupivacaine", "0.25"), "37.33");
  assert.equal(await volume(page, "ropivacaine", "0.2"), "70.00");
  const [bar, used] = await page.evaluate(() =>
    [".bar-all", ".bar-used"].map(
      (part) => document.querySelector(part).getBoundingClientRect().width,
    ),
  );
  assert.ok(Math.abs(used / bar - 0.3334) < 0.005, "the bar shows the share");
  await page.getByText("Calculation details").click();
  assert.ok(await page.getByText("98/3").first().isVisible());
  await soundInBoth(page, `${label}, calculation details`);
  await page.getByText("Calculation details").click();

  // A second dose that is typed or refused, and not added, hides the volumes.
  const committed = await volumes(page);
  assert.equal(committed.length, 9);
  const paused = page.getByText("Results paused — unadded dose");
  const discard = async () => {
    await paused.waitFor();
    assert.deepEqual(await volumes(page), []);
    await soundInBoth(page, `${label}, paused`);
    await page.getByRole("button", { name: "Discard draft" }).click();
    await page.locator(".remaining").first().waitFor();
    assert.equal(await paused.count(), 0);
    assert.deepEqual(await volumes(page), committed);
    assert.equal(await page.getByLabel("Volume (ml)").inputValue(), "");
  };
  await page.getByLabel("Volume (ml)").fill("10");
  await discard();
  await addDose(page, "Levobupivacaine", "0.5", "ten");
  await page.getByText("Dose 2: please enter a volume").waitFor();
  await discard();

  // Exactly the maximum: 7 ml and 14 ml of 1% Lidocaine for 70 kg.
  await addDose(page, "Lidocaine", "1", "14");
  await page.getByRole("alert").getByText("Limit reached").waitFor();
  assert.equal(await page.getByText("Limit exceeded").count(), 0);
  await soundInBoth(page, `${label}, maximum reached`);
  await page.getByRole("button", { name: /^Remove dose 2/ }).click();

  await addDose(page, "Levobupivacaine", "0.5", "30");
  await page.getByRole("alert").getByText("Limit exceeded").waitFor();
  const zero = await volumes(page);
  assert.equal(zero.length, 9);
  for (const text of zero) assert.match(text, /^Limit exceeded\s+0\.00$/);
  assert.doesNotMatch(
    await page.locator("main").innerText(),
    /[-−]\d+(\.\d+)? ml/,
  );
  await soundInBoth(page, `${label}, exceeded`);

  await page.getByRole("button", { name: /^Remove dose 2/ }).click();
  assert.equal(await page.getByRole("alert").count(), 0);
  assert.equal(await volume(page, "lidocaine", "1"), "14.00");

  await weight(page).fill("121");
  await page
    .locator("#weight-note")
    .getByText("Please enter a weight between 5 and 120 kg")
    .waitFor();
  assert.deepEqual(await volumes(page), []);
  await soundInBoth(page, `${label}, refused weight`);
  await close(page);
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
  await page.getByText("Test scenario").waitFor();
  assert.equal(address(page), "/");
  assert.equal(await weight(page).inputValue(), "70");
  await page.getByRole("alert").getByText("142.86%").waitFor();
  assert.equal((await volumes(page)).length, 9);
  await soundInBoth(page, `${label}, loaded scenario`);

  await page.getByRole("link", { name: "Back to scenario" }).click();
  await focused(page, id);
  assert.equal(address(page), `/docs/#${id}`);
  assert.ok(await page.locator(`#${id} details`).evaluate((item) => item.open));
  await page.goBack();
  await page.getByText("Test scenario").waitFor();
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
  assert.equal(await volume(page, "lidocaine", "1"), "6.00");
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
      "paused results",
      async (page) => {
        await weight(page).fill("70");
        await answer(page, "Yes");
        await addDose(page, "Lidocaine", "1", "7");
        await page.getByLabel("Volume (ml)").fill("10");
        await page.getByRole("button", { name: "Discard draft" }).waitFor();
      },
    ],
    [
      "maximum dose",
      async (page) => {
        await weight(page).fill("120");
        await answer(page, "Yes");
        await addDose(page, "Levobupivacaine", "0.125", "500.5");
        await page.getByRole("alert").waitFor();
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
  for (const [viewport, label] of [
    [DESKTOP, "desktop"],
    [PHONE, "phone"],
    [SMALL, "small phone"],
  ]) {
    const options = { viewport, hasTouch: viewport !== DESKTOP };
    await calculator(options, `calculator, ${label}`);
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
