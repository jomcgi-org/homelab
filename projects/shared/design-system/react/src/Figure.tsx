import type { ReactNode } from "react";
import { useAnswers } from "./answers.ts";
import { useDraw } from "./draw.ts";
import { type RootProps, rootProps } from "./root.ts";
import { chartStrokes } from "./strokes.ts";

/** One of the two ways to give the chart. */
type Chart =
  | {
      /** A chart that the app draws. The figure gives it the frame of the kit. */
      chart: ReactNode;
      children?: undefined;
    }
  | {
      chart?: undefined;
      /** A chart of the kit, which has its frame: a whole `div.chart`. */
      children?: ReactNode;
    };

/** A chart with its claim and its source line. A kit chart in it draws once, and
 * a chart that the app draws answers a touch when its marks say their rows. */
export function Figure({
  claim,
  comment,
  source,
  chart,
  children,
  ...root
}: {
  /** The finding, with its key numbers in a `Mark`. */
  claim: ReactNode;
  /** One sentence about the finding, between the claim and the chart. */
  comment?: ReactNode;
  /** The source, the metric, the units and the dates. */
  source: ReactNode;
} & Chart &
  RootProps) {
  const ref = useDraw<HTMLElement>(chartStrokes);
  const answers = useAnswers<HTMLDivElement>();
  return (
    <figure {...rootProps("figure", root)} ref={ref}>
      <figcaption className="claim">{claim}</figcaption>
      {comment !== undefined && <p className="comment">{comment}</p>}
      {chart === undefined ? (
        children
      ) : (
        <div className="chart" ref={answers}>
          <div className="chart-plot">{chart}</div>
        </div>
      )}
      <p className="source">{source}</p>
    </figure>
  );
}
