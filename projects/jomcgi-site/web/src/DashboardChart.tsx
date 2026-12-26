import { lazy, Suspense, useId } from "react";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import { LazyBoundary } from "./LazyBoundary";
import "./dashboard-chart.css";

/** Null is a gap: the period has its place, and no column. */
export type ChartPoint = { label: string; value: number | null };

const DashboardPlot = lazy(() => import("./DashboardPlot"));

/** A titled chart. A column carries its value where there is room, and a table
 * for assistive technology has every value with its full label. With `rows`,
 * that table is the chart, with a bar beside each value. */
export function DashboardChart({
  title,
  headline,
  note,
  unit,
  category = "Period",
  points,
  rows = false,
  maximum,
  slots,
  slotLabels,
  formatValue,
  formatLabel,
}: {
  title: string;
  /** One sentence: what the chart shows. */
  headline?: string;
  /** One short line under the title, such as a median. */
  note?: string;
  unit: string;
  /** The table heading for the labels. */
  category?: string;
  points: readonly ChartPoint[];
  /** One row for each point, for names: a long name has no place under a
   * column on a phone. */
  rows?: boolean;
  maximum?: number;
  /** The fewest column slots. A shorter series leaves the rest empty. */
  slots?: number;
  /** Axis labels for the empty slots after the series, in order. */
  slotLabels?: readonly string[];
  formatValue: (value: number) => string;
  /** A shorter label for the axis. The table keeps the full label. */
  formatLabel?: (label: string) => string;
}) {
  const id = useId();
  const top = maximum ?? Math.max(1, ...points.map(({ value }) => value ?? 0));

  return (
    <figure className="dashboard-chart" aria-labelledby={id}>
      {/* The sentence names what the chart measures. The title stays as
       * the figure's name for assistive technology. */}
      <figcaption id={id}>
        {headline ? <VisuallyHidden>{title}</VisuallyHidden> : title}
      </figcaption>
      {headline && <p className="chart-headline">{headline}</p>}
      {note && <p className="chart-note commentary">{note}</p>}
      {points.length === 0 ? (
        <p>No measurements yet.</p>
      ) : (
        <>
          {!rows && (
            <div
              className="dashboard-chart-plot"
              role="img"
              aria-label={`${title}. Values are in the table that follows.`}
            >
              <LazyBoundary
                fallback={
                  <p>The chart could not load. Reload the page to retry.</p>
                }
              >
                <Suspense>
                  <DashboardPlot
                    points={points}
                    unit={unit}
                    maximum={top}
                    slots={slots}
                    slotLabels={slotLabels}
                    formatValue={formatValue}
                    formatLabel={formatLabel}
                  />
                </Suspense>
              </LazyBoundary>
            </div>
          )}
          <div className={rows ? "dashboard-chart-rows" : "chart-values"}>
            <table>
              <caption>
                {title}, {unit}
              </caption>
              <thead>
                <tr>
                  <th scope="col">{category}</th>
                  <th scope="col">{unit}</th>
                </tr>
              </thead>
              <tbody>
                {points.map((point, index) => (
                  <tr key={index}>
                    <th scope="row">{point.label}</th>
                    <td>
                      {point.value === null
                        ? "no data"
                        : formatValue(point.value)}
                      {rows && (
                        <svg aria-hidden="true">
                          <rect
                            width={`${(100 * (point.value ?? 0)) / top}%`}
                            height="100%"
                          />
                        </svg>
                      )}
                    </td>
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
