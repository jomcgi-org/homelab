import { hrefFor, SECTIONS } from "./sections";

export interface HomePost {
  slug: string;
  title: string;
  date: string;
  summary: string;
}
// Replaced by Vite at build time. Only these four fields from two posts ship.
declare const __HOME_POSTS__: HomePost[];
export const HOME_POSTS = __HOME_POSTS__;

function sectionNamed(name: string) {
  const section = SECTIONS.find((section) => section.name === name);
  if (!section) throw new Error(`Missing home section: ${name}`);
  return section;
}

export function sectionHref(name: string): string {
  return hrefFor(sectionNamed(name));
}

// A row has the name of its section.
const key = (section: string, small: string) => ({
  section,
  name: section,
  small,
  slop: false,
});

/** Every key the hub's keypad had, in its order, Notes excepted. Then the
 * sections that only this site has: the home page has no other link to them. */
export const ALL_KEYS = [
  {
    section: "Factory",
    name: "Software factory",
    // The title block strikes "Software" and puts "Slop" in its place.
    slop: true,
    small:
      "Agents doing platform work on this cluster, live. Tag one in Discord and it answers.",
  },
  key("CV", "Ten years, underwriting to platform engineering."),
  key("Homelab", "What runs here, and how a threat is kept small."),
  key("Grimoire", "A D&D campaign manager built on grants."),
  key("Stars", "Where the sky will be dark and clear tonight."),
  key("Hikes", "Scottish hill walks, planned by day and weather."),
  key("Trips", "A dash-mounted GoPro turned into a browseable journey."),
  key("Scotland", "An MCP connector for Scottish walks and dark skies."),
];

// Only a live section gets a row (HOME-261): the others have no page to open.
export const HOME_KEYS = ALL_KEYS.filter(
  (key) => sectionNamed(key.section).live,
);
