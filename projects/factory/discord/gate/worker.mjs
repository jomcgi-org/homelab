// The child: measures one page in a browser of its own, and ends. The request
// is on stdin. Each line on stdout is a state that starts, and the last line
// is the answer. An error that nothing catches ends the process without an
// answer, and the parent names it `crash`.
import "./group.mjs";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { text } from "node:stream/consumers";
import { launchBrowser } from "../../../shared/design-system/check/browser.mjs";
import {
  checkPage,
  LIB_URL,
} from "../../../shared/design-system/check/check.mjs";
import { checked, choose, stopped } from "./answer.mjs";

/** The stylesheets whose font families must load on a page that links them. */
const SHEETS = ["kit.css", "house-3.css"];

/** The font families that this page must load. */
function fontsOf(html, libDir) {
  return SHEETS.flatMap((name) => {
    const file = join(libDir, name);
    const url = RegExp.escape(LIB_URL + name);
    const link = new RegExp(`href\\s*=\\s*["']?${url}`, "i");
    if (!link.test(html) || !existsSync(file)) return [];
    const faces = readFileSync(file, "utf8").matchAll(
      /@font-face\s*\{[^}]*?font-family:\s*"([^"]+)"/g,
    );
    const fonts = [...new Set(Array.from(faces, (match) => match[1]))];
    if (!fonts.length) throw new Error(`${name} has no font family`);
    return fonts;
  });
}

const write = (value) =>
  new Promise((resolve, reject) => {
    process.stdout.write(`${JSON.stringify(value)}\n`, (error) =>
      error ? reject(error) : resolve(),
    );
  });

/** The value and the limit of the fault of a page that stopped its check. */
function reason(check, error, timeout) {
  switch (check) {
    case "time-limit":
      return ["not finished", `${timeout / 1000} s for one state`];
    case "navigation":
      return ["the page left its address or loaded again", "one load"];
    case "crash":
      return ["the page ended", "no crash"];
    default:
      return [String(error.name).slice(0, 100), "a measurement"];
  }
}

const request = JSON.parse(await text(process.stdin));
const { folder, html, screens, timeout } = request;
const libDir = join(folder, "lib");
const browser = await launchBrowser();

// The library makes one context with a colour scheme for each state.
let state;
const open = browser.newContext.bind(browser);
browser.newContext = async (options) => {
  if (options?.colorScheme) {
    state = { width: options.viewport.width, theme: options.colorScheme };
    await write({ state });
  }
  return open(options);
};

async function measure() {
  try {
    return await checkPage(html, {
      policy: readFileSync(join(folder, "policy.txt"), "utf8"),
      libDir,
      fonts: fontsOf(html, libDir),
      screens,
      timeout,
      browser,
    });
  } catch (error) {
    // Without a state, no page is the reason.
    if (!error.state) throw error;
    const check =
      error.check ?? (browser.isConnected() ? "not-measured" : "crash");
    const [last] = stopped(
      check,
      error.state,
      ...reason(check, error, timeout),
    ).faults;
    error.result.faults.push(last);
    return error.result;
  }
}

const report = await measure();
const pictures = choose(report.screens, request);
const answer = checked(
  {
    faults: report.faults,
    screens: pictures.map((one) => ({
      ...one,
      png: one.png.toString("base64"),
    })),
    omitted: report.screens.length - pictures.length,
  },
  request,
);
await write(
  answer ??
    stopped("not-measured", state, "a wrong or too large value", "a report"),
);
// The parent ends this process and its browser when it has the answer.
process.exit(0);
