import { lazy, Suspense, useId } from "react";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import "./dashboard-chart.css";

export type ChartPoint = { label: string; value: number };

const DashboardPlot = lazy(() => import("./DashboardPlot"));

/** A titled column chart. Each column carries its value, and a table for
 * assistive technology repeats the values with their full labels. */
export function DashboardChart({
  title,
  headline,
  note,
  unit,
  category = "Period",
  points,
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

  return (
    <figure className="chart" aria-labelledby={id}>
      {/* The sentence names what the chart measures. The title stays as
       * the figure's name for assistive technology. */}
      <figcaption id={id}>
        {headline ? <VisuallyHidden>{title}</VisuallyHidden> : title}
      </figcaption>
      {headline && <p className="chart-headline">{headline}</p>}
      {note && <p className="chart-note">{note}</p>}
      {points.length === 0 ? (
        <p>No measurements yet.</p>
      ) : (
        <>
          <div
            className="dashboard-chart-plot"
            role="img"
            aria-label={`${title}. Values are in the table that follows.`}
          >
            <Suspense>
              <DashboardPlot
                points={points}
                unit={unit}
                maximum={maximum}
                slots={slots}
                slotLabels={slotLabels}
                formatValue={formatValue}
                formatLabel={formatLabel}
              />
            </Suspense>
          </div>
          <div className="chart-values">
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
                    <td>{formatValue(point.value)}</td>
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
