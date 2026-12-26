// The living brief, against the kit and against the five templates. A freeze
// copies the brief to the artifact service, and a model gets that copy.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { build } from "../build.mjs";
import { KIT_CSS, STATES } from "./rules.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const brief = read("../brief.md").trimEnd();
const names = JSON.parse(read("../pages/templates.json"));
const templates = Object.entries(names).map(([name, file]) => [
  name,
  read(`../pages/${file}`),
]);

const kit = build();
const css = kit["kit.css"].replace(/url\(".*?"\)|\/\*[\s\S]*?\*\//g, "");
const js = kit["kit.js"].replace(/\/\*[\s\S]*?\*\/|(?<!:)\/\/.*/g, "");

const unique = (list) => [...new Set(list)].sort();
const all = (text, pattern) =>
  [...text.matchAll(pattern)].map((match) => match[1]);
const text = (html) =>
  html
    .replace(/<[^>]*>/g, "")
    .replace(/&[#\w]+;/g, " ")
    .replace(/\s+/g, " ")
    .trim();

/** The lines of a part of the brief, by the start of its first line. */
function part(title) {
  const found = brief
    .split("\n\n")
    .filter((block) => block.startsWith(title))
    .map((block) => block.split("\n").slice(1));
  assert.equal(found.length, 1, title);
  return found[0];
}

/** The list of a line such as "- Elements: style, svg." */
function listed(lines, title) {
  const line = lines.find((each) => each.startsWith(`- ${title}: `));
  assert.ok(line, title);
  return line.slice(title.length + 4, line.indexOf(".")).split(", ");
}

// The class names and the attributes that the brief writes, such as
// div.stat[.lead] and li.node[data-role="focal"].
const plain = brief.replace(/"[^"]*"/g, '""');
const classes = unique(all(plain, /(?<=[a-z\][ ])\.([a-z][\w-]*)/g));
const attributes = unique([
  ...all(plain, /\[([a-z][\w-]*)(?==|\])/g),
  ...all(plain, /\b(data-[a-z][a-z-]*)/g),
]);

/** The filters of a board. A row has an attribute with the name of each. */
const keys = templates.flatMap(([, html]) =>
  all(html, /\sdata-filter="(\w+)"/g).map((key) => `data-${key}`),
);

test("the brief is one short string with no colour value", () => {
  const lines = brief.split("\n");
  assert.ok(lines.length < 120, `${lines.length} lines`);
  assert.doesNotMatch(brief, /```|~~~|^\s*\|/m, "a code fence or a table");
  assert.doesNotMatch(
    brief,
    /#[\da-f]{3,8}\b|\b(?:rgb|hsl|hwb|lab|lch|oklab|oklch|color)a?\(/i,
  );
  assert.doesNotMatch(brief, /--[a-z]|var\(/, "the name of a colour role");
});

test("each class of the brief is a class of the kit", () => {
  assert.ok(classes.length > 50, classes.join());
  const inCss = new Set(all(css, /\.([a-z][\w-]*)/g));
  assert.deepEqual(
    classes.filter(
      (name) => !inCss.has(name) && !new RegExp(`["'.]${name}\\b`).test(js),
    ),
    [],
  );
});

test("each attribute of the brief is one that the kit reads", () => {
  assert.ok(attributes.length > 30, attributes.join());
  // A script reads data-focal-at by its name or as focalAt of a dataset, which
  // chart.js keeps in `set`.
  const inKit = (name) => {
    const key = name
      .slice("data-".length)
      .replace(/-(\w)/g, (_, letter) => letter.toUpperCase());
    const inScript = [
      `\\b${name}(?![\\w-])`,
      `\\b(?:dataset|set)\\.${key}\\b`,
      `\\{[^{}]*\\b${key}\\b[^{}]*\\} = \\w+\\.dataset`,
      `"${key}" in \\w+\\.dataset`,
    ].join("|");
    return (
      new RegExp(`\\[${name}[\\]=]|attr\\(${name}\\)`).test(css) ||
      new RegExp(inScript).test(js)
    );
  };
  // An attribute of HTML itself is right when a template uses it.
  const inPage = (name) =>
    templates.some(([, html]) => new RegExp(`\\s${name}[\\s=>]`).test(html));
  assert.deepEqual(
    attributes.filter((name) =>
      name.startsWith("data-")
        ? !inKit(name) && !keys.includes(name)
        : !inPage(name),
    ),
    [],
  );
});

test("the states and the chart forms of the brief are those of the kit", () => {
  const words = /^- A state is a mark with its word: (.*?)\./m.exec(brief)[1];
  assert.deepEqual(words.split(/, | or /), Object.values(STATES));
  const values = (name) =>
    all(brief, new RegExp(`\\[${name}="([\\w|]+)"\\]`, "g")).flatMap((value) =>
      value.split("|"),
    );
  const marks = /span\.state\[data-state="([\w|]+)"\]/.exec(brief)[1];
  assert.deepEqual(marks.split("|"), Object.keys(STATES));
  const inCss = all(css, /\[data-state="(\w+)"\]/g);
  assert.ok(values("data-state").includes("next"));
  assert.deepEqual(
    values("data-state").filter((state) => !inCss.includes(state)),
    [],
  );
  assert.deepEqual(
    values("data-chart").sort(),
    unique(all(js, /charts\.set\(\s*"(\w+)"/g)),
  );
});

test("the brief has the series limit of each chart form", () => {
  const line = /^- One series .*? limit for its series: (.*?)\./m.exec(
    brief,
  )[1];
  // A form with no number of its own takes one series.
  assert.match(js, /form\.series \?\? 1\b/);
  const limits = [...js.matchAll(/charts\.set\(\s*"(\w+)",\s*\{([^}]*)/g)].map(
    ([, form, rest]) => `${form} ${/\bseries: (\d+)/.exec(rest)?.[1] ?? 1}`,
  );
  assert.deepEqual(line.split(", ").sort(), limits.sort());
});

test("a state mark of a page has a word of the brief, and a page has one foot", () => {
  const other = /"([^"]+)" is the one other word that a state mark takes/.exec(
    brief,
  )[1];
  const words = new Set();
  for (const file of readdirSync(new URL("../pages", import.meta.url))) {
    if (!file.endsWith(".html")) continue;
    const html = read(`../pages/${file}`);
    assert.equal(all(html, /<(footer)\b/g).length, 1, file);
    for (const [, state, word] of html.matchAll(
      /\sclass="state" data-state="(\w+)"\s*>([^<]*)/g,
    ))
      if (word.trim() !== STATES[state]) words.add(word.trim());
  }
  assert.deepEqual([...words], [other]);
});

test("the brief and templates.json name the same templates", () => {
  const pick = all(part("Pick the archetype:").join("\n"), /\((\w+)\)$/gm);
  const other = all(brief, /[Tt]emplate "(\w+)"/g);
  assert.deepEqual(unique([...pick, ...other]), Object.keys(names).sort());
  assert.deepEqual(
    all(part("The first phone screen").join("\n"), /^- (\w+):/gm),
    pick,
  );
  const kinds = part("Seven kinds of page");
  assert.equal(kinds.length, 7);
  for (const kind of kinds)
    assert.ok(pick.includes(/^- [\w -]+: (\w+), with /.exec(kind)?.[1]), kind);
});

test("the brief names each class and attribute of a template", () => {
  for (const [name, html] of templates) {
    const used = all(html, /\sclass="([^"]*)"/g).flatMap((c) => c.split(/\s+/));
    assert.deepEqual(
      unique(used).filter((each) => !classes.includes(each)),
      [],
      name,
    );
    assert.deepEqual(
      unique(all(html, /\s(data-[a-z-]+)(?=[\s=>])/g)).filter(
        (each) => !attributes.includes(each) && !keys.includes(each),
      ),
      [],
      name,
    );
  }
});

test("a template keeps the rules of the brief that a test can count", () => {
  const within = (words, [least, most], name) => {
    const count = words.split(" ").length;
    assert.ok(count >= least && count <= most, `${name}: ${count}: ${words}`);
  };
  for (const [name, html] of templates) {
    const texts = (pattern) => all(html, pattern).map(text);
    assert.match(texts(/<h1>([\s\S]*?)<\/h1>/g).join(), /\d|\bfive\b/, name);
    for (const title of texts(/<h2>([\s\S]*?)<\/h2>/g))
      within(title, [2, 6], name);
    for (const claim of texts(/class="claim">([\s\S]*?)<\/figcaption>/g))
      within(claim, [8, 14], name);
    for (const callout of texts(/<aside[\s\S]*?<p>([\s\S]*?)<\/p>/g))
      assert.ok(callout.split(/[.?!](?:\s|$)/).length <= 3, callout);
    // Each as-of time says its age, in the hero and in the foot.
    const times = texts(/<dt>As of<\/dt>\s*<dd>([\s\S]*?)<\/dd>/g);
    const ages = all(
      html,
      /<dt>As of<\/dt>\s*<dd>\s*<time\s+datetime="[^"]+"\s+data-fresh="(\w+)"/g,
    );
    assert.ok(times.length, name);
    assert.equal(ages.length, times.length, name);
  }
});

// What a page does not write. The brief has the same lists.
const ELEMENTS =
  "style svg math iframe frame object embed applet portal noscript base font center marquee blink big tt strike basefont".split(
    " ",
  );
const ATTRIBUTES =
  "style align valign bgcolor background border cellpadding cellspacing color face hspace vspace nowrap".split(
    " ",
  );
const SIZES = ["width", "height"];
const SIZED =
  "table caption colgroup col thead tbody tfoot tr th td hr pre".split(" ");
const KIT_JS = KIT_CSS.replace(/css$/, "js");

/** Each thing in the page that a page does not write. */
function refused(html) {
  const page = html.replace(/<!--[\s\S]*?-->/g, "");
  const found = [];
  let styles = 0;
  for (const [, tag, rest] of page.matchAll(
    /<([a-z][\w-]*)((?:"[^"]*"|'[^']*'|[^"'>])*)>/gi,
  )) {
    const element = tag.toLowerCase();
    const values = new Map(
      [
        ...rest.matchAll(
          /([^\s"'=<>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?/g,
        ),
      ].map(([, name, ...value]) => [
        name.toLowerCase(),
        value.find((each) => each !== undefined) ?? "",
      ]),
    );
    if (ELEMENTS.includes(element)) found.push(element);
    for (const [name, value] of values) {
      if (
        ATTRIBUTES.includes(name) ||
        (SIZES.includes(name) && SIZED.includes(element)) ||
        name.startsWith("on") ||
        name === "http-equiv"
      )
        found.push(`${element} ${name}`);
      if (/^\s*javascript:/i.test(value)) found.push(`${element} javascript:`);
    }
    if (element === "script" && values.get("src") !== KIT_JS)
      found.push("script");
    if (element === "link") {
      styles += 1;
      if (
        values.get("rel") !== "stylesheet" ||
        values.get("href") !== KIT_CSS ||
        values.has("media") ||
        values.has("disabled")
      )
        found.push("link");
    }
  }
  if (
    all(page, /<script\b[^>]*>([^<]+)/gi)
      .join("")
      .trim()
  )
    found.push("script text");
  if (styles !== 1) found.push(`${styles} links`);
  return found;
}

test("the brief lists what a page does not write", () => {
  const lines = part("What a page does not write:");
  assert.deepEqual(listed(lines, "Elements"), ELEMENTS);
  assert.deepEqual(listed(lines, "Attributes"), ATTRIBUTES);
  assert.deepEqual(
    listed(lines, "Attributes on a part of a table, an hr or a pre"),
    SIZES,
  );
  assert.match(lines.join("\n"), /javascript:/);
  assert.match(lines.join("\n"), /http-equiv.*no media and no disabled/);
});

test("a template has nothing that a page does not write", () => {
  for (const [name, html] of templates)
    assert.deepEqual(refused(html), [], name);
});

test("planted: each thing that a page does not write", () => {
  const link = `<link rel="stylesheet" href="${KIT_CSS}">`;
  const good = `${link}<script defer src="${KIT_JS}"></script><!-- <svg> --><p data-style="1">The color</p><input width="9">`;
  assert.deepEqual(refused(good), []);
  const cases = [
    ...ELEMENTS.map((name) => [`<${name.toUpperCase()}>`, name]),
    ...ATTRIBUTES.map((name) => [`<p ${name}=1>`, `p ${name}`]),
    ...SIZED.flatMap((tag) =>
      SIZES.map((name) => [`<${tag} ${name}="1">`, `${tag} ${name}`]),
    ),
    ["<script src='own.js'></script>", "script"],
    [`<script src="${KIT_JS}">go()</script>`, "script text"],
    ["<p onclick='go()'>", "p onclick"],
    ["<a href=' JavaScript:go()'>", "a javascript:"],
    ["<form action=javascript:go()>", "form javascript:"],
    ["<meta http-equiv='refresh'>", "meta http-equiv"],
  ];
  for (const [html, fault] of cases)
    assert.deepEqual(refused(good + html), [fault], html);
  for (const own of ["media='print'", "disabled"])
    assert.deepEqual(refused(link.replace(">", ` ${own}>`)), ["link"]);
  assert.deepEqual(refused(link + link), ["2 links"]);
});
