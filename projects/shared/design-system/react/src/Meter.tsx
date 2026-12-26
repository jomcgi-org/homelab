import type { ReactNode } from "react";
import { useDraw } from "./draw.ts";
import { type RootProps, rootProps } from "./root.ts";
import { meterStrokes } from "./strokes.ts";

/** The most units that a reader can count, and the cells of a row. */
const MOST = 40;
const ROW = 15;

/** A cell is one unit of the drawing, and the edge has room for a line. */
const Cells = ({ value, max }: { value: number; max: number }) => (
  <svg
    className="meter-svg"
    viewBox={`-0.05 -0.05 ${ROW + 0.1} ${Math.ceil(max / ROW) + 0.1}`}
    aria-hidden="true"
  >
    {Array.from({ length: max }, (_, i) => (
      <rect
        key={i}
        className="meter-cell"
        x={i % ROW}
        y={Math.floor(i / ROW)}
        width={1}
        height={1}
        data-on={i < value ? "" : undefined}
      />
    ))}
  </svg>
);

const Whole = ({ value, max }: { value: number; max: number }) => {
  const all = { x: 0, y: 0, height: "100%" };
  return (
    <svg className="meter-svg whole" aria-hidden="true">
      <rect {...all} className="meter-track" width="100%" />
      <rect
        {...all}
        className="bar"
        data-role="focal"
        width={`${(value / max) * 100}%`}
      />
    </svg>
  );
};

/** How much of a whole is in use: a cell for each unit, or one bar when a reader
 * cannot count them. With a value that is not between 0 and `max` it has only
 * its words. */
export function Meter({
  value,
  max,
  unit,
  children,
  ...root
}: {
  value: number;
  max: number;
  /** What it counts, such as "slots". */
  unit: string;
  /** The words, with the value and the unit: a screen reader gets only them. */
  children: ReactNode;
} & RootProps) {
  const ref = useDraw<HTMLDivElement>(meterStrokes);
  const isCount = max <= MOST && [value, max].every(Number.isInteger);
  const Drawing = isCount ? Cells : Whole;
  return (
    <div
      {...rootProps("meter", root)}
      ref={ref}
      data-value={value}
      data-max={max}
      data-unit={unit}
    >
      {value >= 0 && value <= max && max > 0 && <Drawing {...{ value, max }} />}
      <p className="meter-label">{children}</p>
    </div>
  );
}
