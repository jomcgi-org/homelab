import { lazy, Suspense, useId } from "react";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import type { BurnPoint } from "../../../../factory-storyboard/schema/types";
import { LazyBoundary } from "../LazyBoundary";
import { formatDay, formatShort } from "./data";

const BurnUpPlot = lazy(() => import("./BurnUpPlot"));

/** One sentence for the scope chart: how much of the scope has merged,
 * and since when. Stopped issues stay in scope, so the gap is not all work
 * still to do; the sentence does not claim it is. */
export function scopeSentence(
  points: readonly BurnPoint[],
): string | undefined {
  const first = points[0];
  const last = points.at(-1);
  if (!first || !last) return undefined;
  return `${formatShort(last.shipped)} of ${formatShort(last.total)} issues have merged since ${formatDay(first.date)}.`;
}

/** Scope and delivery over time, read the same way as the other measures:
 * the sentence beside the plot, the values in a table for assistive
 * technology. */
export function BurnUp({
  points,
  title = "Scope and delivery",
}: {
  points: BurnPoint[];
  title?: string;
}) {
  const id = useId();
  const headline = scopeSentence(points);
  return (
    <figure className="dashboard-chart burn-up" aria-labelledby={id}>
      <figcaption id={id}>
        <VisuallyHidden>{title}</VisuallyHidden>
      </figcaption>
      {headline ? (
        <p className="chart-headline">{headline}</p>
      ) : (
        <p>No measurements yet.</p>
      )}
      {points.length > 0 && (
        <>
          <div
            className="burn-up-plot"
            role="img"
            aria-label={`${title}. Values are in the table that follows.`}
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
              <caption>{title}, issues</caption>
              <thead>
                <tr>
                  <th scope="col">Date</th>
                  <th scope="col">Merged</th>
                  <th scope="col">Scope</th>
                </tr>
              </thead>
              <tbody>
                {points.map((point, index) => (
                  <tr key={index}>
                    <th scope="row">{point.date}</th>
                    <td>{formatShort(point.shipped)}</td>
                    <td>{formatShort(point.total)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </figure>
  );
}
