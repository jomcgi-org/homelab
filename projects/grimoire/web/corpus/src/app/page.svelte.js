// The `$app/state` and `$app/stores` page object, for a bundle with no
// SvelteKit: the copied views import those modules and vite.config.js points
// them here.
import { writable } from "svelte/store";
import { match } from "./routes.js";

export const page = $state({
  url: new URL("https://grimoire.invalid/"),
  params: {},
  route: { id: null },
  surface: "missing",
  data: {},
  error: null,
});
export const pageStore = writable(page);

export function setPage(href) {
  const url = new URL(href);
  const route = match(url.pathname);
  page.url = url;
  page.params = route.params;
  page.route = { id: route.id };
  page.surface = route.surface;
  pageStore.set(page);
}
