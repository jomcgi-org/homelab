/** The room for the case summary, which stays at the top of a tall screen. */
const TOP = 88;

/** Reports whether the pane of this control is off the screen of a phone. */
const isHidden = (element: HTMLElement) => {
  const pane = element.closest<HTMLElement>("section");
  return pane !== null && getComputedStyle(pane).display === "none";
};

/** Scrolls to the start of a pane, unless the reader sees it already. */
function reveal(element: HTMLElement) {
  const { top } = element.getBoundingClientRect();
  if (top < TOP || top > window.innerHeight / 2)
    element.scrollIntoView({ block: "start" });
}

/**
 * Moves the focus to the first of these controls that is on the screen. A title
 * brings its whole pane into view, and a field only itself.
 */
export function focusOn(...ids: string[]) {
  for (const id of ids) {
    const target = document.getElementById(id);
    if (!target || isHidden(target)) continue;
    if (/^H\d$/.test(target.tagName)) {
      target.focus({ preventScroll: true });
      const warning =
        id === "volumes" ? document.querySelector<HTMLElement>(".limit") : null;
      reveal(warning ?? target.closest("section") ?? target);
    } else target.focus();
    return;
  }
}

/** Starts in the form of a dose, with the warning above it in view. */
export function focusOnForm() {
  focusOn("drug");
  const field = document.getElementById("drug");
  const start =
    document.querySelector(".limit") ?? field?.closest("section") ?? null;
  if (!start || start.getBoundingClientRect().top >= TOP) return;
  start.scrollIntoView({ block: "start" });
  // A short screen has no room for both, and the field comes first.
  field?.scrollIntoView({ block: "nearest" });
}

/** Reports whether a change of the pane took the focused control away. */
export const isFocusLost = () =>
  !(document.activeElement instanceof HTMLElement) ||
  document.activeElement === document.body ||
  isHidden(document.activeElement);
