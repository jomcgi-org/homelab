import type { ReactNode } from "react";
import {
  axisLabel,
  everyWeek,
  formatDate,
  formatDay,
  formatShort,
  lateAfter,
  weekOpen,
  type Entry,
  type Snapshot,
  type Tally,
} from "./data";
import { eventNotes, missedWork, transitionMark } from "./pace-events";
import { stateInText } from "./states";
import { tally } from "./work";

/* The sentences of the overview and of a project page. Code makes each one from
 * the data, so none can go out of date. */

const day = 86_400_000;
export const plural = (count: number, noun: string) =>
  `${formatShort(count)} ${noun}${count === 1 ? "" : "s"}`;

/** To which day the data goes. */
export interface Age {
  /** The time of the first and the newest event. */
  start?: string;
  end?: string;
  /** The newest event is older than `lateAfter`, so nothing here is "now". */
  isLate: boolean;
  /** The clock of the page. */
  now: string;
}

/** The age of the data. A publisher that stops leaves an old snapshot, so the
 * clock of the reader counts too. */
export function ageOf(
  { index, manifest }: Pick<Snapshot, "index" | "manifest">,
  clock = Date.now(),
): Age {
  const times = index
    .flatMap(({ openedAt, mergedAt, updatedAt }) => [
      openedAt,
      mergedAt,
      updatedAt,
    ])
    .filter((at) => at !== undefined)
    .sort((a, b) => Date.parse(a) - Date.parse(b));
  const now = Math.max(Date.parse(manifest.generatedAt), clock);
  const end = times.at(-1);
  return {
    ...(end && { start: times[0], end }),
    isLate: !end || now - Date.parse(end) > lateAfter,
    now: new Date(now).toISOString(),
  };
}
/** "14 Nov to 12 Dec 2026": the days of the data. */
export function period({ start, end }: Age): string | undefined {
  if (!start || !end) return undefined;
  const [from, to] = [formatDay(start), formatDay(end)];
  if (from === to) return to;
  return `${from.slice(-4) === to.slice(-4) ? formatDate(start) : from} to ${to}`;
}
/** " on 12 Dec 2026" for data that ended, and nothing for current data. */
const onLastDay = ({ isLate, end }: Age) =>
  isLate && end ? ` on ${formatDay(end)}` : "";

export interface Counts {
  shipped: number;
  stopped: number;
  /** Neither shipped nor stopped. */
  open: number;
  /** The issues with a known state. */
  total: number;
  unread: number;
}
export function countsOf(entries: readonly Entry[]): Counts {
  const { counts, unread, total } = tally(entries);
  const [shipped, stopped] = [counts.get("Shipped")!, counts.get("Stopped")!];
  const known = total - unread;
  return {
    ...{ shipped, stopped, unread, total: known },
    open: known - shipped - stopped,
  };
}

/** The shares of a whole, in percent. They add up to 100, a share that is not
 * zero never reads 0%, and one with a rest never reads 100%. */
export function shares(parts: readonly number[]): string[] {
  const all = parts.reduce((sum, part) => sum + part, 0);
  const exact = parts.map((part) => (all ? (100 * part) / all : 0));
  const whole = exact.map(Math.floor);
  const left = Math.round(100 - whole.reduce((sum, part) => sum + part, 0));
  // The largest rests take what the rounding left.
  const order = exact
    .map((part, i) => ({ i, rest: part % 1 }))
    .sort((a, b) => b.rest - a.rest);
  for (const { i } of order.slice(0, all ? left : 0)) whole[i]!++;
  return whole.map((percent, i) => {
    if (parts[i] && !percent) return "under 1%";
    if (parts[i]! < all && percent === 100) return "over 99%";
    return `${percent}%`;
  });
}
/** A finding: the part that leads, and the words after it. */
export interface Finding {
  lead: string;
  rest: string;
}
/** What became of the issues: "74%" and " shipped, 19% stopped and 7% are in
 * work". */
export function outcome(counts: Counts, age: Age): Finding {
  const { shipped, stopped, open } = counts;
  const [lead = "", ...others] = shares([shipped, stopped, open]);
  const parts = [];
  if (stopped) parts.push(`${others[0]} stopped`);
  if (open)
    parts.push(
      `${others[1]} ${age.isLate ? "were" : "are"} in work${onLastDay(age)}`,
    );
  const rest = parts.length ? `, ${parts.join(" and ")}` : "";
  return { lead, rest: ` shipped${rest}` };
}

/** What became of the issues that did not ship, as a sentence. */
export function remainder(counts: Counts, age: Age): string {
  const rest = outcome(counts, age).rest.replace(/^ shipped(, )?/, "");
  return rest ? `${rest}.` : "Every issue shipped.";
}

/** What the two counts of this page mean, once. */
export function meaning(entries: readonly Entry[]): string {
  const shipped = countsOf(entries).shipped;
  const merged = entries.filter((entry) => entry.mergedAt).length;
  const word = stateInText("Shipped");
  const counts =
    shipped === merged
      ? `Here both counts are ${formatShort(shipped)}.`
      : `The counts differ: ${formatShort(shipped)} ${word}, ${formatShort(merged)} merged.`;
  return `An issue is ${word} when its work is done, and merged when a pull request that closes it has merged. ${counts}`;
}

/** The issues that are not at an end, the newest activity first. */
export const isOpen = ({ state }: Entry) =>
  state !== undefined && state !== "Shipped" && state !== "Stopped";
/** The head of the list of open issues. */
export const inWork = (age: Age) =>
  age.isLate ? `In work${onLastDay(age)}` : "In work now";

/** The end of the day of a time. */
const endOfDay = (at: string) =>
  new Date(Date.parse(`${at.slice(0, 10)}T00:00:00Z`) + day).toISOString();

export interface Pace {
  points: ReturnType<typeof everyWeek>;
  annotation?: ReturnType<typeof transitionMark>;
  /** The place of the week that the claim is about, when it has ended. */
  focal?: number;
  /** The place of a week that is not complete. */
  open?: number;
  claim: Finding;
  comment?: string;
  /** The merges of the week that has not ended. */
  fact?: string;
  source: string;
}
/** The merges of each week. The newest complete week leads. */
export function paceOf(series: readonly Tally[], age: Age): Pace | undefined {
  // Data that ended in the middle of a week does not have that week in full.
  const until = age.isLate && age.end ? endOfDay(age.end) : age.now;
  const points = everyWeek(series);
  const last = points.length - 1;
  const newest = points.findLastIndex(
    ({ label, value }) => value !== null && !weekOpen(label, until),
  );
  const lead = points[newest < 0 ? last : newest];
  if (!lead || lead.value === null) return undefined;
  const end = age.isLate && age.end ? formatDay(age.end) : undefined;
  const claim = {
    lead: plural(lead.value, "issue"),
    rest: ` merged in the week of ${axisLabel(lead.label)}`,
  };
  const source = "Merged issues by week, from Monday";
  const tail = points[last]!;
  const isOpen = weekOpen(tail.label, until);
  const through = age.end ?? age.now;
  const pace: Pace = {
    points,
    claim,
    source,
    annotation: transitionMark(points, through),
  };
  if (isOpen) {
    pace.open = last;
    pace.source += end
      ? ` · hollow: the week of ${axisLabel(tail.label)}, with data to ${formatDate(age.end!)}`
      : " · hollow: a week that has not ended";
  }
  pace.source = [pace.source, ...eventNotes(series, through)].join(" · ");
  const missed = missedWork(points, newest < 0 ? last : newest, through);
  if (newest < 0) {
    claim.rest += end ? `, to ${end}` : " so far";
    if (missed) pace.comment = missed;
    return pace;
  }

  pace.focal = newest;
  if (isOpen && !end)
    pace.fact = `${formatShort(tail.value ?? 0)} so far this week`;
  const others = points.filter((_, i) => i !== newest);
  const before = points[newest - 1]?.value;
  const ends = end ? ` The data ends on ${end}.` : "";
  if (missed) pace.comment = missed + ends;
  else if (
    others.length > 1 &&
    others.every(({ value }) => (value ?? 0) < lead.value!)
  )
    pace.comment = `The most of any week ${end ? `to ${end}` : "so far"}.`;
  else if (typeof before === "number")
    pace.comment = `The week before had ${formatShort(before)}.${ends}`;
  return pace;
}

/** The scope of a project: how much of it has merged. */
export function scopeOf(
  points: readonly { date: string; shipped: number; total: number }[],
  age: Age,
): Finding | undefined {
  const [first, last] = [points[0], points.at(-1)];
  if (!first || !last) return undefined;
  const lead = `${formatShort(last.shipped)} of ${formatShort(last.total)}`;
  const rest = age.isLate
    ? ` issues merged from ${period({ ...age, start: first.date, end: last.date })}`
    : ` issues have merged since ${formatDay(first.date)}`;
  return { lead, rest };
}

/** The fact beside a row: its merge, or its newest event. */
export function lastFact({ state, mergedAt, updatedAt }: Entry): ReactNode {
  if (state === "Shipped" && mergedAt) return `merged ${formatDate(mergedAt)}`;
  return updatedAt && `last activity ${formatDate(updatedAt)}`;
}
/** The facts of a square: "opened 14 Nov" and "merged 15 Nov". */
export function squareFacts(entry: Entry): string[] {
  const { openedAt, mergedAt, updatedAt } = entry;
  const facts = [];
  if (openedAt) facts.push(`opened ${formatDate(openedAt)}`);
  if (mergedAt) facts.push(`merged ${formatDate(mergedAt)}`);
  else if (updatedAt && updatedAt !== openedAt)
    facts.push(`last activity ${formatDate(updatedAt)}`);
  return facts;
}
