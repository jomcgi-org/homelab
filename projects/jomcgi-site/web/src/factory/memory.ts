import { useState } from "react";

/* What a history entry remembers about its page: how far the reader had
 * scrolled and which long lists were open. Back and Forward put both back,
 * so a reader returns to the row they left. */
type Memory = { y?: number; open?: string[] };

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

/** Whether a long list is open. The answer stays with the history entry. */
export function useExpanded(id: string): [boolean, (open: boolean) => void] {
  const [open, setOpen] = useState(() => recall().open?.includes(id) ?? false);
  return [
    open,
    (next) => {
      setOpen(next);
      const others = (recall().open ?? []).filter((other) => other !== id);
      remember({ open: next ? [...others, id] : others });
    },
  ];
}
