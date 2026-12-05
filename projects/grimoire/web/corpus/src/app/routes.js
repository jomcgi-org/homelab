// The view paths of the plan's "Page ownership" table, relative to this
// host's root. Route ids keep the hub's SvelteKit ids, which the copied
// layout reads to pick the active section.
import { load as entities } from "../routes/public/app/grimoire/entities/load.js";
import { load as explore } from "../routes/public/app/grimoire/explore/load.js";

const ROOT = "/public/app/grimoire";
const SEGMENT = "([^/]+)";

const table = [
  ["home", "", []],
  ["library", "/library", []],
  ["chunk", "/book/[book]/c/[chunk]", ["book", "chunk"]],
  ["book", "/book/[book]", ["book"]],
  ["world", "/world", []],
  ["entities", "/entities", []],
  ["entity", "/entity/[id]", ["id"]],
  ["adventure", "/adventure/[id]", ["id"]],
  ["explore", "/explore", []],
].map(([surface, id, names]) => ({
  surface,
  id: ROOT + id,
  names,
  pattern: new RegExp(`^${id.replace(/\[[a-z]+\]/g, SEGMENT) || "/"}/?$`),
}));

function decode(value) {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

/** The route for a pathname: `{ surface, id, params }`. */
export function match(pathname) {
  for (const route of table) {
    const hit = route.pattern.exec(pathname);
    if (!hit) continue;
    const params = Object.fromEntries(
      route.names.map((name, index) => [name, decode(hit[index + 1])]),
    );
    return { surface: route.surface, id: route.id, params };
  }
  return { surface: "missing", id: null, params: {} };
}

/**
 * Where a redirect-only path goes, or null. The landing page is a static
 * page of the public site, so this host's root opens the Library.
 */
export function redirected(url) {
  const { surface } = match(url.pathname);
  if (surface === "home") return "/library";
  const load = { entities, explore }[surface];
  if (!load) return null;
  try {
    load({ url });
  } catch (thrown) {
    if (thrown?.location) return thrown.location;
    throw thrown;
  }
  return null;
}
