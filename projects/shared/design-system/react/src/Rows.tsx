import {
  Children,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
} from "react";
import { type RootProps, rootProps } from "./root.ts";
import { State } from "./State.tsx";
import type { StateKey } from "./states.ts";

/** A list of things, such as work, projects or posts. Its children are `Row`. */
export function Rows({
  label,
  children,
  ...root
}: { label: string; children?: ReactNode } & RootProps) {
  return (
    <ul {...rootProps("rows", { ...root, "aria-label": label })}>{children}</ul>
  );
}

/** The number of a row in a ranked list, with its bar from zero. */
export interface RowBar {
  value: number;
  /** The largest number of the list. */
  max: number;
  /** The number as a reader sees it, such as "1,234". */
  text: string;
  /** The claim is about this row. Each other row of the list is then context. */
  focal?: boolean;
}

type Item = Omit<RootProps, "id"> & {
  /** The key of the item, such as HOME-12. */
  id?: string;
  title: ReactNode;
  facts?: ReactNode;
  bar?: RowBar;
} & (
    | { state?: StateKey; tag?: undefined }
    | {
        /** A short mark or word of the page in the place of the state, such as a
         * stage or a date. */
        tag: ReactNode;
        state?: undefined;
      }
  );

export type RowProps = Item &
  (
    | {
        /** The address of the item. A new tab opens it. */
        href: string;
        /** Opens the item over the list. It gets the element of the row, which
         * is the `origin` of a `Sheet`. Without it the row is a plain link. */
        onOpen?: (row: HTMLElement) => void;
        children?: undefined;
        open?: undefined;
      }
    | {
        /** What a press shows under the row, in its place. */
        children: ReactNode;
        /** The row is open at the start. */
        open?: boolean;
        href?: undefined;
        onOpen?: undefined;
      }
    | {
        href?: undefined;
        onOpen?: undefined;
        children?: undefined;
        open?: undefined;
      }
  );

/** The text of the number is for each reader, and the bar only shows it. */
const Bar = ({ value, max, text }: RowBar) => (
  <span className="row-number">
    <svg className="row-bar" aria-hidden="true">
      {value >= 0 && value <= max && max > 0 && (
        <rect className="bar" width={`${(value / max) * 100}%`} height="100%" />
      )}
    </svg>
    {text}
  </span>
);

/** One item of the list: a link, a fold when it has a body, or a line when it
 * has neither. */
export function Row({
  href,
  state,
  tag,
  id,
  title,
  facts,
  bar,
  onOpen,
  open: unfolded,
  children,
  ...root
}: RowProps) {
  const open = (event: MouseEvent | KeyboardEvent) => {
    // With a modifier key the browser opens a new tab or a new window.
    const { metaKey, ctrlKey, shiftKey, altKey } = event;
    if (!onOpen || event.defaultPrevented) return;
    if (metaKey || ctrlKey || shiftKey || altKey) return;
    event.preventDefault();
    onOpen(event.currentTarget.parentElement!);
  };
  const parts = (
    <>
      {state && <State state={state} />}
      {tag !== undefined && <span className="row-tag">{tag}</span>}
      {id !== undefined && <span className="row-id">{id}</span>}
      <span className="row-title">{title}</span>
      <span className="row-facts">{facts}</span>
      {bar && <Bar {...bar} />}
    </>
  );
  const item = {
    ...rootProps("row", root),
    "data-focal": bar?.focal ? "" : undefined,
  };
  // The mark points down when the row opens in its place, and the CSS turns it
  // to the right in a link.
  const mark = <span className="chev" aria-hidden="true" />;
  if (href === undefined) {
    // A body that is not there, such as `text && <p />`, makes no fold.
    const isFold = Children.toArray(children).length > 0;
    return (
      <li {...item}>
        {isFold ? (
          // A reader can open a fold before the script comes, and it stays open.
          <details open={unfolded} suppressHydrationWarning>
            <summary>
              {parts}
              {mark}
            </summary>
            <div className="row-body">{children}</div>
          </details>
        ) : (
          <div className="row-line">{parts}</div>
        )}
      </li>
    );
  }
  return (
    <li {...item}>
      <a
        href={href}
        aria-haspopup={onOpen && "dialog"}
        // Enter is a click on a link, and Space is not.
        onClick={open}
        onKeyDown={(event) => {
          if (event.key === " " && !event.repeat) open(event);
        }}
      >
        {parts}
        {mark}
      </a>
    </li>
  );
}
