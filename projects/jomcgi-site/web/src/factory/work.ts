import {
  states,
  type State,
} from "../../../../factory-storyboard/schema/types";
import { natural, paths, type Entry, type Snapshot } from "./data";
import { stateWord } from "./states";

/* The work browser's question, held in the address: which state, which
 * words, which project and which order. The same question gives the same
 * list on every page, so an issue page can name its place in the list the
 * reader came from. */

export const sorts = ["active", "newest", "oldest"] as const;
export type Sort = (typeof sorts)[number];
export const sortNames: Record<Sort, string> = {
  active: "Latest activity",
  newest: "Newest issue",
  oldest: "Oldest issue",
};
export type Query = {
  state?: State;
  /** True for the issues whose records did not load. */
  unread?: boolean;
  words: string;
  project?: string;
  sort: Sort;
};

const stateSlug = (state: State) => state.toLowerCase().replaceAll(" ", "-");
const stateOf = (slug: string | null) =>
  states.find((state) => stateSlug(state) === slug);

export function readQuery(search: string): Query {
  const params = new URLSearchParams(search);
  const sort = params.get("sort") as Sort | null;
  const query: Query = {
    words: (params.get("q") ?? "").slice(0, 200),
    sort: sort && sorts.includes(sort) ? sort : "active",
  };
  const state = stateOf(params.get("state"));
  if (state) query.state = state;
  else if (params.get("state") === "unread") query.unread = true;
  const project = params.get("project");
  if (project) query.project = project;
  return query;
}

/** The address of a question. The default order and an empty part stay out
 * of it, so one question has one address. */
export function workHref(query: Partial<Query> = {}): string {
  const params = new URLSearchParams();
  if (query.project) params.set("project", query.project);
  if (query.state) params.set("state", stateSlug(query.state));
  else if (query.unread) params.set("state", "unread");
  if (query.words?.trim()) params.set("q", query.words.trim());
  if (query.sort && query.sort !== "active") params.set("sort", query.sort);
  const search = params.toString();
  return search ? `${paths.work}?${search}` : paths.work;
}

const time = (value: string | undefined) => {
  const parsed = value ? Date.parse(value) : NaN;
  return Number.isNaN(parsed) ? -Infinity : parsed;
};
/** Newest activity first; issues without a time keep key order, newest
 * first, after the others. */
const byActivity = (a: Entry, b: Entry) =>
  time(b.updatedAt) - time(a.updatedAt) ||
  natural.compare(b.issueKey, a.issueKey);

/** The issues that answer the question, in its order. */
export function results(snapshot: Snapshot, query: Query): Entry[] {
  const words = query.words.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const project =
    query.project && Object.hasOwn(snapshot.goals, query.project)
      ? query.project
      : undefined;
  const found = snapshot.index.filter((entry) => {
    if (project && entry.goalId !== project) return false;
    if (query.state && entry.state !== query.state) return false;
    if (query.unread && entry.state) return false;
    const text = `${entry.issueKey} ${entry.title ?? ""}`.toLowerCase();
    return words.every((word) => text.includes(word));
  });
  // The index is in key order, oldest first.
  if (query.sort === "newest") found.reverse();
  else if (query.sort === "active") found.sort(byActivity);
  return found;
}

/** How many issues each state holds, and how many could not be read. */
export function tally(entries: readonly Entry[]) {
  const counts = new Map<State, number>(states.map((state) => [state, 0]));
  let unread = 0;
  for (const { state } of entries)
    if (state) counts.set(state, counts.get(state)! + 1);
    else unread++;
  return { counts, unread, total: entries.length };
}

/** True for an issue that is neither done nor stopped. */
export const inProgress = ({ state }: Entry) =>
  state !== undefined && state !== "Shipped" && state !== "Stopped";

/** The name of a list of results, for the link back to it. */
export function queryName(query: Query): string {
  if (query.words.trim()) return "Search results";
  if (query.state) return stateWord(query.state);
  if (query.unread) return "Issues that did not load";
  return "All issues";
}

/** The question an address asks, when the address is the work browser's. */
export function queryOfAddress(address: string | undefined): Query | undefined {
  if (!address) return undefined;
  const [path, search = ""] = address.split("?") as [string, string?];
  return /^\/factory\/work\/?$/.test(path) ? readQuery(search) : undefined;
}
