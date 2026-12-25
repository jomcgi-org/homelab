import { expect, it } from "vitest";
import type { Entry, Snapshot } from "./data";
import {
  queryName,
  queryOfAddress,
  readQuery,
  results,
  tally,
  workHref,
} from "./work";

const entries: Entry[] = [
  {
    issueKey: "HOME-1",
    goalId: "home",
    title: "Keep a place",
    state: "Shipped",
    updatedAt: "2026-11-03T00:00:00Z",
    mergedAt: "2026-11-03T00:00:00Z",
  },
  {
    issueKey: "HOME-2",
    goalId: "home",
    title: "Review the list",
    state: "In review",
    updatedAt: "2026-11-05T00:00:00Z",
  },
  { issueKey: "HOME-3", goalId: "home" },
  {
    issueKey: "HOME-10",
    goalId: "other",
    title: "Keep the export",
    state: "Shipped",
    updatedAt: "2026-11-04T00:00:00Z",
  },
  { issueKey: "HOME-11", goalId: "home", title: "No time", state: "Working" },
];
const snapshot = {
  index: entries,
  goals: { home: null, other: null },
} as unknown as Snapshot;
const keys = (query: Parameters<typeof results>[1]) =>
  results(snapshot, query).map(({ issueKey }) => issueKey);

it("reads a question from an address and writes the same address back", () => {
  const query = readQuery(
    "?project=home&state=in-merge-queue&q=a+b&sort=oldest",
  );
  expect(query).toEqual({
    project: "home",
    state: "In merge queue",
    words: "a b",
    sort: "oldest",
  });
  expect(workHref(query)).toBe(
    "/factory/work?project=home&state=in-merge-queue&q=a+b&sort=oldest",
  );
  // The default order, an unknown state and an unknown order stay out.
  expect(readQuery("?state=nope&sort=nope")).toEqual({
    words: "",
    sort: "active",
  });
  expect(workHref(readQuery(""))).toBe("/factory/work");
  expect(workHref({ words: "  ", sort: "active" })).toBe("/factory/work");
  expect(readQuery("?state=unread").unread).toBe(true);
  expect(workHref({ unread: true })).toBe("/factory/work?state=unread");
  expect(workHref({ state: "Shipped", unread: true })).toBe(
    "/factory/work?state=shipped",
  );
  expect(readQuery(`?q=${"x".repeat(300)}`).words).toHaveLength(200);
});

it("filters by state, words and project, in each order", () => {
  // Latest activity first; an issue without a time comes after, newest key
  // first.
  expect(keys({ words: "", sort: "active" })).toEqual([
    "HOME-2",
    "HOME-10",
    "HOME-1",
    "HOME-11",
    "HOME-3",
  ]);
  expect(keys({ words: "", sort: "oldest" })).toEqual([
    "HOME-1",
    "HOME-2",
    "HOME-3",
    "HOME-10",
    "HOME-11",
  ]);
  expect(keys({ words: "", sort: "newest" })).toEqual([
    "HOME-11",
    "HOME-10",
    "HOME-3",
    "HOME-2",
    "HOME-1",
  ]);
  expect(keys({ words: "", sort: "oldest", state: "Shipped" })).toEqual([
    "HOME-1",
    "HOME-10",
  ]);
  // Every word must be in the key or the title, in any case.
  expect(keys({ words: "KEEP export", sort: "oldest" })).toEqual(["HOME-10"]);
  expect(keys({ words: "home-1", sort: "oldest" })).toEqual([
    "HOME-1",
    "HOME-10",
    "HOME-11",
  ]);
  expect(keys({ words: "", sort: "oldest", project: "other" })).toEqual([
    "HOME-10",
  ]);
  // A project the snapshot does not have filters nothing.
  expect(
    keys({ words: "", sort: "oldest", project: "constructor" }),
  ).toHaveLength(5);
  expect(keys({ words: "", sort: "oldest", unread: true })).toEqual(["HOME-3"]);
  // The index keeps its order.
  expect(entries[0]!.issueKey).toBe("HOME-1");
});

it("counts each state and the issues that could not be read", () => {
  const { counts, unread, total } = tally(entries);
  expect(Object.fromEntries(counts)).toEqual({
    Working: 1,
    "In review": 1,
    "In merge queue": 0,
    Shipped: 2,
    Stopped: 0,
  });
  expect(unread).toBe(1);
  expect(total).toBe(5);
});

it("names a list of results and knows the work browser's address", () => {
  expect(queryName(readQuery(""))).toBe("All issues");
  expect(queryName(readQuery("?state=shipped"))).toBe("Shipped");
  // The address has the name of the story, and the reader sees the kit's.
  expect(queryName(readQuery("?state=working"))).toBe("Running");
  expect(queryName(readQuery("?state=in-merge-queue"))).toBe("Merging");
  expect(queryName(readQuery("?state=shipped&q=x"))).toBe("Search results");
  expect(queryName(readQuery("?state=unread"))).toBe(
    "Issues that did not load",
  );
  expect(queryOfAddress("/factory/work?state=stopped")?.state).toBe("Stopped");
  expect(queryOfAddress("/factory/work/")).toEqual({
    words: "",
    sort: "active",
  });
  expect(queryOfAddress("/factory/issues/HOME-1")).toBeUndefined();
  expect(queryOfAddress(undefined)).toBeUndefined();
});
