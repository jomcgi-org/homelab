import type { ReactNode } from "react";
import { useDraw } from "./draw.ts";
import { type RootProps, rootProps } from "./root.ts";
import { chartStrokes } from "./strokes.ts";

/** A chart with its claim and its source line. A kit chart in it draws once. */
export function Figure({
  claim,
  source,
  children,
  ...root
}: {
  /** The finding, with its key numbers in a `Mark`. */
  claim: ReactNode;
  /** The source, the metric, the units and the dates. */
  source: ReactNode;
  /** The chart. */
  children?: ReactNode;
} & RootProps) {
  const ref = useDraw<HTMLElement>(chartStrokes);
  return (
    <figure {...rootProps("figure", root)} ref={ref}>
      <figcaption className="claim">{claim}</figcaption>
      {children}
      <p className="source">{source}</p>
    </figure>
  );
}
