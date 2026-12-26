import type { KeyboardEvent, MouseEvent, ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";
import { State } from "./State.tsx";
import type { StateKey } from "./states.ts";

/** A list of work. Its children are `Row`. */
export function Rows({
  label,
  children,
  ...root
}: { label: string; children?: ReactNode } & RootProps) {
  return (
    <ul {...rootProps("rows", { ...root, "aria-label": label })}>{children}</ul>
  );
}

interface Item extends Omit<RootProps, "id"> {
  state: StateKey;
  /** The key of the item, such as HOME-12. */
  id: string;
  title: ReactNode;
  facts?: ReactNode;
}

export type RowProps = Item &
  (
    | {
        /** The address of the item. A new tab opens it. */
        href: string;
        /** Opens the item over the list. It gets the element of the row, which
         * is the `origin` of a `Sheet`. Without it the row is a plain link. */
        onOpen?: (row: HTMLElement) => void;
      }
    | { href?: undefined; onOpen?: undefined }
  );

/** One item of the list: a link, or a line when it has no address. */
export function Row({
  href,
  state,
  id,
  title,
  facts,
  onOpen,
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
      <State state={state} />
      <span className="row-id">{id}</span>
      <span className="row-title">{title}</span>
      <span className="row-facts">{facts}</span>
    </>
  );
  if (href === undefined)
    return (
      <li {...rootProps("row", root)}>
        <div className="row-line">{parts}</div>
      </li>
    );
  return (
    <li {...rootProps("row", root)}>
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
        <span className="chev" aria-hidden="true" />
      </a>
    </li>
  );
}
