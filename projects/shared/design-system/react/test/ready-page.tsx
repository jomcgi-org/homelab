// A page with figures that are ready HTML, and the same figures as parts of
// React. The markup of the parts is the ready HTML, so the two pages are equal.
import type { ReactNode } from "react";
import { Figure, Page, useFigures, useMarks } from "../src/index.ts";
import { type Drawing, KitChart, type SceneProps } from "./parts.tsx";

const Table = ({ heads, rows }: { heads: string[]; rows: string[][] }) => (
  <table className="table">
    <thead>
      <tr>
        {heads.map((head) => (
          <th key={head} scope="col">
            {head}
          </th>
        ))}
      </tr>
    </thead>
    <tbody>
      {rows.map(([name, ...cells]) => (
        <tr key={name}>
          <th scope="row">{name}</th>
          {cells.map((cell, k) => (
            <td key={k}>{cell}</td>
          ))}
        </tr>
      ))}
    </tbody>
  </table>
);
const Svg = ({ children }: { children: ReactNode }) => (
  <svg aria-hidden="true" width={320} height={170} fill="currentColor">
    {children}
  </svg>
);

const WEEKS: [name: string, merged: number | null][] = [
  ["Week 49", 31],
  ["Week 50", 12],
  ["Week 51", null],
  ["Week 52", 24],
];
const Columns = () => (
  <>
    <Svg>
      <line data-mark="floor" x2={320} y1={150.5} y2={150.5} />
      {WEEKS.map(([name, merged], i) => {
        const x = 80 * i + 40;
        if (merged === null)
          return (
            <circle
              key={name}
              {...{ "data-mark": "place", "data-index": i }}
              {...{ cx: x, cy: 9 }}
            />
          );
        return (
          <g key={name}>
            <rect
              {...{ "data-mark": "column", "data-index": i }}
              data-role="focal"
              {...{ x: x - 30, y: 150 - 4 * merged }}
              {...{ width: 60, height: 4 * merged }}
            />
            <text
              data-mark="value"
              x={x}
              y={144 - 4 * merged}
              textAnchor="middle"
            >
              {merged}
            </text>
          </g>
        );
      })}
    </Svg>
    <Table
      heads={["Week", "Pull requests merged"]}
      rows={WEEKS.map(([name, merged]) => [
        name,
        merged === null ? "no data" : String(merged),
      ])}
    />
  </>
);

const DAYS = [
  ["1 Dec", 90, 60],
  ["2 Dec", 70, 65],
  ["3 Dec", 40, 62],
  ["4 Dec", 20, 66],
] as const;
const Lines = () => (
  <>
    <Svg>
      {(["focal", "comparison"] as const).map((role, k) => {
        const places = DAYS.map((day, i) => [
          80 * i + 40,
          150 - Number(day[k + 1]),
        ]);
        return (
          <g key={role} fill="none" stroke="currentColor">
            <path
              data-mark="line"
              data-role={role}
              d={`M${places.map((place) => place.join(" ")).join("L")}`}
            />
            {places.map(([cx, cy], i) => (
              <circle
                key={i}
                {...{ "data-mark": "point", "data-index": i }}
                {...{ "data-series": k, "data-role": role }}
                {...{ cx, cy, r: 4 }}
              />
            ))}
          </g>
        );
      })}
    </Svg>
    <Table
      heads={["Day", "Rounds now", "Rounds a year ago"]}
      rows={DAYS.map((day) => day.map(String))}
    />
  </>
);

const CAUSES = [
  ["Conflicts", 290],
  ["Rebases after a merge", 160],
  ["Other", 40],
] as const;
const Ranked = () => (
  <>
    <Svg>
      {CAUSES.map(([name, hours], i) => (
        <rect
          key={name}
          {...{ "data-mark": "row", "data-index": i, "data-role": "focal" }}
          {...{ x: 0, y: 50 * i + 10, width: hours, height: 30 }}
        />
      ))}
    </Svg>
    <Table
      heads={["Cause", "Hours"]}
      rows={CAUSES.map(([name, hours]) => [name, String(hours)])}
    />
  </>
);

const CHARTS = {
  columns: { claim: "Most merges came in week 49", Chart: Columns },
  lines: { claim: "The rounds fell under those of last year", Chart: Lines },
  ranked: { claim: "Conflicts take the most time", Chart: Ranked },
};
export type ChartName = keyof typeof CHARTS;
export const NAMES = Object.keys(CHARTS) as ChartName[];

const Marks = ({ children }: { children: ReactNode }) => (
  <div ref={useMarks<HTMLDivElement>()}>{children}</div>
);
/** Charts of an app by their name, and charts of the kit by their drawing. */
export type Chart = ChartName | Drawing;
export const Figures = ({ charts }: { charts: Chart[] }) =>
  charts.map((chart, i) => {
    const source = "Source: planted";
    if (typeof chart !== "string")
      return (
        <Figure key={i} claim={`Chart ${i + 1} of the kit`} source={source}>
          <KitChart {...chart} />
        </Figure>
      );
    const { claim, Chart } = CHARTS[chart];
    return (
      <Figure
        key={i}
        claim={claim}
        source={source}
        chart={
          <Marks>
            <Chart />
          </Marks>
        }
      />
    );
  });
const Ready = ({ html }: { html: string }) => (
  <div
    ref={useFigures<HTMLDivElement>()}
    dangerouslySetInnerHTML={{ __html: html }}
  />
);

export interface ReadyProps {
  level?: SceneProps["level"];
  /** The figures start under the first screen. */
  below?: boolean;
  /** Without it the container is not in the page. */
  html?: string;
  /** Figures of React, after the ready HTML. */
  parts?: Chart[];
}
export const ReadyPage = ({ level, below, html, parts }: ReadyProps) => (
  <Page motion={level}>
    {below && <div className="room" />}
    {html !== undefined && <Ready html={html} />}
    {parts && (
      <div>
        <Figures charts={parts} />
      </div>
    )}
    <div className="room" />
  </Page>
);
