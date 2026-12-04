import type {
  Documents,
  Goal,
  Issue,
  IssueEntry,
  Manifest,
  ObjectPath,
  Session,
  Stat,
  State,
  Story,
} from "../../../../factory-storyboard/schema/types";
import { validate } from "../../../../factory-storyboard/schema/validate";

/** What a page knows of an issue without its record. An issue whose record
 * could not be read keeps its key and project, without a title or a state. */
export type Entry = Omit<IssueEntry, "title" | "state"> & {
  title?: string;
  state?: State;
};
export interface Snapshot {
  manifest: Manifest;
  story: Story | null;
  goals: Record<string, Goal | null>;
  /** One entry for each published issue, in key order. */
  index: Entry[];
  /** The issue records this page has read. A null record failed to load. */
  issues: Record<string, Issue | null>;
  sessions: Record<string, Session | null>;
}
/** A project's name for readers. The tracker's board keys are short codes;
 * the page names the work they hold (Joe, 2026-12-01, HOME-965). */
const projectNames: Record<string, string> = {
  home: "Homelab",
  intsec: "Security",
};
export const projectName = (id: string, title?: string) =>
  projectNames[id.toLowerCase()] ?? title ?? id;

export const paths = {
  work: "/factory/work",
  metrics: "/factory/metrics",
  goal: (id: string) => `/factory/goals/${encodeURIComponent(id)}`,
  issue: (key: string) => `/factory/issues/${encodeURIComponent(key)}`,
  session: (id: string) => `/factory/sessions/${encodeURIComponent(id)}`,
  pr: (number: number) =>
    `https://github.com/jomcgi-org/homelab/pull/${number}`,
};

export function fillStats(text: string, stats: Record<string, Stat>): string {
  return text.replace(/\{\{stat:([a-z][a-zA-Z0-9_]*)\}\}/g, (_, key: string) =>
    Object.hasOwn(stats, key) ? formatNumber(stats[key]!.value) : "–",
  );
}
export const formatNumber = (value: number) =>
  new Intl.NumberFormat("en-GB", { maximumFractionDigits: 2 }).format(value);

export async function sha256(bytes: ArrayBuffer): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
}

export const natural = new Intl.Collator("en", { numeric: true });
export const lookup = <T>(
  records: Record<string, T>,
  id: string,
): T | undefined => (Object.hasOwn(records, id) ? records[id] : undefined);

/** The index entry of an issue, from its own record. */
export function entryOf(issue: Issue): IssueEntry {
  const entry: IssueEntry = {
    issueKey: issue.key,
    goalId: issue.goalId,
    title: issue.title,
    state: issue.state,
  };
  for (const event of issue.timeline) {
    if (event.kind === "opened") entry.openedAt ??= event.at;
    if (event.kind === "merged") entry.mergedAt = event.at;
    if (!entry.updatedAt || Date.parse(event.at) > Date.parse(entry.updatedAt))
      entry.updatedAt = event.at;
  }
  return entry;
}

/** How many object reads run at once. The host answers a burst of several
 * hundred requests with 429. Sixteen and thirty-two at a time passed with
 * none (measured 2026-12-02, about 500 objects in under 3 s). */
export const concurrency = 16;
/** The waits before a second and a third try of a read that failed for a
 * reason that can pass: a busy host, a server error or a dropped connection.
 * A test sets this to an empty list. */
export const retry = { delays: [400, 1200] };

function createQueue(limit: number) {
  let active = 0;
  const waiting: (() => void)[] = [];
  return async <T>(task: () => Promise<T>): Promise<T> => {
    // A finished read hands its place to the next in line, so a new
    // caller cannot take it first.
    if (active >= limit)
      await new Promise<void>((resolve) => waiting.push(resolve));
    else active++;
    try {
      return await task();
    } finally {
      const next = waiting.shift();
      if (next) next();
      else active--;
    }
  };
}
const pause = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve, reject) => {
    const timer = setTimeout(done, ms);
    function done() {
      signal.removeEventListener("abort", stop);
      resolve();
    }
    function stop() {
      clearTimeout(timer);
      reject(signal.reason as Error);
    }
    signal.addEventListener("abort", stop, { once: true });
  });
class Unavailable extends Error {}

// Only successful, validated immutable objects are cached. Failed reads retry
// at the next manifest poll, including when the manifest has not changed.
export function createLoader() {
  const cache = new Map<ObjectPath, unknown>();
  const queue = createQueue(concurrency);
  async function read(url: string, signal: AbortSignal, immutable = false) {
    for (let attempt = 0; ; attempt++) {
      let wait = retry.delays[attempt];
      try {
        const response = await fetch(url, {
          signal: AbortSignal.any([signal, AbortSignal.timeout(15_000)]),
          cache: immutable ? "force-cache" : "no-store",
          credentials: "omit",
        });
        if (response.ok) return response;
        // A missing object stays missing. A busy or failing host can pass.
        if (
          wait === undefined ||
          !(response.status === 429 || response.status >= 500)
        )
          throw new Unavailable("Snapshot not available");
        const after = Number(response.headers?.get("retry-after"));
        if (after > 0) wait = Math.min(after * 1000, 5000);
      } catch (error) {
        if (
          signal.aborted ||
          wait === undefined ||
          error instanceof Unavailable
        )
          throw error;
      }
      await pause(wait, signal);
    }
  }
  async function object<K extends Exclude<keyof Documents, "manifest">>(
    kind: K,
    path: ObjectPath,
    signal: AbortSignal,
    id?: string,
  ): Promise<Documents[K] | null> {
    try {
      let value = cache.get(path);
      if (value === undefined) {
        const bytes = await queue(async () =>
          (await read(`/data/factory/${path}`, signal, true)).arrayBuffer(),
        );
        if (`objects/${await sha256(bytes)}.json` !== path) return null;
        value = JSON.parse(
          new TextDecoder("utf-8", { fatal: true }).decode(bytes),
        ) as unknown;
      }
      if (!validate(kind, value)) return null;
      if (kind !== "story") {
        const entity = value as Goal | Issue | Session;
        if ((entity.kind === "issue" ? entity.key : entity.id) !== id)
          return null;
      }
      cache.set(path, value);
      return value;
    } catch {
      return null;
    }
  }
  async function collection<K extends "goal" | "issue" | "session">(
    kind: K,
    entries: Record<string, ObjectPath>,
    signal: AbortSignal,
  ): Promise<Record<string, Documents[K] | null>> {
    return Object.fromEntries(
      await Promise.all(
        Object.entries(entries).map(
          async ([id, path]) =>
            [id, await object(kind, path, signal, id)] as const,
        ),
      ),
    );
  }
  type Shared = Pick<Snapshot, "manifest" | "story" | "goals" | "index"> & {
    /** Every issue record, when the story has no index to list them. */
    all: Record<string, Issue | null> | null;
  };
  let shared: Shared | undefined;
  async function readShared(signal: AbortSignal): Promise<Shared> {
    const manifest: unknown = await (
      await read("/data/factory/manifest.json", signal)
    ).json();
    if (!validate("manifest", manifest))
      throw new Error("Manifest not available");
    const current = new Set([
      manifest.story,
      ...Object.values(manifest.goals),
      ...Object.values(manifest.issues),
      ...Object.values(manifest.sessions),
    ]);
    for (const path of cache.keys()) if (!current.has(path)) cache.delete(path);
    const [story, goals] = await Promise.all([
      object("story", manifest.story, signal),
      collection("goal", manifest.goals, signal),
    ]);
    const keys = Object.keys(manifest.issues);
    // The story's index stands for the issue records only when it lists
    // exactly the issues the manifest publishes.
    const listed = story?.issues;
    const indexed =
      listed &&
      listed.length === keys.length &&
      new Set(listed.map(({ issueKey }) => issueKey)).size === keys.length &&
      listed.every(({ issueKey }) => Object.hasOwn(manifest.issues, issueKey));
    let all: Shared["all"] = null;
    let index: Entry[];
    if (indexed) index = [...listed];
    else {
      const records = await collection("issue", manifest.issues, signal);
      all = records;
      const summaries = new Map(
        [
          ...(story?.workInProgress ?? []),
          ...(story?.recentlyShipped ?? []),
        ].map((summary) => [summary.issueKey, summary]),
      );
      const projects = new Map<string, string>();
      for (const [id, goal] of Object.entries(goals))
        for (const key of goal?.issueKeys ?? []) projects.set(key, id);
      index = keys.map((key) => {
        const issue = records[key];
        return issue
          ? entryOf(issue)
          : (summaries.get(key) ?? {
              issueKey: key,
              goalId: projects.get(key) ?? "",
            });
      });
    }
    index.sort((a, b) => natural.compare(a.issueKey, b.issueKey));
    return { manifest, story, goals, index, all };
  }
  return async (
    signal: AbortSignal,
    route?: string,
    previous?: Snapshot | null,
  ): Promise<Snapshot> => {
    if (!previous || shared?.manifest !== previous.manifest)
      shared = await readShared(signal);
    const { manifest, story, goals, index, all } = shared;
    const issues: Record<string, Issue | null> = { ...all };
    const issue = async (key: string) => {
      if (!Object.hasOwn(manifest.issues, key)) return undefined;
      if (!Object.hasOwn(issues, key))
        issues[key] = await object("issue", manifest.issues[key]!, signal, key);
      return issues[key];
    };
    let entries = manifest.sessions;
    if (route === undefined) {
      await Promise.all(Object.keys(manifest.issues).map(issue));
    } else {
      const { kind, id } = factoryRoute(route);
      const ids = new Set<string>();
      if (kind === "sessions") ids.add(id);
      if (kind === "issues")
        for (const event of (await issue(id))?.timeline ?? [])
          if (event.kind === "session") ids.add(event.sessionId);
      entries = Object.fromEntries(
        [...ids]
          .filter((key) => Object.hasOwn(manifest.sessions, key))
          .map((key) => [key, manifest.sessions[key]!]),
      );
    }
    const sessions = await collection("session", entries, signal);
    // A transcript page names its place in its issue's history.
    if (route !== undefined && factoryRoute(route).kind === "sessions")
      for (const session of Object.values(sessions))
        if (session) await issue(session.issueKey);
    signal.throwIfAborted();
    return { manifest, story, goals, index, issues, sessions };
  };
}

export function factoryRoute(path: string) {
  const page = /^\/factory\/(work|metrics)\/?$/.exec(path);
  if (page) return { kind: page[1], id: "" };
  const match = /^\/factory\/(goals|issues|sessions)\/([^/]+)\/?$/.exec(path);
  let id = "";
  try {
    id = decodeURIComponent(match?.[2] ?? "");
  } catch {
    /* Invalid routes show the same unavailable state. */
  }
  return { kind: match?.[1], id };
}

const short = new Intl.NumberFormat("en-GB", { maximumFractionDigits: 1 });
/** Headline figures and chart labels: one decimal place at most. */
export const formatShort = (value: number) => short.format(value);

const instant = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});
export function formatInstant(value: string): string {
  const time = Date.parse(value);
  return Number.isNaN(time) ? value : `${instant.format(time)} UTC`;
}
const clock = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});
/** A time beside a date the page already states: "28 Nov, 14:28 UTC". */
export function formatClock(value: string): string {
  const time = Date.parse(value);
  return Number.isNaN(time) ? value : `${clock.format(time)} UTC`;
}
const day = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  timeZone: "UTC",
});
const dayAndYear = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  timeZone: "UTC",
});
/** The day alone, for a row or a summary: "29 Nov 2026". */
export function formatDay(value: string): string {
  const time = Date.parse(value);
  return Number.isNaN(time) ? value : dayAndYear.format(time);
}
/** The day without its year, for a row: "29 Nov". */
export function formatDate(value: string): string {
  const time = Date.parse(value);
  return Number.isNaN(time) ? value : day.format(time);
}
/** The labels of the weeks after a weekly series, to name its empty slots. */
export function weeksAfter(points: readonly Tally[], count: number): string[] {
  const last = /(\d{4}-\d{2}-\d{2})$/.exec(points.at(-1)?.label ?? "")?.[1];
  const start = last ? Date.parse(`${last}T00:00:00Z`) : NaN;
  if (Number.isNaN(start)) return [];
  return Array.from({ length: Math.max(0, count) }, (_, index) =>
    day.format(start + (index + 1) * 7 * 86_400_000),
  );
}
/** "Week of 2026-11-09" and "2026-11-09" both read "9 Nov" on an axis. */
export function axisLabel(label: string): string {
  const date = /(\d{4}-\d{2}-\d{2})$/.exec(label)?.[1];
  const time = date ? Date.parse(`${date}T00:00:00Z`) : NaN;
  return Number.isNaN(time) ? label : day.format(time);
}
/** A generated session id shows its first eight digits; a named one stays. */
export const sessionLabel = (id: string) =>
  /^session-[a-f0-9]{16,}$/.test(id) ? id.slice(8, 16) : id;

/** The time between two instants, in words: "38 hours" or "3.2 days". */
export function elapsed(from: string, to: string): string | undefined {
  const hours = (Date.parse(to) - Date.parse(from)) / 3_600_000;
  if (Number.isNaN(hours) || hours < 0) return undefined;
  return hours < 1
    ? `${Math.max(1, Math.round(hours * 60))} minutes`
    : duration(Math.round(hours * 10) / 10);
}

export function median(values: readonly number[]): number | undefined {
  if (!values.length) return undefined;
  const sorted = [...values].sort((a, b) => a - b);
  const middle = sorted.length >> 1;
  return sorted.length % 2
    ? sorted[middle]
    : (sorted[middle - 1]! + sorted[middle]!) / 2;
}
export type Tally = { label: string; value: number };
const hourBins: [string, number][] = [
  ["Under 6 h", 6],
  ["6–12 h", 12],
  ["12–24 h", 24],
  ["1–2 d", 48],
  ["2–4 d", 96],
  ["Over 4 d", Infinity],
];
/** Counts durations in fixed bins, so one chart reads the same at any size. */
export function tallyHours(values: readonly number[]): Tally[] {
  const counts = hourBins.map(() => 0);
  for (const value of values)
    counts[hourBins.findIndex(([, limit]) => value < limit)]!++;
  return hourBins.map(([label], index) => ({ label, value: counts[index]! }));
}
/** Counts whole numbers from 1 to the largest value, at most eight columns. */
export function tallyCounts(values: readonly number[]): Tally[] {
  if (!values.length) return [];
  const last = Math.min(8, Math.max(1, ...values.map(Math.round)));
  const counts = Array.from({ length: last }, () => 0);
  let over = false;
  for (const value of values) {
    const count = Math.max(1, Math.round(value));
    if (count > last) over = true;
    counts[Math.min(last, count) - 1]!++;
  }
  return counts.map((value, index) => ({
    label: index === last - 1 && over ? `${last}+` : String(index + 1),
    value,
  }));
}

/* Sentences written from the snapshot. Each states one fact, or nothing
 * when the snapshot has no measurement for it. */
export const duration = (hours: number) =>
  hours < 48
    ? `${formatShort(hours)} ${hours === 1 ? "hour" : "hours"}`
    : `${formatShort(hours / 24)} days`;
export function shippedSentence(shipped: number, total: number) {
  return total > 0 ? `${shipped} of ${total} issues shipped.` : undefined;
}
/** True when the week that starts on the label's date has not ended at
 * the time of the snapshot. Its count is not final. */
export function weekOpen(label: string | undefined, now: string): boolean {
  const date = /(\d{4}-\d{2}-\d{2})$/.exec(label ?? "")?.[1];
  const start = date ? Date.parse(`${date}T00:00:00Z`) : NaN;
  const time = Date.parse(now);
  return !Number.isNaN(start) && !Number.isNaN(time)
    ? time < start + 7 * 86_400_000
    : false;
}
export function weekSentence(points: readonly Tally[], now = "") {
  const last = points.at(-1);
  const before = points.at(-2);
  if (!last) return undefined;
  const open = weekOpen(last.label, now);
  const count = `${formatShort(last.value)} ${last.value === 1 ? "issue" : "issues"} merged ${open ? "so far " : ""}in the week of ${axisLabel(last.label)}`;
  return before
    ? `${count}, after ${formatShort(before.value)} in the ${open ? "whole " : ""}week before.`
    : `${count}.`;
}
export function mergeSentence(hours: readonly number[]) {
  const middle = median(hours);
  return middle === undefined
    ? undefined
    : `Half of the issues merge within ${duration(middle)}.`;
}
export function roundsSentence(rounds: readonly number[]) {
  const middle = median(rounds);
  return middle === undefined
    ? undefined
    : `A typical PR takes ${formatShort(middle)} review ${middle === 1 ? "round" : "rounds"}.`;
}
export function firstPassSentence(points: readonly Tally[], now = "") {
  const last = points.at(-1);
  return last
    ? `${formatShort(last.value)}% of PRs passed review the first time ${weekOpen(last.label, now) ? "so far " : ""}in the week of ${axisLabel(last.label)}.`
    : undefined;
}
