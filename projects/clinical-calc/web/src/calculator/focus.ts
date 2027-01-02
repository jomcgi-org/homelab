/** Reports whether the layout of this width hides the control or its section. */
const isHidden = (element: HTMLElement) => {
  const pane = element.closest<HTMLElement>("section");
  return [element, pane].some(
    (item) => item !== null && getComputedStyle(item).display === "none",
  );
};

/** Scrolls to the start of a part, unless the reader sees it already. */
function reveal(element: HTMLElement) {
  const { top } = element.getBoundingClientRect();
  if (top < 0 || top > window.innerHeight / 2)
    element.scrollIntoView({ block: "start" });
}

/**
 * Moves the focus to the first of these controls that is on the screen. A title
 * brings its whole part into view, and a field only itself.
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
  if (!start || start.getBoundingClientRect().top >= 0) return;
  start.scrollIntoView({ block: "start" });
  // A short screen has no room for both, and the field comes first.
  field?.scrollIntoView({ block: "nearest" });
}
