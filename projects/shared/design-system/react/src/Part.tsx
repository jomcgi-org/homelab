import {
  type ReactElement,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";
import { Frame } from "./Frame.tsx";
import {
  type Cause,
  CAUSES,
  eachMinute,
  follow,
  FORMS,
  loadOf,
  NO_CAUSE,
  type PartSpan,
  type PartTime,
  SILENT,
  spanOf,
  timeOf,
  WAIT,
} from "./load.ts";
import { NoteProvider, useHolder } from "./note.ts";
import { type RootProps, rootProps } from "./root.ts";
import { SectionHead } from "./Section.tsx";

type Sentence = string | ReactElement;

/** The state of the data. With no `load` the part has its data. */
export type PartState =
  | { load?: undefined; cause?: undefined; why?: Sentence }
  | { load: "loading"; cause?: undefined; why?: Sentence }
  | { load: "empty"; cause?: undefined; why: Sentence }
  | {
      load: "failed";
      /** Without it the part says that the cause is not known. */
      cause?: Cause;
      why?: Sentence;
    };

/** The time of the data, and how long it stays fresh. */
type Age =
  { at: PartTime; fresh: PartSpan } | { at?: undefined; fresh?: PartSpan };

/** A chapter, or a figure with a chart that the app draws. */
type Container =
  | {
      title: Sentence;
      /** The note at the end of the head line. */
      fact?: ReactNode;
      children?: ReactNode;
      source?: undefined;
      claim?: undefined;
      comment?: undefined;
      chart?: undefined;
    }
  | {
      source: Sentence;
      /** The finding. It does not show while the part has no data. */
      claim?: ReactNode;
      comment?: ReactNode;
      /** The app draws it. It is not in the page while the part has no data. */
      chart?: ReactNode;
      title?: undefined;
      fact?: undefined;
      children?: undefined;
    };

export type PartProps = {
  /** The name of the part, such as "queue". */
  name: string;
  /** Loads the data again. With it a part that failed has "Try again". */
  onRetry?: () => void;
} & PartState &
  Age &
  Container &
  RootProps;

/** Moves the focus to the part around an element that goes. */
function focusPart(element: HTMLElement) {
  const part = element.closest<HTMLElement>("[data-part]");
  if (!part) return;
  if (!part.hasAttribute("tabindex")) part.tabIndex = -1;
  part.focus({ preventScroll: true });
}

/** The caption, the claim or the heading of the part around an element. */
function nameAround(element: HTMLElement) {
  const part = element.closest<HTMLElement>("[data-part]");
  const inFigure = part?.matches(".figure")
    ? [part.querySelector("caption"), part.querySelector(".claim")]
    : [];
  return [...inFigure, part?.closest(".section")?.querySelector("h2")]
    .map((each) => each?.textContent.replace(/\s+/g, " ").trim())
    .find(Boolean);
}

/** The cause, and the button when the app can load again. */
function Note({
  name,
  cause,
  onRetry,
}: Pick<PartProps, "name" | "cause" | "onRetry">) {
  const note = useRef<HTMLDivElement>(null);
  const [label, setLabel] = useState(name);
  useLayoutEffect(() => setLabel(nameAround(note.current!) ?? name));
  // The button goes, and the reader does not lose the place in the page.
  const button = useCallback(
    (element: HTMLButtonElement) => () => {
      if (element === document.activeElement) focusPart(element);
    },
    [],
  );
  return (
    <div className="fail" ref={note}>
      <p>{CAUSES.get(cause ?? "") ?? NO_CAUSE}</p>
      {onRetry && (
        <button
          className="btn"
          type="button"
          aria-label={`Try again: ${label}`}
          ref={button}
          onClick={(event) => {
            focusPart(event.currentTarget);
            onRetry();
          }}
        >
          Try again
        </button>
      )}
    </div>
  );
}

/** Writes one error on the console for a value with no meaning. The types refuse
 * most of them, and data of a server has no types. */
function useFault(
  name: string,
  attribute: keyof typeof FORMS,
  text: string | undefined,
  value: unknown,
) {
  const isWrong = text !== undefined && value === undefined;
  useEffect(() => {
    if (isWrong)
      console.error(
        `Part "${name}": ${attribute}="${text}" is not one of: ${FORMS[attribute]}`,
      );
  }, [isWrong, name, attribute, text]);
}

/** The state place: the mark and the words of the state, for a line of the
 * part. */
function usePlace({ name, load: given, at, fresh, cause }: PartProps) {
  const load = loadOf(given);
  const [time, span] = [timeOf(at), spanOf(fresh)];
  useFault(name, "data-load", given, load);
  useFault(name, "data-at", at, time);
  useFault(name, "data-fresh", fresh, span);
  useFault(
    name,
    "data-cause",
    load === "failed" ? cause : undefined,
    CAUSES.get(cause ?? ""),
  );

  const [said, tell] = useReducer(follow, SILENT);
  useLayoutEffect(() => {
    const update = () => tell({ load, at: time, fresh: span, now: Date.now() });
    update();
    // Only an age changes with the clock.
    return load || time === undefined || span === undefined
      ? undefined
      : eachMinute(update);
  }, [load, time, span]);
  useEffect(() => {
    if (load !== "loading") return;
    const timer = setTimeout(() => tell("waited"), WAIT);
    return () => clearTimeout(timer);
  }, [load]);
  return (
    <span
      className="state load"
      role="status"
      aria-live={said.live}
      data-state={said.mark}
    >
      {said.words}
      {said.more && <span>{said.more}</span>}
    </span>
  );
}

/** A chapter or a figure that says the state of its data: it loads, there is
 * none, it is late, or it did not come. */
export function Part(props: PartProps) {
  const { name, load: given, at, fresh, cause, why, onRetry } = props;
  const load = loadOf(given);
  const place = usePlace(props);
  const { holder, offer } = useHolder();
  const note = load === "failed" && <Note {...{ name, cause, onRetry }} />;
  const sentence = why !== undefined && <p className="why">{why}</p>;
  const attributes = {
    "data-part": name,
    "data-load": given,
    "data-at": at,
    "data-fresh": fresh,
    "data-cause": cause,
    "data-retry": onRetry && "",
  };
  if (props.title === undefined) {
    const { claim, comment, chart, source } = props;
    return (
      <figure {...rootProps("figure", props)} {...attributes}>
        <figcaption className="claim">{claim}</figcaption>
        {comment !== undefined && <p className="comment">{comment}</p>}
        <Frame load={load} message={load === "empty" ? sentence : note}>
          {chart}
        </Frame>
        {load !== "empty" && sentence}
        <p className="source">
          {source}
          {place}
        </p>
      </figure>
    );
  }
  const { title, id, fact, children } = props;
  return (
    <section
      {...rootProps("section", { ...props, id: undefined })}
      {...attributes}
    >
      <SectionHead {...{ title, id, fact }}>{place}</SectionHead>
      <div className="section-body">
        {!holder && note}
        <NoteProvider value={{ note, holder, offer }}>{children}</NoteProvider>
        {sentence}
      </div>
    </section>
  );
}
