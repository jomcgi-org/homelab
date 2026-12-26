import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { useAnswers } from "./answers.ts";
import type { Load } from "./load.ts";

/** The height of a drawing of the kit, and the room under its axis: chart.js in
 * kit/src/script. A narrow one is lower. */
const heightOf = (width: number) => (width < 480 ? 230 : 290);
const FOOT = 30;

interface Size {
  width: number;
  height: number;
}
const isSame = (a: Size | undefined, b: Size) =>
  a?.width === b.width && a.height === b.height;

/** The drawing of the kit for a chart with no data: its axis, and no mark. */
const Axis = ({ width, height }: Size) => (
  <svg
    className="chart-svg"
    width={width}
    aria-hidden="true"
    height={height}
    viewBox={`0 0 ${width} ${height}`}
  >
    <g className="chart-grid">
      <line
        className="baseline"
        x1={0}
        y1={height - FOOT + 0.5}
        x2={width}
        y2={height - FOOT + 0.5}
      />
    </g>
    <g className="chart-marks" />
    <g className="chart-front" />
    <g className="chart-text" />
  </svg>
);

/** The chart of a part, which answers as one of a `Figure`. With no data its
 * frame stands, as high as the last drawing, and the message stands in it. */
export function Frame({
  load,
  message,
  children,
}: {
  load: Load | undefined;
  message: ReactNode;
  /** The chart that the app draws. */
  children: ReactNode;
}) {
  const answers = useAnswers<HTMLDivElement>();
  const box = useRef<HTMLDivElement>(null);
  // A page of the server cannot know its width. It has the table of the kit, and
  // the CSS gives that one the size of the frame until the script runs.
  const [measured, setMeasured] = useState(false);
  useLayoutEffect(() => setMeasured(true), []);
  const last = useRef<Size>(undefined);
  const [size, setSize] = useState<Size>();
  useLayoutEffect(() => {
    const plot = box.current;
    const chart = plot?.parentElement;
    if (!chart || !plot) return;
    const measure = () => {
      const width = chart.clientWidth;
      if (!width) return;
      const old = last.current;
      const height = old?.width === width ? old.height : heightOf(width);
      setSize((now) =>
        isSame(now, { width, height }) ? now : { width, height },
      );
    };
    if (load) measure();
    const eye = new ResizeObserver(([entry]) => {
      if (load) measure();
      else if (entry?.contentRect.height)
        last.current = {
          width: chart.clientWidth,
          height: Math.round(entry.contentRect.height),
        };
    });
    eye.observe(load ? chart : plot);
    return () => eye.disconnect();
  }, [load, measured]);

  if (load && !measured)
    return (
      <>
        <table className="table" data-chart="line" aria-hidden="true" />
        {message}
      </>
    );
  return (
    <div className="chart" ref={answers}>
      <div className="chart-plot" ref={box}>
        {load ? size && <Axis {...size} /> : children}
      </div>
      {message}
    </div>
  );
}
