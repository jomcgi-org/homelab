import { lazy, Suspense } from "react";
import {
  Figure,
  Mark,
  type Strokes,
  useDraw,
} from "@homelab/design-system-react";
import type { BurnPoint } from "../../../../factory-storyboard/schema/types";
import { PlottedChart } from "../DashboardChart";
import { LazyBoundary } from "../LazyBoundary";
import { axisLabel, elapsed, formatDay, formatShort, nameLabel } from "./data";
import { plural, type Finding, type Pace } from "./overview-text";
import type { Way } from "./way";
import { WayPlot } from "./WayPlot";

const BurnUpPlot = lazy(() => import("./BurnUpPlot"));

const Claim = ({ lead, rest }: Finding) => (
  <>
    <Mark>{lead}</Mark>
    {rest}
  </>
);

/** A short series does not leave half the plot empty. */
const fewest = 4;
export const PaceFigure = ({ pace }: { pace: Pace }) => (
  <Figure
    claim={<Claim {...pace.claim} />}
    comment={pace.comment}
    source={pace.source}
    chart={
      <PlottedChart
        title="Merged per week"
        unit="issues"
        form="columns"
        tall
        points={pace.points}
        annotation={pace.annotation}
        focal={pace.focal}
        open={pace.open}
        slots={fewest}
        formatValue={formatShort}
        formatLabel={axisLabel}
        formatName={nameLabel}
      />
    }
  />
);

/** The two lines come from the left, with time. */
const lines: Strokes = (part, { pen }) =>
  [...part.querySelectorAll(".burn-up-plot svg")].map((mark) => ({
    mark,
    frames: {
      clipPath: ["inset(-12px 100% -12px -12px)", "inset(-12px)"],
    },
    time: 700,
    easing: pen,
  }));
export const ScopeFigure = ({
  points,
  scope,
  meaning,
}: {
  points: BurnPoint[];
  scope: Finding;
  /** What the two counts of the project mean. */
  meaning: string;
}) => (
  <Figure
    claim={<Claim {...scope} />}
    comment="A stopped issue stays in the scope."
    source={`Issues at the end of each day · ${meaning}`}
    chart={
      <div ref={useDraw<HTMLDivElement>(lines)}>
        <div
          className="burn-up-plot"
          role="img"
          aria-label="Scope and delivery. Values are in the table that follows."
        >
          <LazyBoundary
            fallback={
              <p>The chart could not load. Reload the page to retry.</p>
            }
          >
            <Suspense>
              <BurnUpPlot points={points} />
            </Suspense>
          </LazyBoundary>
        </div>
        <div className="chart-values">
          <table>
            <caption>Scope and delivery, issues</caption>
            <thead>
              <tr>
                <th scope="col">Date</th>
                <th scope="col">Merged</th>
                <th scope="col">Scope</th>
              </tr>
            </thead>
            <tbody>
              {points.map((point) => (
                <tr key={point.date} data-at={point.date}>
                  <th scope="row">{formatDay(point.date)}</th>
                  <td>{formatShort(point.shipped)}</td>
                  <td>{formatShort(point.total)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    }
  />
);

/** What the way had on its road: "It took 2 sessions and 2 review rounds." */
export function wayWords({ sessions, rounds }: Way): string | undefined {
  const parts = [];
  if (sessions) parts.push(plural(sessions, "session"));
  if (rounds) parts.push(plural(rounds, "review round"));
  return parts.length ? `It took ${parts.join(" and ")}.` : undefined;
}
export const WayFigure = ({ way }: { way: Way }) => (
  <Figure
    claim={
      <Claim
        lead={elapsed(way.from, way.to) ?? ""}
        rest=" from issue to merge"
      />
    }
    comment={wayWords(way)}
    source={`Each step of ${way.key} at the time it started, in UTC. The scale is the time since the issue opened.`}
    chart={<WayPlot way={way} />}
  />
);
