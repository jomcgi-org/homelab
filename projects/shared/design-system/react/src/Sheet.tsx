import {
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Move } from "./move.ts";
import { type RootProps, rootProps } from "./root.ts";
import { State } from "./State.tsx";
import type { StateKey } from "./states.ts";

/** One stop on the way of an item. */
export interface Stop {
  name: string;
  state: "done" | "now" | "next";
}

export interface SheetProps extends Omit<RootProps, "id"> {
  /** The router of the caller says it, from the address. */
  open: boolean;
  /** The reader wants to close: the back control, Escape, a click beside the
   * sheet or a drag. The caller goes back in the history, and then sets `open`
   * to false. */
  onClose: () => void;
  /** The element that the sheet grows from and goes back to: what `Row` gives
   * to `onOpen`. Without it the sheet fades. */
  origin?: Element | null;
  /** The name of the dialog, when it is not the title. */
  label?: string;
  state?: StateKey;
  /** The key of the item, such as HOME-12. A new item cuts the content over. The
   * sheet knows it by its key. Without one it goes by a title that is a text, and
   * then by its `origin`. */
  id?: string;
  title: ReactNode;
  facts?: ReactNode;
  route?: readonly Stop[];
  /** The words of the back control, such as "Back to Working". */
  back?: string;
  /** The item before and the item after this one in the list. At an end of the
   * list one of them is absent. */
  onPrevious?: () => void;
  onNext?: () => void;
  children?: ReactNode;
}

/** One item over the page of the reader. Keep it in the page while it is
 * closed, or it cannot go back to its row. */
export function Sheet(props: SheetProps) {
  const { open } = props;
  const [there, setThere] = useState(open);
  // The caller has no item when the address is the list again. The sheet keeps
  // its last one until it is back in its row.
  const last = useRef(props);
  useLayoutEffect(() => {
    if (open) last.current = props;
  });
  if (open && !there) setThere(true);
  if (!open && !there) return null;
  return (
    <Dialog
      {...(open ? props : last.current)}
      open={open}
      onGone={() => setThere(false)}
    />
  );
}

const STATES = { done: "Done", now: "Now", next: "Next" };
/** Keys that scroll the sheet, in shares of its height. */
const SCROLL: Record<string, number> = {
  ArrowUp: -0.1,
  ArrowDown: 0.1,
  PageUp: -0.9,
  PageDown: 0.9,
  Home: -Infinity,
  End: Infinity,
};
const FIELD = "input, select, textarea, [contenteditable]";
const STOPS =
  ":is(a[href], button, summary, input, select, textarea, [tabindex='0']):not(:disabled)";
/** The caller has this long to close, in ms. Then the reader can ask again. */
const ANSWER = 1000;

function Dialog({
  open,
  onClose,
  onGone,
  origin = null,
  label,
  state,
  id,
  title,
  facts,
  route,
  back = "Back",
  onPrevious,
  onNext,
  children,
  ...root
}: SheetProps & { onGone: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const view = useRef<HTMLDivElement>(null);
  const move = useRef<Move>(null);
  const name = useId();

  // A caller goes back in the history, and that takes a moment. A second
  // Escape in this time would leave the page of the reader.
  const asked = useRef<ReturnType<typeof setTimeout>>(undefined);
  const close = () => {
    if (!open || asked.current) return;
    asked.current = setTimeout(() => {
      asked.current = undefined;
      move.current?.settle();
    }, ANSWER);
    onClose();
  };
  const answered = () => {
    clearTimeout(asked.current);
    asked.current = undefined;
  };

  const now = useRef({ close, onGone });
  useLayoutEffect(() => {
    now.current = { close, onGone };
  });
  useLayoutEffect(() => {
    const own = new Move(dialog.current!, {
      close: () => now.current.close(),
      gone: () => now.current.onGone(),
    });
    move.current = own;
    return () => {
      answered();
      own.stop();
    };
  }, []);
  useLayoutEffect(() => {
    answered();
    move.current!.go(open, origin);
  }, [open, origin]);
  // Another item takes the place of this one: the content cuts over.
  useLayoutEffect(() => {
    view.current!.scrollTop = 0;
    // The control with the focus can leave with the old content.
    if (!dialog.current!.contains(document.activeElement))
      move.current!.focus();
  }, [id ?? (typeof title === "string" ? title : origin)]);

  // A press that starts in the sheet and ends beside it selects text.
  const pressed = useRef(false);
  const beside = (event: MouseEvent) => {
    if (event.target !== dialog.current) return false;
    const { left, right, top, bottom } = dialog.current.getBoundingClientRect();
    const { clientX: x, clientY: y } = event;
    return x < left || x > right || y < top || y > bottom;
  };
  /** Takes the clicks that belong to a move, before the content gets them. */
  const takeClick = (event: MouseEvent) => {
    const { pulled, moves } = move.current!;
    const inView = view.current!.contains(event.target as Node);
    if (!pulled && open && !(moves && inView)) return;
    event.preventDefault();
    event.stopPropagation();
    if (!open && move.current!.onRow(event.clientX, event.clientY))
      move.current!.reopen();
  };
  const click = (event: MouseEvent) => {
    // The second half of a double click on the row does nothing.
    if (beside(event) && pressed.current && event.detail < 2) close();
  };

  const key = (event: KeyboardEvent) => {
    // The page behind has keys of its own.
    event.stopPropagation();
    const target = event.target as Element;
    const plain = !(
      event.altKey ||
      event.ctrlKey ||
      event.metaKey ||
      event.shiftKey
    );
    if (event.defaultPrevented) return;
    if (event.key === "Escape") {
      event.preventDefault();
      close();
    } else if (event.key === "Enter" || event.key === " ") {
      // A held key does not close what it opened.
      if (!open || (event.repeat && target.matches(".sheet-back")))
        event.preventDefault();
      if (!open && !event.repeat) move.current!.reopen();
    } else if (event.key === "Tab") {
      const stops = [
        ...dialog.current!.querySelectorAll<HTMLElement>(STOPS),
      ].filter((stop) => stop.checkVisibility() && !stop.closest("[inert]"));
      const at = stops.indexOf(document.activeElement as HTMLElement);
      if (at >= 0 && stops[at + (event.shiftKey ? -1 : 1)]) return;
      event.preventDefault();
      stops.at(event.shiftKey ? -1 : 0)?.focus();
    } else if (plain && !target.closest(FIELD)) {
      const turn = { ArrowLeft: onPrevious, ArrowRight: onNext }[event.key];
      const part = SCROLL[event.key];
      // A wide table under the focus scrolls to its side by itself.
      const wide =
        target.matches("[tabindex]") && target.scrollWidth > target.clientWidth;
      if (turn && !wide) {
        event.preventDefault();
        if (open) turn();
      } else if (part) {
        event.preventDefault();
        const { scrollHeight, clientHeight } = view.current!;
        const way = part * clientHeight;
        view.current!.scrollBy({
          top: Math.max(-scrollHeight, Math.min(scrollHeight, way)),
          behavior: "instant",
        });
      }
    }
  };

  const turn = (words: string, kind: string, keys: string, go?: () => void) => (
    <button
      type="button"
      className={`btn ${kind}`}
      aria-label={words}
      aria-keyshortcuts={keys}
      // A disabled button would lose the focus at the end of the list.
      aria-disabled={go ? undefined : true}
      onClick={go}
    />
  );
  return (
    <dialog
      {...rootProps("sheet", {
        ...root,
        ...(label ? { "aria-label": label } : { "aria-labelledby": name }),
      })}
      ref={dialog}
      onPointerDown={(event) => {
        pressed.current = beside(event);
      }}
      onClickCapture={takeClick}
      onClick={click}
      onKeyDown={key}
      // The Back gesture of a phone.
      onCancel={(event) => {
        if (event.target !== dialog.current) return;
        event.preventDefault();
        close();
      }}
      // The browser or a form in the content closed the dialog.
      onClose={(event) => {
        if (event.target === dialog.current && open && !dialog.current.open)
          close();
      }}
    >
      <div
        className="sheet-bar"
        onPointerDown={(event: PointerEvent) => {
          if (event.isPrimary && !event.button)
            move.current!.grab(event.clientY);
        }}
        onPointerMove={(event: PointerEvent) => {
          const { pulled } = move.current!;
          if (!move.current!.pull(event.clientY, event.timeStamp)) return;
          if (!pulled) event.currentTarget.setPointerCapture(event.pointerId);
        }}
        onPointerUp={(event) => move.current!.drop(event.timeStamp)}
        onPointerCancel={(event) => move.current!.drop(event.timeStamp, true)}
      >
        <button type="button" className="btn sheet-back" onClick={close}>
          {back}
        </button>
        {id !== undefined && <span className="row-id">{id}</span>}
        {(onPrevious || onNext) && (
          <>
            {turn("Previous", "sheet-previous", "ArrowLeft", onPrevious)}
            {turn("Next", "sheet-next", "ArrowRight", onNext)}
          </>
        )}
        <span className="sheet-grip" aria-hidden="true" />
      </div>
      <div className="sheet-view" ref={view}>
        <div className="sheet-head">
          {state && <State state={state} />}
          <h2 className="sheet-title" id={name}>
            {title}
          </h2>
          <p className="row-facts">{facts}</p>
        </div>
        {route && (
          <ol className="steps sheet-route" aria-label="Route">
            {route.map((stop) => (
              <li
                key={stop.name}
                data-state={stop.state}
                aria-current={stop.state === "now" ? "step" : undefined}
              >
                <h3>{stop.name}</h3>
                <span className="step-state">{STATES[stop.state]}</span>
              </li>
            ))}
          </ol>
        )}
        <div className="sheet-body">{children}</div>
      </div>
      <div className="sheet-frame" aria-hidden="true" />
    </dialog>
  );
}
