// `$app/navigation` for a bundle with no SvelteKit. App.svelte registers the
// function that reads the new location into the page object.
let sync = () => {};

export function onNavigate(run) {
  sync = run;
}

export function goto(url, options = {}) {
  const next = new URL(url, location.href);
  history[options.replaceState ? "replaceState" : "pushState"]({}, "", next);
  sync();
  // A reader link with a fragment positions itself (Reader.svelte).
  if (!options.noScroll && !next.hash) window.scrollTo?.(0, 0);
  return Promise.resolve();
}
export const beforeNavigate = () => {};
export const afterNavigate = () => {};
export const invalidateAll = async () => {};
