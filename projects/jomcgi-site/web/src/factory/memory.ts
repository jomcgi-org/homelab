import { useState } from "react";

/* What a history entry remembers about its page: how far the reader had
 * scrolled, which folds were open, how many rows of a list were showing,
 * the row the reader opened, and the list the reader came from. Back and
 * Forward put these back, so a reader returns to the row they left. */
export type Memory = {
  y?: number;
  open?: string[];
  /** The number of rows each long list shows. */
  more?: Record<string, number>;
  /** The row or the part of the page to mark and bring into view. */
  select?: string;
  /** The address of the list of results the reader opened this page from. */
  from?: string;
};

export function recall(): Memory {
  const state: unknown =
    typeof window === "undefined" ? null : window.history.state;
  const memory = (state as { factory?: Memory } | null)?.factory;
  return memory && typeof memory === "object" ? memory : {};
}

export function remember(patch: Memory) {
  try {
    window.history.replaceState(
      {
        ...(window.history.state as object | null),
        factory: { ...recall(), ...patch },
      },
      "",
    );
  } catch {
    /* A browser can refuse frequent history writes. The page still works. */
  }
}

/** Whether a fold is open. The answer stays with the history entry. */
export function useExpanded(
  id: string,
  initial = false,
): [boolean, (open: boolean) => void] {
  const [open, setOpen] = useState(
    () => (recall().open?.includes(id) ?? false) || initial,
  );
  return [
    open,
    (next) => {
      setOpen(next);
      const others = (recall().open ?? []).filter((other) => other !== id);
      remember({ open: next ? [...others, id] : others });
    },
  ];
}

/** How many rows of a long list show. The number stays with the history
 * entry, and is never less than the least the caller asks for. */
export function useShown(
  id: string,
  least: number,
): [number, (count: number) => void] {
  // The count belongs to one list. A page that changes its list, by a
  // filter, reads the new list's count from the history entry.
  const [shown, setShown] = useState(() => ({
    id,
    count: recall().more?.[id] ?? 0,
  }));
  const count = shown.id === id ? shown.count : (recall().more?.[id] ?? 0);
  return [
    Math.max(least, count),
    (next) => {
      setShown({ id, count: next });
      remember({ more: { ...recall().more, [id]: next } });
    },
  ];
}
