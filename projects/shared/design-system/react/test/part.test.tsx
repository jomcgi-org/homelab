import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import {
  Callout,
  Part,
  type PartProps,
  type PartTime,
  Rows,
  Stats,
} from "../src/index.ts";
import {
  ageOf,
  CAUSES,
  FORMS,
  follow,
  type Load,
  loadOf,
  NO_CAUSE,
  type Said,
  SILENT,
  spanOf,
  timeOf,
  WAIT,
} from "../src/load.ts";
import { filesOf, read } from "./files.ts";
import { calloutMarkup, Callouts, PLAIN_CALLOUTS } from "./part-page.tsx";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** What the script of the kit has for the data states. */
const kit = new Function(
  "Kit",
  `${read("kit/src/script/part.js")}
  return { WAIT, CAUSES, NO_CAUSE, LOADS, FORMS, spanOf, timeOf, ageOf };`,
)({ piece() {} });

test("the words, the causes and the forms are those of the kit", () => {
  expect(WAIT).toBe(kit.WAIT);
  expect([...CAUSES]).toEqual([...kit.CAUSES]);
  expect(NO_CAUSE).toBe(kit.NO_CAUSE);
  for (const load of [...kit.LOADS, "ready", "", undefined])
    expect(loadOf(load)).toBe(kit.LOADS.find((each: string) => each === load));
  for (const [name, form] of Object.entries(FORMS))
    expect(form).toBe(kit.FORMS[name][1]);
  for (const size of [MINUTE, HOUR, DAY, 61 * DAY, 731 * DAY])
    for (const ms of [size - 1, size, 5 * size, 47 * size])
      expect(ageOf(ms)).toBe(kit.ageOf(ms));
});

test("a span and a time have the forms of the kit", () => {
  for (const text of ["PT15M", "PT1H", "P7D", "PT0M"])
    expect(spanOf(text)).toBe(kit.spanOf(text));
  for (const text of ["", "15", "15M", "P1H", "PT7D", "P7D ", "PT1.5H"])
    expect(spanOf(text)).toBeUndefined();
  expect(timeOf("2026-12-22T09:08Z")).toBe(Date.UTC(2026, 11, 22, 9, 8));
  for (const text of ["2026-12-22T10:08+01:00", "2028-02-29T00:00:01.5Z"])
    expect(timeOf(text)).toBe(kit.timeOf(text));
  for (const text of [
    ...["", "09:08", "2026-12-22", "2026-12-22T09:08", "2026-13-05T09:08Z"],
    ...["2026-02-30T09:08Z", "2027-02-29T09:08Z", "2026-12-22T25:08Z"],
  ]) {
    expect(timeOf(text), text).toBeUndefined();
    expect(kit.timeOf(text), text).toBeUndefined();
  }
  expect(spanOf(undefined)).toBeUndefined();
  expect(timeOf(undefined)).toBeUndefined();
});

/** What the state place says after each step. A step is a state, "waited", or
 * the age of the data in minutes. */
function told(...steps: (Load | "waited" | number)[]) {
  const now = Date.UTC(2026, 11, 22, 12);
  let said: Said = SILENT;
  return steps.map((step) => {
    const isAge = typeof step === "number";
    said = follow(
      said,
      step === "waited"
        ? step
        : {
            load: isAge ? undefined : step,
            at: isAge ? now - step * MINUTE : undefined,
            fresh: 15 * MINUTE,
            now,
          },
    );
    return said.words;
  });
}

test.each([
  ["loading to fresh", ["loading", "waited", 0], ["", "Loading", ""]],
  ["loading to empty", ["loading", "waited", "empty"], ["", "Loading", ""]],
  [
    "loading to failed, and again",
    ["loading", "failed", "loading", "failed"],
    ["", "Did not load", "", "Did not load, 2 tries"],
  ],
  ["fresh to late to fresh", [15, 16, 0], ["", "16 min old", ""]],
  [
    "an answer starts the count of tries again",
    ["failed", "loading", "empty", "loading", "failed"],
    ["Did not load", "", "", "", "Did not load"],
  ],
  ["a wait that ends too late", ["loading", 0, "waited"], ["", "", ""]],
  // React can run an effect two times.
  [
    "a state that comes two times",
    ["failed", "failed"],
    ["Did not load", "Did not load"],
  ],
] as [string, (Load | "waited" | number)[], string[]][])(
  "the state place follows the diagram: %s",
  (_, steps, words) => {
    expect(told(...steps)).toEqual(words);
  },
);

const render = (part: React.ReactNode) => renderToStaticMarkup(part);
const HEAD =
  '<div class="section-head"><h2>Work</h2><span class="head-fact">today</span><span class="state load" role="status"></span></div>';
const WHY = '<p class="why">No item is in work.</p>';
const section = (attributes: string, body: string) =>
  `<section class="section" data-part="work"${attributes}>${HEAD}<div class="section-body">${body}</div></section>`;
const work = {
  ...{ name: "work", title: "Work", fact: "today" },
  why: "No item is in work.",
};
const LIST = '<ul class="rows" aria-label="Work"></ul>';
const list = <Rows label="Work" />;

test("a chapter gives the markup of the kit for each state", () => {
  expect(
    render(
      <Part {...work} load="loading" fresh="PT15M">
        {list}
      </Part>,
    ),
  ).toBe(section(' data-load="loading" data-fresh="PT15M"', LIST + WHY));
  expect(
    render(
      <Part {...work} load="empty">
        {list}
      </Part>,
    ),
  ).toBe(section(' data-load="empty"', LIST + WHY));
  expect(
    render(
      <Part {...work} at="2026-12-22T09:08Z" fresh="PT1H">
        {list}
      </Part>,
    ),
  ).toBe(section(' data-at="2026-12-22T09:08Z" data-fresh="PT1H"', LIST + WHY));
  expect(
    render(
      <Part {...work} load="failed" cause="access" onRetry={() => {}}>
        {list}
      </Part>,
    ),
  ).toBe(
    section(
      ' data-load="failed" data-cause="access" data-retry=""',
      `<div class="fail"><p>You do not have access to this data.</p><button class="btn" type="button" aria-label="Try again: work">Try again</button></div>${LIST}${WHY}`,
    ),
  );
  expect(render(<Part {...work} load="failed" />)).toContain(
    '<div class="fail"><p>The cause is not known.</p></div>',
  );
});

test("on a server a figure with no data has the table of the kit", () => {
  const figure = (given: Partial<PartProps>) =>
    render(
      <Part
        {...({ name: "trend", source: "A source", ...given } as PartProps)}
      />,
    );
  const SOURCE =
    '<p class="source">A source<span class="state load" role="status"></span></p></figure>';
  expect(figure({ load: "loading" })).toBe(
    `<figure class="figure" data-part="trend" data-load="loading"><figcaption class="claim"></figcaption><table class="table" data-chart="line" aria-hidden="true"></table>${SOURCE}`,
  );
  expect(figure({ load: "empty", why: "No slot." })).toContain(
    `</table><p class="why">No slot.</p>${SOURCE}`,
  );
  expect(figure({ claim: "It rose", comment: "Why", chart: <svg /> })).toBe(
    `<figure class="figure" data-part="trend"><figcaption class="claim">It rose</figcaption><p class="comment">Why</p><div class="chart"><div class="chart-plot"><svg></svg></div></div>${SOURCE}`,
  );
});

test("the root of a part takes className, id and aria-*", () => {
  const given = {
    ...{ className: "mine", id: "one", "aria-label": "A name" },
    // A caller without types can send these.
    ...{ style: { top: 0 }, onClick: () => {} },
  };
  const chapter = render(<Part {...given} name="work" title="Work" />);
  // The id of a chapter is on its name, where a link goes.
  expect(chapter).toContain(
    '<section class="section mine" aria-label="A name" data-part="work"><div class="section-head"><h2 id="one" tabindex="-1">',
  );
  const figure = render(<Part {...given} name="trend" source="" />);
  expect(figure).toContain(
    '<figure class="figure mine" id="one" aria-label="A name" data-part="trend">',
  );
  expect(chapter + figure).not.toMatch(/\sstyle=|onclick/i);
});

test("Callout gives the markup of the kit", () => {
  expect(render(<Callouts />)).toBe(PLAIN_CALLOUTS);
  // A page of the kit has the same elements.
  const words = "Two weeks are no trend.";
  const all = filesOf("kit/pages").map(read).join("").replace(/>\s+</g, "><");
  const plain = [...all.matchAll(/<aside class="callout"[\s\S]*?<\/aside>/g)];
  expect(plain.length).toBeGreaterThan(3);
  for (const [markup] of plain) {
    const [, tone = "", title = ""] =
      /data-tone="(\w+)"><strong[^>]*>([^<]*)</.exec(markup) ?? [];
    expect(markup.replace(/<p>[\s\S]*<\/p>/, `<p>${words}</p>`)).toBe(
      calloutMarkup(tone, title, words),
    );
  }
});

test("the types refuse a value with no meaning", () => {
  const at: PartTime = "2026-12-22T09:08Z";
  // The type check fails when one of these lines compiles.
  // @ts-expect-error: no such state
  void (<Part {...work} load="ready" />);
  // @ts-expect-error: no such cause
  void (<Part {...work} load="failed" cause="502" />);
  // @ts-expect-error: only a part that failed has a cause
  void (<Part {...work} load="loading" cause="timeout" />);
  // @ts-expect-error: an empty part says what is not there
  void (<Part name="work" title="Work" load="empty" />);
  // @ts-expect-error: a time has its zone
  void (<Part {...work} at="2026-12-22T09:08" fresh="PT1H" />);
  // @ts-expect-error: a day is no time
  void (<Part {...work} at="2026-12-22" fresh="PT1H" />);
  // @ts-expect-error: no such span
  void (<Part {...work} at={at} fresh="15 min" />);
  // @ts-expect-error: an age needs its limit
  void (<Part {...work} at={at} />);
  // @ts-expect-error: a chapter has no chart of its own
  void (<Part {...work} chart={<svg />} />);
  // @ts-expect-error: a part is a chapter or a figure
  void (<Part name="work" />);
  // @ts-expect-error: a part needs its name
  void (<Part title="Work" />);
  // @ts-expect-error: no such tone
  void (<Callout tone="info" title="Note" children="Words" />);
  // @ts-expect-error: the title says what the colour says
  void (<Callout tone="note" children="Words" />);
  void (
    (
      // @ts-expect-error: the tone and the content, and nothing else
      <Callout tone="note" title="Note" className="mine" children="Words" />
    )
  );
  const failed: PartProps = { ...work, load: "failed", cause: "timeout" };
  void (
    <Part {...failed}>
      <Stats numbers={[{ name: "One", value: "1" }]} />
    </Part>
  );
});
