// A page with three parts that load: the plain markup of the kit, and the same
// as React. The kit has the plain page in kit/test/host.mjs.
import { floor, NO_SLOT, SLOTS } from "../../kit/test/host.mjs";
import {
  Callout,
  type Cause,
  Figure,
  Foot,
  type Load,
  Page,
  Part,
  type PartState,
  type PartTime,
  Row,
  Rows,
  Section,
  Stats,
} from "../src/index.ts";
import { FACTS, FOOT_MARKUP } from "./parts.tsx";

/** What a test says about the three parts. */
export interface Given {
  load?: Load;
  cause?: Cause;
  at?: PartTime;
  /** The numbers, the claim, the drawing and the rows came once. */
  filled?: boolean;
  /** The drawing of the kit for the chart. */
  drawing?: string;
}

const VALUES = ["31", "4 min", "2"];
const DELTAS = ["+7 on yesterday", "−3 min, better", "0 yesterday"];
const CLAIM =
  "Slots in use rose from 14 at five in the morning to 22 at nine, and 8 of the 30 slots are still free";
const TITLES = [
  "Healer: retry a dead session",
  "Cache: drop old entries",
  "Queue: show why a PR left",
];
const SOURCE =
  "Source: slot counter · Slots in use at the full hour · 05:00 to 09:00, 22 Dec 2026";
const rowMarkup = (title: string, i: number) =>
  `<a href="#item-${i}"><span class="state" data-state="running">Running</span><span class="row-id">JOB-${190 + i}</span><span class="row-title">${title}</span><span class="row-facts">coder, ${12 + i} min</span><span class="chev" aria-hidden="true"></span></a>`;

/** The plain page. Its rows are links, and its foot is the piece, as in React. */
export const plainFloor = (load = 'data-load="loading" data-retry') => {
  const [, body = ""] = /<main class="page">([\s\S]*)<\/main>/.exec(
    floor(load),
  )!;
  return `<div class="page">${body
    .replace('<ul class="rows"', '<ul class="rows" aria-label="Work"')
    .replace(/<footer[\s\S]*<\/footer>/, FOOT_MARKUP)}</div>`;
};

/** What a host writes in the plain page. */
export const PLAIN_DATA: Record<string, string[]> = {
  ".value": VALUES,
  ".delta": DELTAS,
  ".claim": [CLAIM],
  "table[data-chart] tbody": [SLOTS],
  ".row": TITLES.map(rowMarkup),
};

const stateOf = ({ load, cause }: Given, why: string): PartState =>
  load === "failed" ? { load, cause, why } : { load, why };

/** The same page as React. */
export function Floor({
  onRetry,
  ...given
}: Given & { onRetry?: (part: string) => void }) {
  const { filled, drawing, at } = given;
  const age = at
    ? { at, fresh: "PT15M" as const }
    : { fresh: "PT15M" as const };
  const part = (name: string, why: string) => ({
    ...{ name, ...age, ...stateOf(given, why) },
    onRetry: () => onRetry?.(name),
  });
  const [one, two, three] = VALUES.map((value, i) => ({
    name: ["PRs merged", "Median wait", "Queue ejections"][i],
    value: filled ? value : "",
    delta: filled ? DELTAS[i] : "",
    lead: i === 0,
  }));
  return (
    <Page>
      <Part
        {...part("numbers", "No PR merged today.")}
        title="By the numbers"
        fact="today"
      >
        <Stats numbers={[one!, two, three]} />
      </Part>
      <Section title="Slots in use" fact="five hours">
        <Part
          {...part("trend", NO_SLOT)}
          claim={filled && CLAIM}
          source={SOURCE}
          chart={drawing && <Drawn html={drawing} />}
        />
      </Section>
      <Part
        {...part("work", "No item is in work.")}
        title="Work"
        fact="at this moment"
      >
        <Rows label="Work">
          {TITLES.map((title, i) =>
            filled ? (
              <Row
                key={i}
                href={`#item-${i}`}
                state="running"
                id={`JOB-${190 + i}`}
                title={title}
                facts={`coder, ${12 + i} min`}
              />
            ) : (
              <li key={i} className="row" />
            ),
          )}
        </Rows>
      </Part>
      <Foot facts={FACTS} />
    </Page>
  );
}

/** A chart that the app draws, from the drawing of the kit. */
const Drawn = ({ html }: { html: string }) => (
  <div dangerouslySetInnerHTML={{ __html: html }} />
);

const TONES = [
  ["note", "Note"],
  ["good", "Kept"],
  ["warn", "Watch"],
  ["bad", "Warning"],
] as const;
export const calloutMarkup = (tone: string, title: string, words: string) =>
  `<aside class="callout" data-tone="${tone}"><strong class="callout-title">${title}</strong><p>${words}</p></aside>`;

/** A page with a callout of each tone, plain and as React. */
export const PLAIN_CALLOUTS = `<div class="page">${TONES.map(([tone, title]) =>
  calloutMarkup(
    tone,
    title,
    'The two weeks have <a href="#days">other days</a>, so do not compare their sums.',
  ),
).join("")}</div>`;
export const Callouts = () => (
  <Page>
    {TONES.map(([tone, title]) => (
      <Callout key={tone} tone={tone} title={title}>
        The two weeks have <a href="#days">other days</a>, so do not compare
        their sums.
      </Callout>
    ))}
  </Page>
);

const WEEKS: [name: string, merged: number | null][] = [
  ["Week 49", 31],
  ["Week 50", 12],
  ["Week 51", null],
  ["Week 52", 24],
];
/** A chart of an app. Its marks say their rows, and the third week is a gap. */
const Weeks = () => (
  <>
    <svg aria-hidden="true" width={320} height={160}>
      {WEEKS.map(([name, merged], i) =>
        merged === null ? (
          <circle
            key={name}
            {...{ "data-mark": "place", "data-index": i }}
            cx={80 * i + 40}
            cy={9}
          />
        ) : (
          <rect
            key={name}
            {...{ "data-mark": "column", "data-index": i }}
            x={80 * i + 10}
            y={140 - 4 * merged}
            width={60}
            height={4 * merged}
          />
        ),
      )}
      <line data-mark="floor" x2={320} y1={140} y2={140} />
    </svg>
    <table className="table">
      <thead>
        <tr>
          <th>Week</th>
          <th>Pull requests merged</th>
        </tr>
      </thead>
      <tbody>
        {WEEKS.map(([name, merged]) => (
          <tr key={name}>
            <th>{name}</th>
            <td>{merged ?? "no data"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  </>
);

/** The same chart in a `Figure`, or in a part that has its data or loads. */
export function Charted({ as }: { as: "figure" | "part" | "loading part" }) {
  const figure = {
    claim: "Merges fell in the week with no data",
    source: "Source: planted",
    chart: <Weeks />,
  };
  const state: PartState = as === "loading part" ? { load: "loading" } : {};
  return (
    <Page>
      {as === "figure" ? (
        <Figure {...figure} />
      ) : (
        <Part name="weeks" {...state} {...figure} />
      )}
    </Page>
  );
}
