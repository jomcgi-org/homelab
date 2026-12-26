import { lazy, Suspense } from "react";
import { useMarks } from "@homelab/design-system-react";
import type { PlotForm } from "./DashboardPlot";
import { LazyBoundary } from "./LazyBoundary";
import "./dashboard-chart.css";

/** Null is a gap: the period has its place, and no column. */
export type ChartPoint = { label: string; value: number | null };

const DashboardPlot = lazy(() => import("./DashboardPlot"));

/** The chart of a figure: its marks, which draw once, and its table. The
 * figure around it has the claim. In a plot the table is for assistive
 * technology, and its texts are the answer to a touch, a mouse and the keys. With `form="rows"` the table is the chart, with a bar for each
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
  annotation,
  tall = false,
  formatValue,
  formatLabel,
  formatName = (label) => label,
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
  /** A note at one slot, also read with its table row. */
  annotation?: { index: number; text: string };
  /** The height of the lead figure of a chapter. */
  tall?: boolean;
  formatValue: (value: number) => string;
  /** A shorter label for the axis. */
  formatLabel?: (label: string) => string;
  /** The name of a row of the table, which an answer also says. */
  formatName?: (label: string) => string;
}) {
  const top = maximum ?? Math.max(1, ...points.map(({ value }) => value ?? 0));
  const rows = form === "rows";
  const least = Math.min(...points.map(({ value }) => value ?? top));
  // A column stands on zero. A line that stays in the upper half gets all of
  // the height for that half, and the axis says so.
  const minimum = form === "line" && least >= top / 2 ? top / 2 : 0;
  return (
    <div className="dashboard-chart" ref={useMarks<HTMLDivElement>()}>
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
                annotation={annotation}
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
              {/* A rate has no noun, so an answer names what it measures. */}
              <th scope="col">
                {unit === "%"
                  ? title
                  : `${unit.charAt(0).toUpperCase()}${unit.slice(1)}`}
              </th>
            </tr>
          </thead>
          <tbody>
            {points.map((point, index) => (
              <tr key={index}>
                <th scope="row">
                  {formatName(point.label)}
                  {annotation?.index === index && `, ${annotation.text}`}
                </th>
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
