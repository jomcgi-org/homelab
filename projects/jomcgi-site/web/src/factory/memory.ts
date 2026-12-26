import { createContext, useContext, useState } from "react";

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
  /** The keys of the list on the page under the sheet, when that page is not
   * the work browser. */
  list?: string[];
  /** The entry shows an issue in a sheet: the page under it, with its own
   * memory, and how many entries of the sheet lie on that page. */
  over?: { url: string; memory: Memory };
  depth?: number;
  /** The issue in a sheet that the reader left for this page, and how many
   * steps back it is. */
  opener?: { path: string; steps: number };
  /** The link that the reader followed out of the sheet. */
  left?: string;
};

/* An entry with a sheet holds two memories. Each part of a page asks for the
 * memory of its own frame: the page, or the sheet over it. */
function read(): Memory {
  const state: unknown =
    typeof window === "undefined" ? null : window.history.state;
  const memory = (state as { factory?: Memory } | null)?.factory;
  return memory && typeof memory === "object" ? memory : {};
}
function write(memory: Memory) {
  try {
    window.history.replaceState(
      { ...(window.history.state as object | null), factory: memory },
      "",
    );
  } catch {
    /* A browser can refuse frequent history writes. The page still works. */
  }
}

/** The address of the page, which is not that of the window when a sheet is
 * over it. */
export const pageAddress = () => {
  const { pathname, search, hash } = window.location;
  return read().over?.url ?? pathname + search + hash;
};

/** The memory of the page. */
export function recall(): Memory {
  const memory = read();
  return memory.over ? memory.over.memory : memory;
}
export function remember(patch: Memory) {
  const memory = read();
  const { over } = memory;
  write(
    over
      ? {
          ...memory,
          over: { ...over, memory: { ...over.memory, ...patch } },
        }
      : { ...memory, ...patch },
  );
}

/** The memory of the sheet, which is that of its entry. */
export const sheetMemory = {
  recall: read,
  remember: (patch: Memory) => write({ ...read(), ...patch }),
};
/** An entry of a sheet that opens as a page keeps only what a page needs. */
export function forgetSheet() {
  const { over, depth, list, left, y, ...memory } = read();
  if (over) write(memory);
}

/** The frame around a part of a page: its memory, and the names of its
 * elements. An issue can be on the page and in the sheet at the same time, so
 * the sheet has names of its own. */
const pageFrame = {
  recall,
  remember,
  sheet: false,
  idOf: (name: string) => name,
};
export const sheetFrame: typeof pageFrame = {
  ...sheetMemory,
  sheet: true,
  idOf: (name) => `sheet-${name}`,
};
const Frame = createContext(pageFrame);
export const FrameProvider = Frame.Provider;
export const useFrame = () => useContext(Frame);

/** Whether a fold is open. The answer stays with the history entry. */
export function useExpanded(
  id: string,
  initial = false,
): [boolean, (open: boolean) => void] {
  const { recall, remember } = useFrame();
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
  const { recall, remember } = useFrame();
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
