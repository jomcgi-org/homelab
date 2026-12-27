// HOME-198 and the home page use this published manifest; read it only at build time.
import { readFileSync } from "node:fs";
const moduleUrl = import.meta.url;
export const hub = new URL("hub/", moduleUrl);
export const posts = JSON.parse(
  readFileSync(
    new URL("src/lib/public/posts/posts-manifest.json", hub),
    "utf8",
  ),
);
// Retired projects stay in the blog archive and leave the home page.
export const retiredTags = [
  "agent-platform",
  "embervm",
  "knowledge-graph",
  "loom",
  "oci-model-cache",
  "sextant",
  "ships",
  "trips",
];
export function latestPosts(manifest = posts) {
  return [...manifest]
    .filter(({ tags = [] }) => !tags.some((tag) => retiredTags.includes(tag)))
    .sort((a, b) => (a.date < b.date ? 1 : a.date > b.date ? -1 : 0))
    .slice(0, 2)
    .map(({ slug, title, date, summary }) => ({ slug, title, date, summary }));
}
export const homeDefines = { __HOME_POSTS__: JSON.stringify(latestPosts()) };
