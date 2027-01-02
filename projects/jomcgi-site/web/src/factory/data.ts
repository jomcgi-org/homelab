import type {
  Documents,
  Experiments,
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
import contract from "../../../../factory-storyboard/schema/v1/snapshot.schema.json" with { type: "json" };
import { validate } from "../../../../factory-storyboard/schema/validate";
import { withLimit } from "../data-file";
import { wayCandidates } from "./way";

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
  /** The ledger of the experiment runs. It is there on the pages that show it.
   * Null or absent: the publisher has written none yet, or it did not load. */
  experiments?: Experiments | null;
}
/** A project's name for readers. The tracker's board keys are short codes;
 * the page names the work they hold (Joe, 2026-12-01, HOME-965). */
const projectNames: Record<string, string> = {
  home: "Homelab",
  intsec: "Security",
};
/** The name of a project that this page knows with no data. */
export const knownProject = (id: string) =>
  lookup(projectNames, id.toLowerCase());
export const projectName = (id: string, title?: string) =>
  knownProject(id) ?? title ?? id;

export const paths = {
  work: "/factory/work",
  metrics: "/factory/metrics",
  experiments: "/factory/experiments",
  run: (id: string) => `/factory/experiments/${encodeURIComponent(id)}`,
  contract: (path: string) =>
    `https://github.com/jomcgi-org/homelab/blob/main/${path
      .split("/")
      .map(encodeURIComponent)
      .join("/")}`,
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

/** The wait before the read of an issue that the reader holds in the plot. An
 * arrow key that stays down goes over many issues, and reads none of them. */
const settle = 100;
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
class Missing extends Unavailable {}
const parse = (bytes: ArrayBuffer): unknown =>
  JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));

// Only successful, validated immutable objects are cached. Failed reads retry
// at the next manifest poll, including when the manifest has not changed.
export function createLoader() {
  const cache = new Map<ObjectPath, unknown>();
  const queue = createQueue(concurrency);
  /** Reads a file to its end. A connection that hangs gets a new one after
   * 15 s. Each try has twice the time of the one before, because a phone with
   * a weak signal can need more than 15 s for the manifest. With `once` there
   * is one try. */
  async function read(
    url: string,
    signal: AbortSignal,
    immutable = false,
    once = false,
  ) {
    let mode: RequestCache = immutable ? "force-cache" : "no-store";
    let attempt = 0;
    for (;;) {
      let wait = once ? undefined : retry.delays[attempt];
      try {
        const response = await fetch(url, {
          signal: withLimit(15_000 * 2 ** attempt, signal),
          cache: mode,
          credentials: "omit",
        });
        if (response.ok) return await response.arrayBuffer();
        // An edge server that a deploy has not reached answers 404 for a new
        // object, and force-cache would reuse that. Read past the cache once,
        // as a part of the same try.
        if (response.status === 404 && mode === "force-cache" && !once) {
          mode = "reload";
          continue;
        }
        // Any other missing object stays missing. A busy or failing host can
        // pass.
        if (response.status === 404)
          throw new Missing("Snapshot not available");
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
      attempt++;
    }
  }
  async function object<K extends Exclude<keyof Documents, "manifest">>(
    kind: K,
    path: ObjectPath,
    signal: AbortSignal,
    id?: string,
    once = false,
  ): Promise<Documents[K] | null> {
    try {
      let value = cache.get(path);
      if (value === undefined) {
        const bytes = await queue(() =>
          read(`/data/factory/${path}`, signal, true, once),
        );
        if (`objects/${await sha256(bytes)}.json` !== path) return null;
        value = parse(bytes);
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
  /** The snapshot with the records of an issue that are here already. */
  const held = (snapshot: Snapshot, key: string): Snapshot => {
    const { manifest, issues, sessions } = snapshot;
    const at = (path?: ObjectPath) => path && cache.get(path);
    const issue = at(lookup(manifest.issues, key)) as Issue | undefined;
    if (!issue) return snapshot;
    const found: Snapshot["sessions"] = {};
    for (const event of issue.timeline) {
      if (event.kind !== "session") continue;
      const { sessionId: id } = event;
      const session = at(lookup(manifest.sessions, id));
      if (session) found[id] = session as Session;
    }
    return {
      ...snapshot,
      issues: { ...issues, [key]: issue },
      sessions: { ...found, ...sessions },
    };
  };
  /** Reads records before the reader asks for them. */
  const warm = (keys: readonly string[], signal: AbortSignal) => {
    for (const key of keys) {
      const path = shared && lookup(shared.manifest.issues, key);
      if (path && !cache.has(path)) void object("issue", path, signal, key);
    }
  };
  /** The record of one issue, from this page or with one request. Nothing when
   * it does not load. */
  const record = async (key: string, signal: AbortSignal) => {
    const path = shared && lookup(shared.manifest.issues, key);
    if (!path) return null;
    if (!cache.has(path)) await pause(settle, signal);
    return object("issue", path, signal, key, true);
  };
  async function readShared(signal: AbortSignal): Promise<Shared> {
    const manifest = parse(await read("/data/factory/manifest.json", signal));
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
      const projects = new Map<string, string>();
      for (const [id, goal] of Object.entries(goals))
        for (const key of goal?.issueKeys ?? []) projects.set(key, id);
      index = keys.map((key) => {
        const issue = records[key];
        return issue
          ? entryOf(issue)
          : { issueKey: key, goalId: projects.get(key) ?? "" };
      });
    }
    index.sort((a, b) => natural.compare(a.issueKey, b.issueKey));
    return { manifest, story, goals, index, all };
  }
  /** The ledger of the experiments stands beside the manifest, and is no object
   * of it. A page that does not show it does not wait for it, and no page
   * depends on it. A 404 or invalid ledger clears the cache and returns null so
   * withdrawn runs never linger. A transient network or 5xx error keeps the
   * last loaded ledger on the page until a read passes. */
  let ledger: { of: Manifest; value: Experiments } | undefined;
  async function experiments(of: Manifest, signal: AbortSignal) {
    if (ledger?.of === of) return ledger.value;
    let bytes: ArrayBuffer;
    try {
      bytes = await read("/data/factory/experiments.json", signal);
    } catch (error) {
      signal.throwIfAborted();
      if (error instanceof Missing) {
        ledger = undefined;
        return null;
      }
      return ledger?.value ?? null;
    }
    try {
      const value = parse(bytes);
      if (!validate("experiments", value)) {
        ledger = undefined;
        return null;
      }
      ledger = { of, value };
      return value;
    } catch {
      ledger = undefined;
      return null;
    }
  }
  /** `route` is the page, and the issue in the sheet over it when one is open.
   * `quick` leaves out the transcripts of an issue. */
  const load = async (
    signal: AbortSignal,
    route?: string | readonly string[],
    previous?: Snapshot | null,
    quick = false,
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
      const ids = new Set<string>();
      for (const { kind, id } of [route].flat().map(factoryRoute)) {
        if (kind === "sessions") ids.add(id);
        if (kind === "issues")
          for (const event of (await issue(id))?.timeline ?? [])
            if (event.kind === "session" && !quick) ids.add(event.sessionId);
      }
      // The overview follows one shipped issue. The newest ones can have a
      // history that is too short, so it reads some.
      if ([route].flat().some((at) => /^\/factory\/?$/.test(at)))
        await Promise.all(
          wayCandidates(index)
            .slice(0, 8)
            .map(({ issueKey }) => issue(issueKey)),
        );
      entries = Object.fromEntries(
        [...ids]
          .filter((key) => Object.hasOwn(manifest.sessions, key))
          .map((key) => [key, manifest.sessions[key]!]),
      );
    }
    const routes = [route ?? []].flat().map(factoryRoute);
    // Each page with no route, and the two pages of the experiments.
    const wanted =
      route === undefined ||
      routes.some(({ kind }) => kind === "experiments" || kind === "runs");
    const [sessions, runs] = await Promise.all([
      collection("session", entries, signal),
      wanted ? experiments(manifest, signal) : (ledger?.value ?? null),
    ]);
    // A transcript page names its place in its issue's history.
    if ([route ?? []].flat().some((at) => factoryRoute(at).kind === "sessions"))
      for (const session of Object.values(sessions))
        if (session) await issue(session.issueKey);
    signal.throwIfAborted();
    return {
      manifest,
      story,
      goals,
      index,
      issues,
      sessions,
      experiments: runs,
    };
  };
  return Object.assign(load, { held, warm, record });
}

/** The time of the newest event of the story. The snapshot has a new time each
 * cycle, also when nothing happened. */
export function newestEvent(snapshot: Snapshot): string | undefined {
  let newest: string | undefined;
  for (const { updatedAt } of snapshot.index)
    if (updatedAt && !(Date.parse(updatedAt) <= Date.parse(newest ?? "")))
      newest = updatedAt;
  return newest;
}
/** That day beside the words "Data to". It has its year when the year is not
 * that of the reader. */
export const dataDay = (at: string, now = new Date()) =>
  new Date(at).getUTCFullYear() === now.getUTCFullYear()
    ? formatDate(at)
    : formatDay(at);
/** The same with its time, for a label that stands beside other times. */
export const dataTime = (at: string, now = new Date()) =>
  new Date(at).getUTCFullYear() === now.getUTCFullYear()
    ? formatClock(at)
    : formatInstant(at);
/** After this time without an event, no part of a page says "now". */
export const lateAfter = 48 * 3_600_000;
export const isLate = (snapshot: Snapshot, now = Date.now()) =>
  now - Date.parse(newestEvent(snapshot) ?? "") > lateAfter;

/** The kind of a page and the name in its address. One run of an experiment
 * has the kind `runs`, and its address is under that of the list. */
export function factoryRoute(path: string) {
  const page = /^\/factory\/(work|metrics|experiments)\/?$/.exec(path);
  if (page) return { kind: page[1], id: "" };
  const match =
    /^\/factory\/(goals|issues|sessions|experiments)\/([^/]+)\/?$/.exec(path);
  let id = "";
  try {
    id = decodeURIComponent(match?.[2] ?? "");
  } catch {
    /* Invalid routes show the same unavailable state. */
  }
  const kind = match?.[1] === "experiments" ? "runs" : match?.[1];
  return { kind, id };
}

const issueKey = new RegExp(contract.definitions.issueKey.pattern);
/** The text of an address as an issue key, when it has the form of one. A page
 * without its data writes no other text of the address. */
export const keyIn = (text: string): string | undefined =>
  text.length <= 24 && issueKey.test(text) ? text : undefined;

const short = new Intl.NumberFormat("en-GB", { maximumFractionDigits: 1 });
/** Headline figures and chart labels: one decimal place at most. */
export const formatShort = (value: number) => short.format(value);
const compact = new Intl.NumberFormat("en-GB", {
  notation: "compact",
  maximumFractionDigits: 1,
});
/** A large count beside its bar: "1.5bn". */
export const formatCompact = (value: number) => compact.format(value);
const words = new Intl.NumberFormat("en-GB", {
  notation: "compact",
  compactDisplay: "long",
  maximumFractionDigits: 1,
});
/** A large count in a sentence: "1.5 billion". */
export const formatWords = (value: number) => words.format(value);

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
const week = 7 * 86_400_000;
/** The time at which the date at the end of a label starts, or NaN. */
export function labelTime(label = ""): number {
  const date = /(\d{4}-\d{2}-\d{2})$/.exec(label)?.[1];
  return date ? Date.parse(`${date}T00:00:00Z`) : NaN;
}
/** A weekly series with a gap for each week that it skips. A week without a
 * measurement has no rate, and that is different from a rate of zero. */
export function everyWeek(points: readonly Tally[]): Measure[] {
  return points.flatMap((point, index) => {
    const before = labelTime(points[index - 1]?.label);
    const skipped = Math.round((labelTime(point.label) - before) / week) - 1;
    const gaps = Array.from({ length: skipped > 0 ? skipped : 0 }, (_, n) => ({
      label: `Week of ${new Date(before + (n + 1) * week).toISOString().slice(0, 10)}`,
      value: null,
    }));
    return [...gaps, point];
  });
}
/** The labels of the weeks after a weekly series, to name its empty slots. */
export function weeksAfter(
  points: readonly Measure[],
  count: number,
): string[] {
  const start = labelTime(points.at(-1)?.label);
  if (Number.isNaN(start)) return [];
  return Array.from({ length: Math.max(0, count) }, (_, index) =>
    day.format(start + (index + 1) * week),
  );
}
/** "Week of 2026-11-09" and "2026-11-09" both read "9 Nov" on an axis. */
export function axisLabel(label: string): string {
  const time = labelTime(label);
  return Number.isNaN(time) ? label : day.format(time);
}
/** "Week of 2026-11-09" reads "Week of 9 Nov 2026" in a table. */
export const nameLabel = (label: string) =>
  label.replace(/\d{4}-\d{2}-\d{2}$/, formatDay);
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
/** A chart's point. Null is a gap: there was no measurement. */
export type Measure = { label: string; value: number | null };
/** A bin's label and the value that is too large for it. */
type Bins = readonly (readonly [string, number])[];
const hourBins: Bins = [
  ["<6 h", 6],
  ["6–12 h", 12],
  ["12–24 h", 24],
  ["1–2 d", 48],
  ["2–4 d", 96],
  ["4 d+", Infinity],
];
/** Short labels: each one has its place under a column on a phone. */
const tokenBins: Bins = [
  ["0–0.5m", 500_000],
  ["0.5–1m", 1_000_000],
  ["1–2m", 2_000_000],
  ["2–4m", 4_000_000],
  ["4m+", Infinity],
];
/** Counts values in fixed bins, so one chart reads the same at any size. */
function tallyBins(bins: Bins, values: readonly number[]): Tally[] {
  const counts = bins.map(() => 0);
  for (const value of values)
    counts[bins.findIndex(([, limit]) => value < limit)]!++;
  return bins.map(([label], index) => ({ label, value: counts[index]! }));
}
export const tallyHours = (hours: readonly number[]) =>
  tallyBins(hourBins, hours);
/** No values make no columns: five zeros would read as a measurement. */
export const tallyTokens = (tokens: readonly number[]) =>
  tokens.length ? tallyBins(tokenBins, tokens) : [];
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
/** True when the week that starts on the label's date has not ended at
 * the time of the snapshot. Its count is not final. */
export function weekOpen(label: string | undefined, now: string): boolean {
  // An unknown time makes the comparison false.
  return Date.parse(now) < labelTime(label) + week;
}
/** How much of a set has a measurement, or nothing when the snapshot does
 * not say how much is missing. */
export function coverage(
  measured: number | undefined,
  missing: number | undefined,
  noun: string,
) {
  if (measured === undefined || missing === undefined) return undefined;
  const all = measured + missing;
  return all
    ? `${formatShort(measured)} of ${formatShort(all)} ${noun}${all === 1 ? "" : "s"} measured`
    : undefined;
}
/** The publisher's label for the runs whose model it does not know. */
export const unknownModel = "Not recorded";
