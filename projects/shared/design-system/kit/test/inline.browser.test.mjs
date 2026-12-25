// The built example in the two chat hosts of chat-host.mjs, at the width of a
// phone and of a desktop. The reader prefers the other scheme each time,
// because a thread can differ from the system.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { faultLine, LIMITS } from "../../check/check.mjs";
import { pageTools } from "../../check/page-tools.mjs";
import { TOKENS } from "../build.mjs";
import { BRIDGE, inline } from "../inline.mjs";
import { openPage } from "./browser.mjs";
import { HOSTS, inHost, POLICY } from "./chat-host.mjs";

const read = (path) =>
  readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const html = inline(read("inline/figure.html"));
const FRAME_URL = "http://frame.test/";
const SCHEMES = Object.keys(HOSTS);
const STATES = SCHEMES.flatMap((scheme) =>
  [360, 728].map((width) => ({ scheme, width })),
);

let browser;
/** The browser that all the files of this target share. */
async function shared() {
  if (!browser) {
    const page = await openPage("<!doctype html><title>Lab</title>");
    browser = page.context().browser();
    await page.context().close();
  }
  return browser;
}

/** Opens a document in a host, calls `use` with its page, and returns the
    result with each request and each error of the page. */
async function inFrame(
  document,
  { scheme, width, script = true },
  use = () => {},
) {
  const context = await (
    await shared()
  ).newContext({
    viewport: { width, height: 844 },
    isMobile: width < 480,
    hasTouch: width < 480,
    colorScheme: scheme === "light" ? "dark" : "light",
    javaScriptEnabled: script,
  });
  const requests = [];
  const errors = [];
  try {
    await context.route("**/*", (route) => {
      const url = route.request().url();
      if (url === FRAME_URL)
        return route.fulfill({
          contentType: "text/html; charset=utf-8",
          headers: { "content-security-policy": POLICY },
          body: inHost(document, scheme),
        });
      requests.push(url);
      return route.abort("blockedbyclient");
    });
    const page = await context.newPage();
    page.on("pageerror", (error) => errors.push(String(error)));
    page.on("console", (message) => {
      if (message.type() === "error") errors.push(message.text());
    });
    await page.goto(FRAME_URL);
    await page.evaluate(() => document.fonts.ready.then(() => {}));
    return { result: await use(page), requests, errors };
  } finally {
    await context.close();
  }
}

/** The faults of the page checks that apply to a frame. The thread paints the
    ground behind a frame, so this paints it on the root. */
async function faultsIn(document, { scheme, width }) {
  const painted = document.replace(
    "</head>",
    "<style>html { background: var(--background) }</style></head>",
  );
  const options = {
    width,
    phone: width < 480,
    tick: ".tick",
    limits: LIMITS,
  };
  const { result, requests, errors } = await inFrame(
    painted,
    { scheme, width },
    async (page) => {
      const tools = await page.evaluateHandle(pageTools, options);
      return tools.evaluate((t) => t.audit());
    },
  );
  return [
    ...result.map((fault) =>
      faultLine({ ...fault, state: { width, theme: scheme } }),
    ),
    ...requests.map((request) => `request: ${request}`),
    ...errors,
  ];
}

test("the example has no fault in the four frames", async () => {
  for (const state of STATES) assert.deepEqual(await faultsIn(html, state), []);
});

test("planted: a request, and the text size of the host", async () => {
  const [state] = STATES;
  const asks = html.replace(
    "</figure>",
    '<img alt="" src="https://example.com/a.png"></figure>',
  );
  const lines = await faultsIn(asks, state);
  assert.ok(lines.includes("request: https://example.com/a.png"), lines.join());
  const small = await faultsIn(
    html.replace("  font-size: 100%;\n}\nhtml,", "}\nhtml,"),
    state,
  );
  assert.ok(
    small.some((line) => /type-floor: p\.source .* 12\.3 px/.test(line)),
    small.join("\n"),
  );
});

test("the frame has no ground of its own, and asks for no file", async () => {
  for (const state of STATES)
    for (const script of [true, false]) {
      const { result, requests } = await inFrame(
        html,
        { ...state, script },
        (page) =>
          page.evaluate(() =>
            [document.documentElement, document.body].map((element) => {
              const { backgroundColor, backgroundImage } =
                getComputedStyle(element);
              return `${backgroundColor} ${backgroundImage}`;
            }),
          ),
      );
      assert.deepEqual(result, Array(2).fill("rgba(0, 0, 0, 0) none"));
      assert.deepEqual(requests, []);
    }
});

test("each role has the value of the thread's scheme", async () => {
  const roles = read(TOKENS)
    .split("}")[0]
    .matchAll(/^ {2}(--[\w-]+): (.*);$/gm);
  const house = [...roles].map((match) => match.slice(1));
  const bridge = read(BRIDGE);
  for (const scheme of SCHEMES) {
    const { variables } = HOSTS[scheme];
    const want = house.map(([name, value]) => {
      // A value that reads the host: one variable, or a mix of two.
      const [, host] =
        new RegExp(`^  ${name}: (.*var\\(--.*);$`, "m").exec(bridge) ?? [];
      const pair = /^light-dark\((.*), (.*)\)$/.exec(value);
      return [
        name,
        host
          ? host.replace(/var\(--([\w-]+)\)/g, (_, each) => variables[each])
          : (pair?.[SCHEMES.indexOf(scheme) + 1] ?? value),
      ];
    });
    const { result } = await inFrame(html, { scheme, width: 360 }, (page) =>
      page.evaluate((all) => {
        const probe = document.body.appendChild(document.createElement("i"));
        const colour = (value) => {
          probe.style.color = value;
          return getComputedStyle(probe).color;
        };
        return all.map(([name, value]) => [
          name,
          colour(`var(${name})`),
          colour(value),
        ]);
      }, want),
    );
    assert.ok(result.length > 30);
    for (const [name, has, wants] of result)
      assert.equal(has, wants, `${scheme} ${name}`);
  }
});

/** Runs in the page: the drawing, its labels and the table. */
function chartOf() {
  const svg = document.querySelector(".chart svg");
  const table = document.querySelector("table[data-chart]");
  const boxOf = (element) => {
    const { left, top, right, bottom } = element.getBoundingClientRect();
    return [left, top, right, bottom];
  };
  return {
    svg: svg && boxOf(svg),
    plot: svg && boxOf(svg.parentElement),
    figure: boxOf(document.querySelector("figure")),
    points: document.querySelectorAll(".point").length,
    line: svg && getComputedStyle(svg.querySelector(".series-line")).stroke,
    font: getComputedStyle(document.querySelector("p")).fontFamily,
    labels: [...(svg?.querySelectorAll("text") ?? [])].map((text) => [
      text.textContent,
      boxOf(text),
    ]),
    table: boxOf(table.closest(".chart-table") ?? table),
    text: table.innerText,
  };
}

test("the chart draws in the frame, in the colour of the thread and with labels that do not touch", async () => {
  const focal = { light: "rgb(217, 46, 68)", dark: "rgb(255, 115, 132)" };
  for (const state of STATES) {
    const { result: chart } = await inFrame(html, state, (page) =>
      page.evaluate(chartOf),
    );
    assert.equal(chart.points, 5);
    assert.equal(chart.line, focal[state.scheme]);
    assert.match(chart.font, /system-ui/);
    assert.deepEqual(
      [chart.plot[0], chart.plot[2]],
      [chart.figure[0], chart.figure[2]],
    );
    const texts = chart.labels.map(([text]) => text);
    for (const text of ["1.9", "1.4", "target 1.5", "severity rule narrowed"])
      assert.ok(texts.includes(text), `${state.width}: ${texts.join()}`);
    chart.labels.forEach(([text, a], i) => {
      assert.ok(a[0] >= chart.svg[0] - 1 && a[2] <= chart.svg[2] + 1, text);
      for (const [other, b] of chart.labels.slice(i + 1))
        assert.ok(
          a[0] >= b[2] || b[0] >= a[2] || a[1] >= b[3] || b[1] >= a[3],
          `${state.width}: "${text}" touches "${other}"`,
        );
    });
  }
});

test("a colourway on the figure replaces the data hues", async () => {
  const jasper = html.replace(
    '<figure class="figure"',
    '<figure class="figure" data-colourway="jasper"',
  );
  const { result } = await inFrame(jasper, STATES[0], (page) =>
    page.evaluate(chartOf),
  );
  assert.equal(result.line, "rgb(248, 93, 46)");
});

test("without script the table shows, and with script the drawing hides it", async () => {
  for (const state of STATES) {
    const { result: still } = await inFrame(
      html,
      { ...state, script: false },
      (page) => page.evaluate(chartOf),
    );
    assert.equal(still.svg, null);
    assert.ok(still.table[2] - still.table[0] > 300);
    assert.match(still.text, /W47\s+2\.6[\s\S]*W51\s+1\.4/);
    const { result: drawn } = await inFrame(html, state, (page) =>
      page.evaluate(chartOf),
    );
    assert.ok(drawn.table[2] - drawn.table[0] <= 1);
  }
});
