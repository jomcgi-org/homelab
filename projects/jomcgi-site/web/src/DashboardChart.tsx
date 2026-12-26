import { lazy, Suspense, useId } from "react";
import { useDraw } from "@homelab/design-system-react";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import { plotStrokes } from "./chart-draw";
import type { PlotForm } from "./DashboardPlot";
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

/** The chart of a figure: its marks, which draw once, and its table. The
 * figure around it has the claim. In a plot the table is for assistive
 * technology. With `form="rows"` the table is the chart, with a bar for each
 * value, because a long name has no place under a column on a phone. */
export function PlottedChart({
  title,
  unit,
  category = "Week",
  points,
  form,
  focal,
  open,
  maximum,
  slots,
  slotLabels,
  tall = false,
  formatValue,
  formatLabel,
}: {
  /** What the chart measures. It names the plot and the table. */
  title: string;
  unit: string;
  /** The table heading for the labels. */
  category?: string;
  points: readonly ChartPoint[];
  form: PlotForm | "rows";
  /** The place of the mark that the claim is about. */
  focal?: number;
  /** The place of a week that has not ended. */
  open?: number;
  maximum?: number;
  /** The fewest slots. A shorter series leaves the rest empty. */
  slots?: number;
  /** Axis labels for the empty slots after the series, in order. */
  slotLabels?: readonly string[];
  /** The height of the lead figure of a chapter. */
  tall?: boolean;
  formatValue: (value: number) => string;
  /** A shorter label for the axis. The table keeps the full label. */
  formatLabel?: (label: string) => string;
}) {
  const top = maximum ?? Math.max(1, ...points.map(({ value }) => value ?? 0));
  const rows = form === "rows";
  const least = Math.min(...points.map(({ value }) => value ?? top));
  // A column stands on zero. A line that stays in the upper half gets all of
  // the height for that half, and the axis says so.
  const minimum = form === "line" && least >= top / 2 ? top / 2 : 0;
  return (
    <div className="dashboard-chart" ref={useDraw<HTMLDivElement>(plotStrokes)}>
      {!rows && (
        <div
          className="dashboard-chart-plot"
          data-tall={tall || undefined}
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
                minimum={minimum}
                form={form}
                focal={focal}
                open={open}
                height={tall ? 230 : 176}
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
                  {point.value === null ? "no data" : formatValue(point.value)}
                  {rows && (
                    <svg aria-hidden="true">
                      <rect
                        data-mark="row"
                        data-index={index}
                        data-role={index === focal ? "focal" : "context"}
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
    </div>
  );
}
