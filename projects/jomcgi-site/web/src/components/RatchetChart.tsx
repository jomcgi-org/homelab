import {
  Fragment,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
} from "react";
import { Button } from "@astryxdesign/core/Button";
import { Cross, Head, T, count, n } from "./PerfLoopFigures";
import {
  stairScale,
  stairSteps,
  trialHash,
  trialIn,
  type StairStep,
} from "./staircase";

// The path of a ratchet, with a readout of one trial. The page of the server
// has each trial, its numbers and its link, so the figure needs no script and no
// request. Script adds the selection: a mouse previews a trial, and a press or
// the keys keep one. Astryx has no step line, and its Slider cannot stand over a
// drawing (DESIGN.md, "Hand-built pieces").

export type RatchetTrial = {
  /** The value of the metric, when Gate 2 measured the patch. */
  value?: number;
  /** What a kept patch did, or why the loop dropped one, in one to three words
   * on the wide drawing. */
  label: ReactNode;
  /** The same in a full line. A name of code stands between backticks. */
  detail: string;
  /** The patch moved the ratchet. */
  kept?: boolean;
};

type RatchetProps = {
  /** The name of the metric, which is on a scale from zero. */
  metric: string;
  /** The unit of a value in the readout, such as "cycles". */
  unit: string;
  baseline: number;
  trials: RatchetTrial[];
  /** The whole change, such as "−57.4%". */
  total: string;
  /** What a screen reader gets for the drawing. */
  label: string;
  /** The address of the run that has the record of each trial. */
  run: string;
};

/** A value with the decimals that the record has. */
const exact = (value: number) =>
  value.toLocaleString("en-US", { maximumFractionDigits: 1 });
const plain = (text: string) => text.replaceAll("`", "");
/** A line of text with its names of code. */
const Words = ({ children }: { children: string }) =>
  children
    .split("`")
    .map((part, i) =>
      i % 2 ? <code key={i}>{part}</code> : <Fragment key={i}>{part}</Fragment>,
    );

/** What the loop did with a trial, in the same words in each place. */
const verdict = ({ kept }: RatchetTrial) => (kept ? "kept" : "rejected");

/** The change of a trial against the best value before it. */
function change({ value }: StairStep, before: number) {
  if (value === undefined) return undefined;
  const percent = (Math.abs(value - before) / before) * 100;
  return `${percent.toFixed(1)}% ${value > before ? "above" : "below"}`;
}

// ---------------------------------------------------------------------------
// The drawing.

/** The fixed coordinates of a drawing. */
type Frame = {
  width: number;
  height: number;
  left: number;
  right: number;
  top: number;
  bottom: number;
};
const WIDE: Frame = {
  ...{ width: 1104, height: 342 },
  ...{ left: 40, right: 1040, top: 10, bottom: 310 },
};
const NARROW: Frame = {
  ...{ width: 340, height: 258 },
  ...{ left: 40, right: 334, top: 10, bottom: 226 },
};
/** The place of the label of a rejected value on the wide drawing, from its
 * mark down: two lines, and the end of the leader over them. */
const LABEL = { from: 46, to: 86 };
/** The distance between two trials. The baseline has the first place. */
const slotOf = ({ left, right }: Frame, trials: number) =>
  (right - left) / (trials + 1);

/** The trial that is the nearest one to a place in a drawing. */
export function nearest(frame: Frame, trials: number, x: number) {
  const slot = Math.round((x - frame.left) / slotOf(frame, trials) - 0.5);
  return Math.min(trials, Math.max(1, slot));
}

/** The steps: the best value holds until a patch is kept. */
function path(
  baseline: number,
  steps: StairStep[],
  x: (slot: number) => number,
  y: (value: number) => number,
  end: number,
) {
  let d = `M${n(x(0))} ${n(y(baseline))}`;
  for (const { number, state, value } of steps)
    if (state === "kept") d += `H${n(x(number))}V${n(y(value!))}`;
  return d + `H${n(end)}`;
}

/** The mark of a trial: a dot for a kept one, a hollow dot with a cross for a
 * value that the loop rejected, and a cross for no measurement. */
function TrialMark({
  state,
  x,
  y,
  r,
}: {
  state: StairStep["state"];
  x: number;
  y: number;
  r: number;
}) {
  if (state === "kept")
    return (
      <circle className="opt-dot" data-role="focal" cx={n(x)} cy={n(y)} r={r} />
    );
  if (state === "unmeasured") return <Cross x={x} y={y} r={r * 0.75} />;
  return (
    <>
      <circle
        className="opt-dot"
        data-role="hollow"
        cx={n(x)}
        cy={n(y)}
        r={r}
      />
      <Cross x={x} y={y} r={r * 0.42} />
    </>
  );
}

function RatchetArt({
  baseline,
  trials,
  total,
  label,
  steps,
  active,
  wide,
}: RatchetProps & {
  steps: StairStep[];
  active: number | undefined;
  wide: boolean;
}) {
  const frame = wide ? WIDE : NARROW;
  const { width, height, left, right, top, bottom } = frame;
  const slot = slotOf(frame, trials.length);
  // Zero is always on the scale.
  const { ticks, max } = stairScale([
    0,
    baseline,
    ...trials.flatMap(({ value }) => value ?? []),
  ]);
  const x = (number: number) => left + slot * (number + 0.5);
  const y = (value: number) => bottom - ((bottom - top) * value) / max;
  const last = steps.findLast(({ state }) => state === "kept")!;
  const [from, to] = [y(baseline), y(last.value!)];
  const rule = wide ? right + 20 : right - 6;
  const r = wide ? 6 : 5;
  const on = active === undefined ? undefined : steps[active - 1];
  return (
    <svg
      className="opt-art"
      data-from={wide ? "69" : undefined}
      data-until={wide ? undefined : "69"}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={label}
    >
      {ticks.map((tick) => (
        <g key={tick}>
          <path
            className={tick ? "opt-grid" : "opt-axis"}
            d={`M${left} ${n(y(tick))}H${right}`}
          />
          <T x={left - 8} y={y(tick) + 5} at="end" kind="tick">
            {tick >= 1000 ? `${tick / 1000}k` : tick}
          </T>
        </g>
      ))}

      {/* The trial that the readout explains: a line through its column, a ring
       * on what it measured and a bar on the best value that stays. */}
      {on && (
        <path
          className="opt-cursor"
          d={
            `M${n(x(on.number))} ${top}` +
            // The line stops over the label of a rejected value and goes on
            // under it.
            (wide && on.state === "dropped"
              ? `V${n(y(on.value!) + LABEL.from)}M${n(x(on.number))} ${n(y(on.value!) + LABEL.to)}`
              : "") +
            `V${bottom}`
          }
        />
      )}

      {/* The baseline, and the whole change against it. */}
      <path className="opt-ref" d={`M${n(x(0))} ${n(from)}H${rule}`} />
      <path className="opt-flow" d={`M${rule} ${n(from)}V${n(to - 8)}`} />
      <Head x={rule} y={to} to="down" />
      <T
        x={rule - (wide ? 14 : 10)}
        y={(from + to) / 2 + (wide ? 10 : 4)}
        at="end"
        kind="total"
        halo
      >
        {total}
      </T>
      <T
        x={wide ? x(0) + 12 : x(1) + 10}
        y={from + (wide ? 24 : 21)}
        kind="value"
      >
        {count(baseline)}
      </T>
      <T
        x={wide ? rule : right}
        y={to + 24}
        at={wide ? "middle" : "end"}
        kind="value"
      >
        {count(last.value!)}
      </T>

      <path className="opt-step" d={path(baseline, steps, x, y, right)} />
      <circle
        className="opt-dot"
        data-role="start"
        cx={n(x(0))}
        cy={n(from)}
        r={r - 0.5}
      />
      <T x={x(0)} y={bottom + 22} at="middle" kind="tick">
        base
      </T>
      {steps.map((step, i) => {
        const { number, state, value } = step;
        const at = x(number);
        const own = value === undefined ? bottom : y(value);
        return (
          <g key={number}>
            <TrialMark state={state} x={at} y={own} r={r} />
            <T
              x={at}
              y={bottom + 22}
              at="middle"
              kind={number === active ? "on" : "tick"}
            >
              {number}
            </T>
            {/* The label of a kept patch stands in the notch of its step. The
             * last one has a neighbour there, so it stands below. */}
            {wide && state === "kept" && (
              <T x={at + 12} y={own + (step === last ? 24 : -11)} halo>
                {trials[i]!.label}
              </T>
            )}
            {wide && state === "unmeasured" && (
              <T x={at} y={own - 14} at="middle" kind="muted" halo>
                {trials[i]!.label}
              </T>
            )}
            {state === "dropped" && (
              <>
                <path
                  className="opt-leader"
                  d={`M${n(at)} ${n(own + r + 1)}V${n(own + 46)}`}
                />
                {/* Two lines in the middle of the column, so the label stays
                 * between the lines of the trials beside it. */}
                {wide ? (
                  <T x={at} y={own + 62} at="middle" kind="value" halo>
                    {count(value!)}
                    <tspan className="opt-plain" x={n(at)} dy="18">
                      {trials[i]!.label}
                    </tspan>
                  </T>
                ) : (
                  <T x={at - 8} y={own + 48} at="end" kind="value" halo>
                    {count(value!)}{" "}
                    <tspan className="opt-plain">rejected</tspan>
                  </T>
                )}
              </>
            )}
          </g>
        );
      })}
      {on && (
        <>
          {on.state !== "kept" && (
            <path
              className="opt-held"
              d={`M${n(x(on.number) - 12)} ${n(y(on.best!))}h24`}
            />
          )}
          <circle
            className="opt-ring"
            cx={n(x(on.number))}
            cy={n(on.value === undefined ? bottom : y(on.value))}
            r={on.state === "dropped" ? r : r + 4}
          />
        </>
      )}
    </svg>
  );
}

const marks = [
  ["line", "best retained"],
  ["kept", "kept"],
  ["dropped", "measured, rejected"],
  ["unmeasured", "not measured"],
] as const;

/** A mark of the drawing in a line of text. */
const KeyMark = ({ state }: { state: (typeof marks)[number][0] }) => (
  <svg className="opt-key-mark" viewBox="0 0 16 16" aria-hidden="true">
    {state === "line" ? (
      <path className="opt-step" d="M0 8h16" />
    ) : (
      <TrialMark state={state} x={8} y={8} r={5.5} />
    )}
  </svg>
);
const markOf = ({ state }: StairStep) =>
  state === "missing" ? "unmeasured" : state;

// ---------------------------------------------------------------------------
// The selection.

/** The trial that the address names, when the run has it. */
function asked(trials: number) {
  const number = trialIn(window.location.hash.slice(1));
  return number !== undefined && number <= trials ? number : undefined;
}
/** Writes the address and the state of this step of the history. A selection
 * adds no step, so Back leaves the page. */
function rewrite(hash: string, state: unknown = window.history.state) {
  try {
    window.history.replaceState(
      state,
      "",
      window.location.pathname + window.location.search + hash,
    );
  } catch {
    // A browser can refuse many changes in a short time. The next one passes.
  }
}
/** The key of the place of the reader in this step of the history: the scroll
 * position, and whether the list is open. The browser has a position of its own,
 * but it returns to that one while the list is closed and the fonts are not
 * there, so the page then stands some lines away from it. */
const PLACE = "ratchetPlace";
type Place = { y: number; open: boolean };
function savePlace(list: HTMLDetailsElement | null) {
  const place: Place = {
    y: Math.round(window.scrollY),
    open: list?.open ?? false,
  };
  const was: Place | undefined = window.history.state?.[PLACE];
  if (was?.y === place.y && was.open === place.open) return;
  rewrite(window.location.hash, { ...window.history.state, [PLACE]: place });
}
/** What a reader does to move the page. */
const MOVES = ["wheel", "touchstart", "pointerdown", "keydown"] as const;
/** Returns to the place that the reader left: at once, and again when the page
 * has its fonts and its last height. A reader who moves the page first keeps
 * it. `done` runs at the end, and the result stops all of it. */
function restorePlace(list: HTMLDetailsElement | null, done: () => void) {
  const place: Place | undefined = window.history.state?.[PLACE];
  if (typeof place?.y !== "number") {
    done();
    return () => {};
  }
  if (list && place.open) list.open = true;
  const auto = window.history.scrollRestoration;
  window.history.scrollRestoration = "manual";
  const go = () => window.scrollTo({ top: place.y, behavior: "instant" });
  let isOver = false;
  const finish = () => {
    if (isOver) return;
    isOver = true;
    window.history.scrollRestoration = auto;
    for (const move of MOVES) window.removeEventListener(move, finish, true);
    done();
  };
  for (const move of MOVES) window.addEventListener(move, finish, true);
  go();
  void (async () => {
    if (document.readyState !== "complete")
      await new Promise((loaded) =>
        window.addEventListener("load", loaded, { once: true }),
      );
    await document.fonts?.ready;
    if (isOver) return;
    go();
    finish();
  })();
  return finish;
}

/** The best value after each trial, as a path of steps on a scale from zero.
 * The readout has one fixed box for each trial, so a selection moves nothing. */
export function RatchetChart(props: RatchetProps) {
  const { metric, unit, baseline, trials, total, run } = props;
  const end = trials.length;
  const steps = stairSteps(
    trials.map(({ value, kept = false }, i) => ({
      ...{ number: i + 1, value, kept },
    })),
    end,
    baseline,
  );
  const [pinned, setPinned] = useState<number>();
  const [preview, setPreview] = useState<number>();
  const [said, setSaid] = useState("");
  const active = preview ?? pinned;
  const scrub = useRef<HTMLDivElement>(null);
  const evidence = useRef<HTMLAnchorElement>(null);
  const list = useRef<HTMLDetailsElement>(null);

  // Back and a reload find the trial in the address and the place in the state.
  useLayoutEffect(() => {
    const follow = () => {
      const number = asked(end);
      if (number !== undefined) setPinned(number);
    };
    follow();
    // The page moves by itself until it is back at its place, and those
    // positions are not the reader's.
    let isBack = false;
    let saving = 0;
    const save = () => {
      window.clearTimeout(saving);
      if (isBack) savePlace(list.current);
    };
    const scrolled = () => {
      window.clearTimeout(saving);
      saving = window.setTimeout(save, 150);
    };
    const stop = restorePlace(list.current, () => (isBack = true));
    const fold = list.current;
    window.addEventListener("hashchange", follow);
    window.addEventListener("scroll", scrolled, { passive: true });
    // A link of the page can take the reader away before the scroll is saved.
    window.addEventListener("click", save, true);
    fold?.addEventListener("toggle", save);
    return () => {
      isBack = false;
      stop();
      window.clearTimeout(saving);
      window.removeEventListener("hashchange", follow);
      window.removeEventListener("scroll", scrolled);
      window.removeEventListener("click", save, true);
      fold?.removeEventListener("toggle", save);
    };
  }, [end]);

  const before = (number: number) => steps[number - 2]?.best ?? baseline;
  const held = (step: StairStep) =>
    `${count(step.best!)}${step.state === "kept" ? "" : ", unchanged"}`;
  const words = (number: number) => {
    const step = steps[number - 1]!;
    const trial = trials[number - 1]!;
    const against = change(step, before(number));
    return (
      `Trial ${number}, ${verdict(trial)}: ${plain(trial.detail)}. ` +
      (against
        ? `Measured ${count(step.value!)} ${unit}, ${against} the best before it, ${count(before(number))}. `
        : "Not measured. ") +
      `Best retained: ${held(step)}.`
    );
  };
  const hrefOf = (number: number) => `${run}#${trialHash(number)}`;

  const pin = (number: number, speak = false) => {
    setPinned(number);
    setPreview(undefined);
    rewrite(`#${trialHash(number)}`);
    if (speak) setSaid(words(number));
  };
  const clear = () => {
    // The link goes away, so the chart takes its focus.
    if (document.activeElement === evidence.current) scrub.current?.focus();
    setPinned(undefined);
    setPreview(undefined);
    setSaid("No trial selected.");
    if (trialIn(window.location.hash.slice(1)) !== undefined) rewrite("");
  };
  const previous = () =>
    pinned !== undefined && pinned > 1 && pin(pinned - 1, true);
  const next = () => (pinned ?? 0) < end && pin((pinned ?? 0) + 1, true);

  const keys = (event: KeyboardEvent<HTMLElement>) => {
    // Alt with an arrow is Back, and other pairs belong to the browser too.
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey)
      return;
    const onChart = event.target === scrub.current;
    const speak = !onChart;
    if (event.key === "ArrowLeft") pin(Math.max(1, (pinned ?? 1) - 1), speak);
    else if (event.key === "ArrowRight")
      pin(Math.min(end, (pinned ?? 0) + 1), speak);
    else if (event.key === "Home") pin(1, speak);
    else if (event.key === "End") pin(end, speak);
    else if (event.key === "Escape" && active !== undefined) clear();
    else if (event.key === "Enter" && onChart && pinned !== undefined)
      evidence.current?.click();
    else return;
    event.preventDefault();
  };

  /** The trial under a pointer, in the drawing that the page shows. */
  const under = (clientX: number) => {
    const box = scrub.current!.getBoundingClientRect();
    const isWide =
      scrub
        .current!.parentElement!.querySelector("[data-from]")!
        .getBoundingClientRect().width > 0;
    const frame = isWide ? WIDE : NARROW;
    return nearest(
      frame,
      end,
      ((clientX - box.left) / (box.width || 1)) * frame.width,
    );
  };
  const hover = (event: PointerEvent) => {
    if (event.pointerType !== "touch") setPreview(under(event.clientX));
  };

  const last = steps.findLast(({ state }) => state === "kept")!;
  return (
    <div className="opt-ratchet">
      <div className="opt-plot" onKeyDown={keys}>
        <p className="opt-legend">
          <span className="opt-legend-metric">{metric}</span>
          {marks.map(([state, name]) => (
            <span key={state}>
              <KeyMark state={state} />
              {name}
            </span>
          ))}
        </p>
        <div className="opt-stage">
          <RatchetArt {...props} steps={steps} active={active} wide />
          <RatchetArt {...props} steps={steps} active={active} wide={false} />
          {/* The browser sends a click for a tap, and none for a scroll, a
           * pinch or a touch that it cancels. */}
          <div
            className="opt-scrub"
            ref={scrub}
            role="slider"
            tabIndex={0}
            aria-label="Trial"
            aria-orientation="horizontal"
            aria-valuemin={0}
            aria-valuemax={end}
            aria-valuenow={pinned ?? 0}
            aria-valuetext={
              pinned === undefined ? "No trial selected" : words(pinned)
            }
            aria-keyshortcuts="ArrowLeft ArrowRight Home End Enter Escape"
            onPointerMove={hover}
            onPointerLeave={() => setPreview(undefined)}
            onPointerCancel={() => setPreview(undefined)}
            onClick={(event) => pin(under(event.clientX))}
          />
        </div>
      </div>

      <div className="opt-side">
        <div className="opt-readout">
          <Panel
            isShown={active === undefined}
            name={
              <>
                <KeyMark state="line" />
                <strong>
                  {end} trials, {steps.filter((s) => s.state === "kept").length}{" "}
                  kept
                </strong>
              </>
            }
            facts={[
              ["Baseline", <Value key="" value={baseline} unit={unit} />],
              ["Change", `${total} against the baseline`],
              [
                "Best retained",
                <Fragment key="">
                  <Value value={last.value!} /> from trial {last.number}
                </Fragment>,
              ],
            ]}
          />
          {steps.map((step, i) => {
            const trial = trials[i]!;
            const { number } = step;
            return (
              <Panel
                key={number}
                isShown={active === number}
                name={
                  <>
                    <KeyMark state={markOf(step)} />
                    <strong>
                      Trial {number} {verdict(trial)}:
                    </strong>{" "}
                    <Words>{trial.detail}</Words>
                  </>
                }
                facts={[
                  [
                    "Measured",
                    step.value === undefined ? (
                      "nothing: no benchmark ran"
                    ) : (
                      <Value key="" value={step.value} unit={unit} />
                    ),
                  ],
                  [
                    "Change",
                    step.value === undefined ? (
                      "none"
                    ) : (
                      <Fragment key="">
                        {change(step, before(number))} the{" "}
                        {before(number) === baseline
                          ? "baseline"
                          : "previous best"}{" "}
                        of <Value value={before(number)} />
                      </Fragment>
                    ),
                  ],
                  ["Best retained", <strong key="">{held(step)}</strong>],
                ]}
              />
            );
          })}
        </div>
        <div className="opt-steps" onKeyDown={keys}>
          <Button
            label="Previous"
            aria-label="Previous trial"
            isDisabled={(pinned ?? 1) === 1}
            onClick={previous}
          />
          <Button
            label="Next"
            aria-label="Next trial"
            isDisabled={pinned === end}
            onClick={next}
          />
          {pinned === undefined ? (
            <span className="opt-hint">
              Select a trial, or step through them.
            </span>
          ) : (
            <a
              className="opt-evidence"
              ref={evidence}
              href={hrefOf(active!)}
              // Back must find this trial, also after a link to a section.
              onClick={() => pin(active!)}
            >
              Open trial {active} in the run
            </a>
          )}
        </div>
        <details className="opt-all" ref={list} suppressHydrationWarning>
          <summary>See all {end} trials</summary>
          <ol className="opt-key">
            {steps.map((step, i) => {
              const { number, value } = step;
              const trial = trials[i]!;
              return (
                <li key={number} data-state={trial.kept ? "kept" : "dropped"}>
                  <button
                    type="button"
                    aria-pressed={number === pinned}
                    onClick={() => pin(number)}
                  >
                    <span className="opt-key-name">{number}</span>
                    <KeyMark state={markOf(step)} />
                    <span>
                      {value !== undefined && <strong>{count(value)} </strong>}
                      <Words>{trial.detail}</Words>
                      <span className="opt-sr">, {verdict(trial)}</span>
                    </span>
                  </button>
                  <a
                    href={hrefOf(number)}
                    aria-label={`Open trial ${number} in the run`}
                    onClick={() => pin(number)}
                  >
                    Open
                  </a>
                </li>
              );
            })}
          </ol>
        </details>
        <p className="opt-sr" role="status">
          {said}
        </p>
      </div>
    </div>
  );
}

/** A rounded value, and the one of the record when it has decimals. */
const Value = ({ value, unit }: { value: number; unit?: string }) => (
  <>
    <strong>{count(value)}</strong>
    {unit && ` ${unit}`}
    {exact(value) !== count(value) && ` (${exact(value)})`}
  </>
);

/** One box of the readout. All boxes have the same place, and the page shows
 * one, so the largest one decides the height. */
function Panel({
  isShown,
  name,
  facts,
}: {
  isShown: boolean;
  name: ReactNode;
  facts: [string, ReactNode][];
}) {
  return (
    <div
      className="opt-panel"
      data-shown={isShown || undefined}
      aria-hidden={!isShown || undefined}
    >
      <p className="opt-panel-name">{name}</p>
      <dl>
        {facts.map(([term, value]) => (
          <div key={term}>
            <dt>{term}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}
