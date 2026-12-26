// The draw and the answer of a `Figure`, for figures that are ready HTML:
// README.md, "Figures in ready HTML". It has no rule of its own for the two:
// draw.ts and answers.ts have them.
import { type RefCallback, useCallback, useRef } from "react";
import { lackOf } from "./answer.ts";
import { answerWith, isChange } from "./answers.ts";
import { beginWith, drawOnce, type Drawn, useBuilt } from "./draw.ts";
import { markStrokes } from "./marks.ts";
import { chartStrokes, PEN, type Strokes } from "./strokes.ts";

/** The build tool of the app writes the value here, as it does for React. */
declare const process: { env: { NODE_ENV?: string } };

const FIGURE = "figure.figure";

/** A kit chart has the strokes of the kit, and each other one those of its named
 * marks. */
const begin = beginWith((...given: Parameters<Strokes>) => {
  const strokes = chartStrokes(...given);
  return strokes.length ? strokes : markStrokes(...given);
});
/** Whether a figure has a kit chart that the kit can draw. */
const isKit = (figure: HTMLElement) =>
  chartStrokes(figure, { fast: 0, out: PEN, pen: PEN }).length > 0;

/** What the hook knows about a figure, also after it let go of it. */
interface Known extends Drawn {
  /** It came with the page of the server, so the reader can have seen it. */
  built: boolean;
  /** The last thing that the console said about it. */
  told?: string;
}
type Memory = WeakMap<HTMLElement, Known>;

/** The frame of the chart. A figure in a figure has its own. */
const frameOf = (figure: HTMLElement) =>
  [...figure.querySelectorAll<HTMLElement>("div.chart")].find(
    (chart) => chart.closest(FIGURE) === figure,
  );

/** What the contract asks for and a figure does not have. With `still` the figure
 * has no draw and no answer. A kit chart without it draws and does not answer. */
interface Fault {
  still: boolean;
  text: string;
}
function faultOf(
  figure: HTMLElement,
  frame: HTMLElement | undefined,
): Fault | undefined {
  if (!frame) return { still: true, text: "no div.chart" };
  // The draw measures each mark, and the pen goes along a line.
  for (const element of frame.querySelectorAll<HTMLElement>("[data-mark]")) {
    const kind = element.dataset.mark;
    if (
      !(element instanceof SVGGraphicsElement) ||
      (kind === "line" && !(element instanceof SVGGeometryElement))
    )
      return {
        still: true,
        text: `data-mark="${kind}" on a ${element.localName}`,
      };
  }
  const lack = lackOf(frame);
  return lack ? { still: !isKit(figure), text: lack } : undefined;
}

/** Says once what a figure lacks, to the one who builds the page. */
function tell(figure: HTMLElement, known: Known, { still, text }: Fault) {
  if (process.env.NODE_ENV === "production" || known.told === text) return;
  known.told = text;
  const claim = figure.querySelector(".claim")?.textContent ?? "";
  console.warn(
    `useFigures: "${claim.replace(/\s+/g, " ").trim()}" does not ${still ? "draw or " : ""}answer. It has ${text}.`,
  );
}

/** Takes each figure of a container, now and after new HTML. Returns the function
 * that lets go of them all. */
function takeFigures(container: HTMLElement, memory: Memory, built: boolean) {
  const taken = new Map<
    HTMLElement,
    { frame: HTMLElement; letGo: () => void }
  >();
  const take = (isBuilt: boolean) => {
    for (const [figure, { frame, letGo }] of taken) {
      if (container.contains(figure) && frameOf(figure) === frame) continue;
      letGo();
      taken.delete(figure);
    }
    for (const figure of container.querySelectorAll<HTMLElement>(FIGURE)) {
      if (taken.has(figure)) continue;
      const known = memory.get(figure) ?? { done: false, built: isBuilt };
      memory.set(figure, known);
      const frame = frameOf(figure);
      const fault = faultOf(figure, frame);
      if (fault) tell(figure, known, fault);
      if (!frame || fault?.still) {
        // Marks that come later are new to the reader.
        known.built = false;
        continue;
      }
      const stops = [
        answerWith(frame),
        drawOnce(figure, begin, known.built, known),
      ];
      taken.set(figure, {
        frame,
        letGo: () => stops.forEach((stop) => stop?.()),
      });
    }
  };
  take(built);
  // The answer comes before the next paint, so no new figure shows before its
  // draw.
  const html = new MutationObserver((records) => {
    if (records.some(isChange)) take(false);
  });
  html.observe(container, { childList: true, subtree: true });
  return () => {
    html.disconnect();
    for (const { letGo } of taken.values()) letGo();
    taken.clear();
  };
}

/**
 * Gives each figure in ready HTML the draw and the answer of a `Figure`. Give the
 * ref that it returns to the element that holds the HTML.
 */
export function useFigures<E extends HTMLElement>(): RefCallback<E> {
  const built = useBuilt();
  const memory = useRef<Memory>(undefined);
  return useCallback(
    (container: E | null) => {
      if (!container) return;
      // Only the first HTML can be of the server.
      const isBuilt = built && !memory.current;
      memory.current ??= new WeakMap();
      return takeFigures(container, memory.current, isBuilt);
    },
    [built],
  );
}
