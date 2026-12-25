// Invented data for /stars in the house page check (HOME-2653): a forecast in
// the site's own snapshot format, and a base map with no roads or names.
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { snapshot } from "../data/snapshot.mjs";

export const STARS_NOW = "2026-11-17T20:00:00Z";
const hour = (offset) =>
  new Date(Date.parse(STARS_NOW) + offset * 3_600_000).toISOString();

// More sites than the 30 of one page of the list.
const sites = Array.from({ length: 40 }, (_, i) => ({
  id: `site-${i + 1}`,
  name: `Site ${i + 1}`,
  lat: 55.5 + (i % 10) * 0.05,
  lon: -4 + Math.floor(i / 10) * 0.05,
  clear_dark_hours: 2 + (i % 5),
  best_hours: Array.from({ length: 2 + (i % 5) }, (_, n) => ({
    time: hour(n % 2 ? 26 + n : 2 + n),
    cloud_area_fraction: 4,
    dark: true,
  })),
}));

/** Writes /data/stars and the summary of stars.html into a copy of the site. */
export async function addStars(dist) {
  const objects = new Map();
  const add = (stem, value) => {
    const body = Buffer.from(JSON.stringify(value));
    const digest = createHash("sha256").update(body).digest("hex");
    const key = `stars/${stem}-${digest}.json`;
    objects.set(`stars-forecast/${key}`, body);
    return key;
  };
  const months = Array.from({ length: 12 }, (_, month) => month + 1);
  const files = {
    sites: add("sites", { fetched_at: hour(-2), sites }),
    historyMap: add("history-map", {
      sites: sites.map((site) => ({ ...site, clear: months, dark: months })),
    }),
    map: add("map", { sites }),
  };
  objects.set("stars-forecast/latest.json", JSON.stringify({ files }));
  const { sections } = JSON.parse(
    readFileSync(new URL("../data/sources.json", import.meta.url), "utf8"),
  );
  await snapshot(
    { sections: { stars: sections.stars } },
    async (_bucket, key) => ({
      body: objects.get(key),
      lastModified: new Date(STARS_NOW).toUTCString(),
    }),
    join(dist, "data"),
    new Date(STARS_NOW),
  );
}

const TILES = "https://tiles.openfreemap.org";
const STYLE = JSON.stringify({
  version: 8,
  sources: {
    base: {
      type: "vector",
      tiles: [`${TILES}/{z}/{x}/{y}.pbf`],
      attribution:
        '<a href="https://openfreemap.org">OpenFreeMap</a> <a href="https://www.openstreetmap.org/copyright">© OpenStreetMap</a>',
    },
  },
  layers: [
    { id: "places", type: "circle", source: "base", "source-layer": "places" },
  ],
});
// A vector tile with the layer "places" and one point in it.
const TILE = Buffer.from("1a130a06706c616365731207180122030900007802", "hex");

/** Answers the host of the base map. */
export function baseMap(url) {
  if (!url.startsWith(`${TILES}/`)) return null;
  const answer = (type, body) => ({
    status: 200,
    headers: { "content-type": type, "access-control-allow-origin": "*" },
    body,
  });
  const path = url.slice(TILES.length);
  // The light page uses "liberty" and the dark page uses "dark".
  if (path === "/styles/liberty" || path === "/styles/dark")
    return answer("application/json", STYLE);
  if (path.endsWith(".pbf"))
    return answer("application/vnd.mapbox-vector-tile", TILE);
  return null;
}
