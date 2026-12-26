import {
  type KeyboardEvent,
  memo,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useBuilt, useDraw } from "./draw.ts";
import { type RootProps, rootProps } from "./root.ts";
import { type StateKey, WORDS } from "./states.ts";
import {
  type Grid,
  gridOf,
  itemAt,
  pathsOf,
  RING,
  squareOf,
  stepOf,
  unitStrokes,
  viewAt,
  viewWidth,
  viewWith,
} from "./units.ts";

/** One square. */
export interface UnitItem {
  /** The text of its link, such as HOME-12. Each item has its own. */
  id: string;
  state: StateKey;
  title: string;
  href: string;
  /** Short texts such as "opened 14 Nov". The answer has room for the first two,
   * and the list has each one. */
  facts?: readonly string[];
}

/** One entry of the key. */
export interface UnitState {
  state: StateKey;
  name: string;
}

export interface UnitPlotProps extends RootProps {
  /** The finding. A `b` in it holds the count that leads. */
  claim: ReactNode;
  source: ReactNode;
  /** What the place of the answer says before a touch. */
  hint: string;
  /** The oldest item comes first. */
  items: readonly UnitItem[];
  /** The states in the order of the key. A state that is not here follows them,
   * with the word of the kit. */
  states: readonly UnitState[];
  /** What a square is, such as `{ one: "issue", many: "issues" }`. */
  noun: { one: string; many: string };
  /** What has the leading colour: the shipped work of a story, or the open work
   * of a console. */
  leads?: "shipped" | "open";
  /** A plot that is 130 px high at most, also on a phone. */
  dense?: boolean;
  /** Opens an item in the page, such as in a `Sheet`. It gets the id, and the
   * link that the reader pressed. Without it the link is a plain link. */
  onOpen?: (id: string, link: HTMLElement) => void;
}

/** A count, as each number of a page. One locale gives a server and a browser the
 * same text. */
const { format } = new Intl.NumberFormat("en-GB");

interface Group extends UnitState {
  count: number;
}

/** The states of the key, with their counts. */
function groupsOf(items: readonly UnitItem[], states: readonly UnitState[]) {
  const counts = new Map<StateKey, number>();
  for (const { state } of items)
    counts.set(state, (counts.get(state) ?? 0) + 1);
  const others = [...counts.keys()]
    .filter((state) => !states.some((each) => each.state === state))
    .map((state) => ({ state, name: WORDS[state] }));
  return [...states, ...others].map((each): Group => ({
    ...each,
    count: counts.get(each.state) ?? 0,
  }));
}

const nameIn = (groups: Group[], { state }: UnitItem) =>
  groups.find((group) => group.state === state)?.name ?? WORDS[state];

/** A square for each item of a list, in the order of the list. */
export function UnitPlot({
  claim,
  source,
  hint,
  items,
  states,
  noun,
  leads = "shipped",
  dense = false,
  onOpen,
  ...root
}: UnitPlotProps) {
  const figure = useDraw<HTMLElement>(unitStrokes);
  const name = useId();
  // A page of the server has the table and the list. The script draws the grid
  // before the next paint.
  const [drawn, setDrawn] = useState(false);
  useLayoutEffect(() => setDrawn(true), []);
  // A list has some elements for each item, so without a server it waits for
  // the first reader of the fold.
  const built = useBuilt();
  const [listed, setListed] = useState(built);
  const list = () => setListed(true);

  const groups = useMemo(() => groupsOf(items, states), [items, states]);
  const many = noun.many.charAt(0).toUpperCase() + noun.many.slice(1);
  const isDrawn = drawn && items.length > 0;
  const table = (
    <table className="table" data-chart={isDrawn ? undefined : "units"}>
      <caption>{`${many} by state`}</caption>
      <thead>
        <tr>
          <th scope="col">State</th>
          <th scope="col" className="num">
            {many}
          </th>
        </tr>
      </thead>
      <tbody>
        {groups.map((group) => (
          <tr key={group.state} data-state={group.state}>
            <th scope="row">{group.name}</th>
            <td className="num">{format(group.count)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
  return (
    <figure
      {...rootProps("figure", root)}
      ref={figure}
      data-units={leads === "open" ? "open" : undefined}
      data-density={dense ? "dense" : undefined}
    >
      <figcaption className="claim" id={name}>
        {claim}
      </figcaption>
      {isDrawn ? (
        <Chart {...{ items, groups, hint, name, dense, onOpen, table }} />
      ) : (
        table
      )}
      <p className="source">{source}</p>
      <details
        className="units"
        // A search of the browser opens the fold with no press.
        onToggle={(event) => event.currentTarget.open && list()}
      >
        <summary onClick={list}>
          <span>{`${format(items.length)} ${items.length === 1 ? noun.one : noun.many}`}</span>
          <span className="chev" aria-hidden="true" />
        </summary>
        <ol>{listed && <Lines items={items} groups={groups} />}</ol>
      </details>
    </figure>
  );
}

/** The lines of the fold. */
const Lines = memo(function Lines({
  items,
  groups,
}: {
  items: readonly UnitItem[];
  groups: Group[];
}) {
  return items.map((item) => (
    <li key={item.id} className="unit-mark" data-state={item.state}>
      <a href={item.href}>{item.id}</a> <b>{nameIn(groups, item)}</b>{" "}
      <span>{item.title}</span>
      {item.facts?.map((fact) => (
        <Fact key={fact}>{fact}</Fact>
      ))}
    </li>
  ));
});
const Fact = ({ children }: { children: string }) => (
  <>
    {" "}
    <small>{children}</small>
  </>
);

/** A finger that moves farther than this, in px, drags or scrolls. */
const DRAG = 6;
/** A tap this soon after a scroll of the grid only stops it, in ms. */
const STILL = 80;
/** A tap can move the page after its lift, in ms. */
const LATE = 400;

/** The square that answers. The id finds it again in a new list. */
interface Now {
  i: number;
  id: string;
  held: boolean;
}

/** A press that is not over. */
interface Press {
  id: number;
  x: number;
  y: number;
  isDrag: boolean;
}

/** Whether the event is in a modal dialog that covers the plot. */
function isBehind(plot: Element, { target }: Event) {
  const dialog = target instanceof Element && target.closest("dialog:modal");
  return dialog && !dialog.contains(plot);
}

function Chart({
  items,
  groups,
  hint,
  name,
  dense,
  onOpen,
  table,
}: Pick<UnitPlotProps, "items" | "hint" | "dense" | "onOpen"> & {
  groups: Group[];
  /** The id of the claim. */
  name: string;
  table: ReactNode;
}) {
  const chart = useRef<HTMLDivElement>(null);
  const plot = useRef<HTMLDivElement>(null);
  const drawing = useRef<SVGSVGElement>(null);
  const answer = useRef<HTMLDivElement>(null);
  const link = useRef<HTMLAnchorElement>(null);
  const scroller = useRef<Scroller>(null);

  // The frame stands in the margin, so the plot is as wide as the chart.
  const [room, setRoom] = useState({ width: 0, most: 0 });
  useLayoutEffect(() => {
    const box = chart.current!;
    const measure = () => {
      const width = box.clientWidth;
      const most = parseFloat(
        getComputedStyle(box).getPropertyValue("--unit-height"),
      );
      setRoom((old) =>
        old.width === width && old.most === most ? old : { width, most },
      );
    };
    measure();
    const eye = new ResizeObserver(measure);
    eye.observe(box);
    return () => eye.disconnect();
  }, [dense]);
  const grid = useMemo(
    () => gridOf(items.length, room.width, room.most),
    [items, room],
  );

  /** The state that a press on the key picked. */
  const [only, setOnly] = useState<StateKey>();
  const [last, setNow] = useState<Now>();
  // An item that left the list answers no more.
  const now = useMemo(() => {
    if (!last || items[last.i]?.id === last.id) return last;
    const i = items.findIndex(({ id }) => id === last.id);
    return i < 0 ? undefined : { ...last, i };
  }, [last, items]);
  const answerWith = (i: number, held: boolean) => {
    const { id } = items[i]!;
    if (now?.id !== id || now.held !== held) setNow({ i, id, held });
  };

  const press = useRef<Press>(undefined);
  const later = useRef<ReturnType<typeof setTimeout>>(undefined);
  /** A scroll of the page that this plot started. */
  const isMoving = useRef(false);

  /** The item at a pointer, or the nearest one. */
  const itemOf = (event: PointerEvent) => {
    const { left, top } = drawing.current!.getBoundingClientRect();
    const view = scroller.current?.box() ?? {
      left: -Infinity,
      right: Infinity,
    };
    // What is out of the view cannot answer.
    const x = Math.max(view.left, Math.min(event.clientX, view.right - 1));
    return itemAt(grid, items.length, x - left, event.clientY - top);
  };
  /** Brings the place of the answer into the window, by the smallest move. */
  const see = () => {
    clearTimeout(later.current);
    if (press.current || !answer.current) return;
    const { top, bottom } = answer.current.getBoundingClientRect();
    const by = Math.min(
      Math.floor(top),
      Math.max(0, Math.ceil(bottom - innerHeight)),
    );
    if (!by) return;
    const level = chart.current!.closest<HTMLElement>("[data-motion]")?.dataset;
    const isCut =
      !["quiet", "plotted"].includes(level?.motion ?? "") ||
      matchMedia("(prefers-reduced-motion: reduce)").matches;
    isMoving.current = !isCut;
    scrollBy({ top: by, behavior: isCut ? "instant" : "smooth" });
  };
  const release = () => {
    clearTimeout(later.current);
    setNow(undefined);
  };
  const focusPlot = () => plot.current!.focus({ preventScroll: true });

  // The page hears what is not in the plot.
  const isNow = Boolean(now);
  useEffect(() => {
    const off = new AbortController();
    const on = <E extends Event>(type: string, listener: (event: E) => void) =>
      document.addEventListener(type, listener as (event: Event) => void, {
        signal: off.signal,
      });
    on("pointerdown", () => {
      clearTimeout(later.current);
      // A finger on the page stops its scroll.
      if (isMoving.current) scrollBy({ behavior: "instant" });
      isMoving.current = false;
    });
    on("pointerup", (event) => {
      press.current = undefined;
      const own = chart.current!;
      // The path says where the press was, also when its target left the page.
      if (event.composedPath().includes(own) || isBehind(own, event)) return;
      release();
    });
    on<globalThis.KeyboardEvent>("keydown", (event) => {
      const own = chart.current!;
      if (event.key !== "Escape" || event.defaultPrevented || !isNow) return;
      if (isBehind(own, event)) return;
      // A dialog around the plot stays open.
      event.preventDefault();
      release();
      // The link and the cross leave the page.
      if (own.contains(document.activeElement)) focusPlot();
    });
    return () => off.abort();
  }, [isNow]);
  useEffect(() => () => clearTimeout(later.current), []);

  /** The buttons and the ids under a grid that scrolls are no place of it. */
  const isGrid = ({ target }: { target: EventTarget }) =>
    !(target as Element).closest(".unit-row");
  const pointer = {
    onPointerDown: (event: PointerEvent) => {
      if (!event.isPrimary || event.button || !isGrid(event)) return;
      if (event.timeStamp - (scroller.current?.moved() ?? -STILL) <= STILL)
        return;
      const { pointerId: id, clientX: x, clientY: y } = event;
      press.current = { id, x, y, isDrag: false };
    },
    onPointerMove: (event: PointerEvent) => {
      if (event.pointerType === "mouse") {
        if (now?.held) return;
        if (isGrid(event)) answerWith(itemOf(event), false);
        else release();
        return;
      }
      const own = press.current;
      if (own?.id !== event.pointerId) return;
      const across = Math.abs(event.clientX - own.x);
      // In a grid that scrolls, a sideways drag is the scroll of the browser.
      if (across > DRAG && across > Math.abs(event.clientY - own.y))
        own.isDrag = !grid.scrolls;
      if (own.isDrag) answerWith(itemOf(event), false);
    },
    onPointerUp: (event: PointerEvent) => {
      const own = press.current;
      if (own?.id !== event.pointerId) return;
      press.current = undefined;
      const i = itemOf(event);
      if (now?.held && now.i === i && !own.isDrag) return release();
      answerWith(i, true);
      scroller.current?.keep(i);
      later.current = setTimeout(see, own.isDrag ? 0 : LATE);
    },
    // The browser took the finger, to scroll the page or the grid.
    onPointerCancel: () => {
      press.current = undefined;
      if (now) answerWith(now.i, true);
    },
    onPointerLeave: (event: PointerEvent) => {
      if (event.pointerType === "mouse" && !now?.held) release();
    },
    // After its click, a tap moves the page no more.
    onClick: () => now && see(),
  };
  const onKeyDown = (event: KeyboardEvent) => {
    if ((event.target as Element).closest("button")) return;
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    if (event.key === "Enter" && link.current) {
      // The press ends here. A keypress after it would press the control that
      // has the focus then, such as the back control of a sheet that the link
      // opened.
      event.preventDefault();
      link.current.click();
    }
    const i = stepOf(grid, items.length, event.key, now?.i);
    if (i === undefined) return;
    event.preventDefault();
    answerWith(i, true);
    scroller.current?.keep(i, "instant");
    see();
  };

  const wide = grid.columns * grid.pitch;
  const high = grid.rows * grid.pitch;
  const [width, height] = grid.scrolls
    ? [wide + 4, high - 1]
    : [room.width, high + 20];
  const item = now && items[now.i];
  // The first pass measures the room, and the browser does not paint it.
  const picture = room.width > 0 && (
    <svg
      className="chart-svg"
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      aria-hidden="true"
      ref={drawing}
    >
      <Marks {...{ grid, items, groups, only }} />
      <g className="chart-front">
        {now && item && (
          <>
            <path
              className="unit-now"
              d={squareOf(grid, now.i, -4, grid.pitch + 7)}
            />
            {now.held && (
              <path
                className="unit-ring"
                d={squareOf(grid, now.i, -1.5, grid.pitch + 2)}
              />
            )}
            <path
              className="unit"
              data-state={item.state}
              d={squareOf(grid, now.i)}
            />
          </>
        )}
      </g>
      {!grid.scrolls && (
        <Ends items={items} low={high - 1} wide={wide - 1} most={width} />
      )}
    </svg>
  );
  return (
    <div className="chart" data-type="units" ref={chart}>
      <div className="unit-key">
        {groups.map((group) => (
          <button
            key={group.state}
            type="button"
            className="unit-mark"
            data-state={group.state}
            aria-pressed={group.state === only}
            onClick={() =>
              setOnly(group.state === only ? undefined : group.state)
            }
          >
            <b>{format(group.count)}</b> <span>{group.name}</span>
          </button>
        ))}
      </div>
      <div
        className="chart-plot"
        tabIndex={0}
        role="group"
        aria-labelledby={name}
        ref={plot}
        onKeyDown={onKeyDown}
        {...pointer}
      >
        {picture && grid.scrolls ? (
          <View grid={grid} items={items} ref={scroller}>
            {picture}
          </View>
        ) : (
          picture
        )}
      </div>
      <div className="unit-answer" ref={answer}>
        {item ? (
          <Answer
            item={item}
            word={nameIn(groups, item)}
            link={link}
            onOpen={onOpen}
          />
        ) : (
          <p>{hint}</p>
        )}
        {now?.held && (
          <button
            type="button"
            className="unit-clear"
            aria-label="Clear the selection"
            onClick={() => {
              release();
              focusPlot();
            }}
          />
        )}
      </div>
      <div className="chart-table">{table}</div>
      <p className="chart-status" role="status">
        {now?.held && item
          ? [
              nameIn(groups, item),
              item.id,
              ...(item.facts ?? []),
              item.title,
            ].join(" · ")
          : ""}
      </p>
    </div>
  );
}

/** One path for each state. A peek does not draw them again. */
const Marks = memo(function Marks({
  grid,
  items,
  groups,
  only,
}: {
  grid: Grid;
  items: readonly UnitItem[];
  groups: Group[];
  only: StateKey | undefined;
}) {
  const paths = useMemo(() => pathsOf(grid, items), [grid, items]);
  return (
    <g className="chart-marks">
      {groups.map(({ state }) => (
        <path
          key={state}
          className="unit"
          data-state={state}
          data-off={(only && only !== state) || undefined}
          d={paths.get(state) ?? ""}
        />
      ))}
    </g>
  );
});

/** The room of one character of an id, in px. */
const CHARACTER = 9;

/** The first and the last id, under a whole grid. */
function Ends({
  items,
  low,
  wide,
  most,
}: {
  items: readonly UnitItem[];
  low: number;
  wide: number;
  most: number;
}) {
  const [first, last] = [items[0]!.id, items.at(-1)!.id];
  // A short list is not as wide as its two ids.
  const room = (first.length + last.length + 2) * CHARACTER;
  return (
    <g className="chart-text">
      <text className="unit-end" x={0} y={low} dy="1rem">
        {first}
      </text>
      {items.length > 1 && (
        <text
          className="unit-end"
          x={Math.min(most, Math.max(wide, room))}
          y={low}
          dy="1rem"
          textAnchor="end"
        >
          {last}
        </text>
      )}
    </g>
  );
}

/** What the plot asks a grid that scrolls. */
interface Scroller {
  box: () => DOMRect;
  /** When the grid moved last, on the clock of the events. */
  moved: () => number;
  /** Moves an item into the view, with its ring. */
  keep: (i: number, behavior?: ScrollBehavior) => void;
}

/** The view of a grid that scrolls, and the row under it. */
function View({
  grid,
  items,
  children,
  ref,
}: {
  grid: Grid;
  items: readonly UnitItem[];
  children: ReactNode;
  ref: RefObject<Scroller | null>;
}) {
  const view = useRef<HTMLDivElement>(null);
  const moved = useRef(-STILL);
  /** How far the view stands from the newest end, in px. */
  const toEnd = useRef(0);
  const [{ from, to }, setPlace] = useState(() => viewAt(grid, Infinity));
  // While the grid moves, React works only when another column is the first.
  const read = () => {
    const { scrollLeft, scrollWidth } = view.current!;
    // In a page that just got narrower the view is not as wide as its grid.
    toEnd.current = Math.max(0, scrollWidth - viewWidth(grid) - scrollLeft);
    const place = viewAt(grid, scrollLeft);
    setPlace((old) =>
      old.from === place.from && old.to === place.to ? old : place,
    );
  };
  const go = (left: number, behavior: ScrollBehavior = "auto") =>
    view.current!.scrollTo({ left, behavior });
  // It opens at the newest end, and it stays there when its width changes.
  useLayoutEffect(() => {
    const own = view.current!;
    own.style.setProperty("--unit-view", `${viewWidth(grid)}px`);
    go(own.scrollWidth - own.clientWidth - toEnd.current, "instant");
    read();
  }, [grid]);
  useImperativeHandle(ref, () => ({
    box: () => view.current!.getBoundingClientRect(),
    moved: () => moved.current,
    keep: (i, behavior) => {
      const { scrollLeft } = view.current!;
      const left = viewWith(grid, i, scrollLeft);
      if (left !== scrollLeft) go(left, behavior);
    },
  }));
  /** Moves the view by its width, less one column. */
  const turn = (way: number) =>
    go((from + way * (grid.view - 1)) * grid.pitch + RING);
  const last = Math.min(items.length, to * grid.rows) - 1;
  return (
    <>
      <div
        className="unit-view"
        // The arrow keys of the plot move it, so it is no stop of its own.
        tabIndex={-1}
        ref={view}
        onScroll={(event) => {
          moved.current = event.timeStamp;
          read();
        }}
      >
        {children}
      </div>
      <div className="unit-row">
        <button
          type="button"
          className="btn"
          disabled={!from}
          onClick={() => turn(-1)}
        >
          Older
        </button>
        <span>{items[from * grid.rows]?.id}</span>
        <span>{items[last]?.id}</span>
        <button
          type="button"
          className="btn"
          disabled={to === grid.columns}
          onClick={() => turn(1)}
        >
          Newer
        </button>
      </div>
    </>
  );
}

/** What the plot says about one item. The row of its links has its place after
 * the link. */
function Answer({
  item,
  word,
  link,
  onOpen,
}: {
  item: UnitItem;
  word: string;
  link: RefObject<HTMLAnchorElement | null>;
  onOpen: UnitPlotProps["onOpen"];
}) {
  const facts = item.facts?.slice(0, 2) ?? [];
  const open = (event: MouseEvent | KeyboardEvent) => {
    // With a modifier key the browser opens a new tab or a new window.
    const { metaKey, ctrlKey, shiftKey, altKey } = event;
    if (!onOpen || event.defaultPrevented) return;
    if (metaKey || ctrlKey || shiftKey || altKey) return;
    event.preventDefault();
    onOpen(item.id, link.current!);
  };
  return (
    <>
      <p className="unit-mark" data-state={item.state}>
        <b>{word}</b> <code>{item.id}</code>
      </p>
      <p className="unit-title">{item.title}</p>
      {facts.length > 0 && <p className="unit-facts">{facts.join("\n")}</p>}
      <a
        className="btn"
        href={item.href}
        ref={link}
        aria-haspopup={onOpen && "dialog"}
        // Enter is a click on a link, and Space is not.
        onClick={open}
        onKeyDown={(event) => {
          if (event.key === " " && !event.repeat) open(event);
        }}
      >
        {`Open ${item.id}`}
      </a>
    </>
  );
}
