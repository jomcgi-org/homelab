// The words of the Metrics page. Code writes each sentence from the snapshot,
// and one rule, the age of a series, decides its tense and its date.
import type { Stat, Story } from "../../../../factory-storyboard/schema/types";
import {
  axisLabel,
  duration,
  formatCompact,
  formatDate,
  formatDay,
  formatShort,
  formatWords,
  labelTime,
  median,
  unknownModel,
  weekOpen,
  type Entry,
  type Tally,
} from "./data";
import { missedWork, spansTransition, transition } from "./pace-events";

const day = 86_400_000;
/** A series whose newest point is older than this is an archive. */
const old = 14 * day;

/** How old a series is. */
export interface Age {
  /** The day of its newest point, or nothing without a point. */
  last?: string;
  /** An archive speaks in the past tense and names its last day. */
  old: boolean;
}

/** The age of a series. Its newest point is the last merge of its issues, or
 * the end of its last week when that week has no merge. */
export function ageOf(
  merges: readonly (string | undefined)[],
  week: string | undefined,
  now: string,
): Age {
  const end = Date.parse(now);
  const times = merges
    .map((at) => Date.parse(at ?? ""))
    .filter((time) => time <= end);
  const start = labelTime(week);
  if (!Number.isNaN(start) && !times.some((time) => time >= start))
    times.push(Math.min(start + 7 * day - 1, end));
  if (!times.length) return { old: false };
  const last = Math.max(...times);
  return { last: new Date(last).toISOString(), old: end - last > old };
}

/** Issue-level measurements can end while merge counts and weekly usage
 * continue. Model totals have no dates. The cache series dates those uploads. */
export function agesOf(story: Story, index: readonly Entry[], now: string) {
  const merged = new Map(
    index.map(({ issueKey, mergedAt }) => [issueKey, mergedAt]),
  );
  const of = (points: readonly Tally[] = []) =>
    points.map(({ label }) => merged.get(label));
  const { charts } = story;
  const merges = ageOf(
    [...merged.values()],
    charts.shippedPerWeek.at(-1)?.label,
    now,
  );
  const reviews = ageOf(
    of(charts.issueToMergeHours),
    charts.firstPassReviewRate.at(-1)?.label,
    now,
  );
  const measured = of(charts.tokensPerShippedIssue);
  const issueTokens = ageOf(measured, undefined, now);
  const cacheWeek = charts.weeklyCacheHitRate?.at(-1)?.label;
  const tokens = ageOf(measured, cacheWeek, now);
  const ended = (age: Age) => !age.last || age.last.slice(0, 10) <= transition;
  const retired =
    spansTransition(charts.shippedPerWeek, merges.last) &&
    ended(reviews) &&
    ended(issueTokens);
  // A weekly point for 14 Dec alone cannot distinguish the two sources.
  const uploaded = retired && labelTime(cacheWeek) > Date.parse(transition);
  if (retired) {
    // These series are final even before the usual 14 days pass.
    if (reviews.last) reviews.old = true;
    if (issueTokens.last) issueTokens.old = true;
    if (!uploaded && tokens.last) tokens.old = true;
  }
  return { merges, reviews, issueTokens, tokens, retired, uploaded };
}
export type Ages = ReturnType<typeof agesOf>;

/** The words before the key number of a claim, the number, and the words
 * after it. */
export type Claim = readonly [before: string, key: string, after: string];

const plural = (count: number, noun: string) =>
  `${formatShort(count)} ${noun}${count === 1 ? "" : "s"}`;
const percent = (value: number) => `${formatShort(value)}%`;
const total = (points: readonly Tally[]) =>
  points.reduce((sum, { value }) => sum + value, 0);
/** "to 12 Dec" for an archive, and nothing for a current series. */
export const toDay = ({ last, old }: Age) =>
  old && last ? `to ${formatDate(last)}` : undefined;
/** A sentence about an archive starts with its last day. */
const opening = (age: Age, past: string, present: string) =>
  age.old && age.last ? `To ${formatDate(age.last)}, ${past}` : present;

/** The value under which a share of a set lies. */
export function quantile(values: readonly number[], share: number) {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.max(0, Math.ceil(share * sorted.length) - 1)];
}

/** A time as a key number: "40 min", "9.4 h" or "3.2 d". */
export function shortTime(hours: number) {
  if (hours < 1) return `${Math.max(1, Math.round(hours * 60))} min`;
  return hours < 48
    ? `${formatShort(hours)} h`
    : `${formatShort(hours / 24)} d`;
}

/** The week that a claim is about: the last one that has ended. A week that
 * has not ended leads only when it is the first. */
export function claimWeek(points: readonly Tally[], now: string) {
  const last = points.length - 1;
  return last > 0 && weekOpen(points[last]!.label, now) ? last - 1 : last;
}

/** How a week differs from the one before it, or nothing for the first. */
function change(
  points: readonly Tally[],
  at: number,
  write: (value: number) => string,
) {
  const [before, value] = [points[at - 1]?.value, points[at]?.value];
  if (before === undefined || value === undefined) return "";
  // A rate has no point for a week without a measurement.
  const [from, to] = [points[at - 1]!.label, points[at]!.label];
  const next = labelTime(to) - labelTime(from) === 7 * day;
  const then = next ? "the week before" : `in the week of ${axisLabel(from)}`;
  // Two numbers that read the same are the same.
  if (write(before) === write(value))
    return next ? ", as in the week before" : `, as ${then}`;
  return write === percent
    ? `, ${value > before ? "up" : "down"} from ${percent(before)} ${then}`
    : `, ${write(Math.abs(value - before))} ${value > before ? "more" : "fewer"} than the week before`;
}

/** When the week of a claim was. */
function when(points: readonly Tally[], at: number, age: Age, now: string) {
  const { label } = points[at]!;
  if (age.old) return `in the last week with data (${toDay(age)})`;
  return `${weekOpen(label, now) ? "so far " : ""}in the week of ${axisLabel(label)}`;
}

/** The claim of the page: every merge in the data, and since when. */
export function pageClaim(weeks: readonly Tally[], age: Age): Claim {
  const count = total(weeks);
  const [first] = weeks;
  if (!first || !count) return ["No issue has merged yet", "", ""];
  const start = axisLabel(first.label);
  return [
    "",
    plural(count, "issue"),
    age.old ? ` merged from ${start} ${toDay(age)}` : ` merged since ${start}`,
  ];
}

/** What the page tells, and which of its numbers are from an archive. */
export function pageLede(
  { merges, reviews, tokens, retired, uploaded }: Ages,
  cost: boolean,
) {
  if (retired) {
    return [
      `I retired Factory v1 on ${formatDate(transition)}. Only v1 recorded lead times${cost ? ", reviews and tokens per issue" : " and reviews"}.`,
      uploaded && "T3 uploads add token totals and cache hit rates.",
    ]
      .filter(Boolean)
      .join(" ");
  }
  const what = `How fast the factory works${cost ? ", what it costs" : ""} and how often it is right the first time.`;
  const on = ({ last }: Age) => formatDate(last!);
  if (merges.old) return `${what} The data stops on ${on(merges)}.`;
  const spent = cost && tokens.old;
  if (reviews.old && spent && on(reviews) === on(tokens))
    return `${what} The times, the reviews and the cost stop on ${on(reviews)}.`;
  return [
    what,
    ...(reviews.old
      ? [`The times and the reviews stop on ${on(reviews)}.`]
      : []),
    ...(spent ? [`The cost stops on ${on(tokens)}.`] : []),
  ].join(" ");
}

/** The number of a chapter in the head of the page. */
export interface KeyNumber {
  value: string;
  note: string;
  age: Age;
}
/** The first number that is current, or the first one that there is. */
const leading = (numbers: readonly (KeyNumber | undefined)[]) =>
  numbers.find((number) => number && !number.age.old) ??
  numbers.find((number) => number);

/** One key number for each chapter that has one. */
export function keyNumbers(story: Story, ages: Ages, now: string) {
  const { stats, charts } = story;
  const { reviews, tokens, issueTokens, merges } = ages;
  const middle = median(charts.issueToMergeHours.map(({ value }) => value));
  const spent = median(
    (charts.tokensPerShippedIssue ?? []).map(({ value }) => value),
  );
  const modelTokens = total(charts.tokensByModel ?? []);
  const rates = charts.firstPassReviewRate;
  const cache = charts.weeklyCacheHitRate ?? [];
  const rate = (
    points: readonly Tally[],
    age: Age,
    what: string,
  ): KeyNumber | undefined => {
    const at = claimWeek(points, now);
    const point = points[at];
    return (
      point && {
        value: percent(point.value),
        note: `${what} ${age.old ? "in the last week with data" : when(points, at, age, now)}`,
        age,
      }
    );
  };
  const perDay = stats.sevenDayMerges;
  return {
    speed: leading([
      middle === undefined
        ? undefined
        : {
            value: shortTime(middle),
            note: "from issue to merge, for a typical issue",
            age: reviews,
          },
      perDay && {
        value: formatShort(perDay.value / 7),
        note: "issues merged each day, over the last 7 days",
        age: merges,
      },
      charts.shippedPerWeek.length
        ? {
            value: formatShort(total(charts.shippedPerWeek)),
            note: "issues merged",
            age: merges,
          }
        : undefined,
    ]),
    cost: leading([
      ages.uploaded && modelTokens
        ? {
            value: formatCompact(modelTokens),
            note: "tokens across Factory v1 and T3 sessions",
            age: tokens,
          }
        : undefined,
      spent === undefined
        ? undefined
        : {
            value: formatCompact(spent),
            note: "tokens for a typical merged issue",
            age: issueTokens,
          },
      rate(cache, tokens, "of the input came from the cache"),
    ]),
    quality: leading([
      rate(rates, reviews, "of PRs passed review the first time"),
      stats.changeFailureRate && {
        value: percent(stats.changeFailureRate.value),
        note: "of merged issues reverted, over the last 7 days",
        age: merges,
      },
    ]),
  };
}

export function mergesClaim(
  points: readonly Tally[],
  age: Age,
  now: string,
): Claim | undefined {
  const at = claimWeek(points, now);
  const point = points[at];
  if (!point) return undefined;
  // A comparison with a week that misses work tells of a fall that was none.
  const compared = missedWork(points, at, age.last ?? now)
    ? ""
    : change(points, at, formatShort);
  return [
    "",
    plural(point.value, "issue"),
    ` merged ${when(points, at, age, now)}${compared}`,
  ];
}
export function rateClaim(
  points: readonly Tally[],
  age: Age,
  now: string,
  [of, did]: readonly [of: string, did: string],
): Claim | undefined {
  const at = claimWeek(points, now);
  const point = points[at];
  if (!point) return undefined;
  return [
    "",
    `${percent(point.value)} of ${of}`,
    ` ${did} ${when(points, at, age, now)}${change(points, at, percent)}`,
  ];
}
/** What a series of weeks shows beside the week of its claim. */
export function weeksComment(
  points: readonly Tally[],
  now: string,
  write: (value: number) => string,
  end = now,
): string | undefined {
  const at = claimWeek(points, now);
  const [point, before] = [points[at], points.slice(0, at)];
  if (!point) return undefined;
  // Only the counts of merges miss work, and a rate has its own writer.
  const missed = write === formatShort && missedWork(points, at, end);
  const parts: string[] = missed ? [missed] : [];
  const name = ({ label }: Tally) => `the week of ${axisLabel(label)}`;
  if (before.length > 1) {
    const best = before.reduce((a, b) => (b.value > a.value ? b : a));
    // An average has no more digits than the numbers that it stands for.
    const average = write(Math.round(total(before) / before.length));
    parts.push(
      point.value >= best.value
        ? `No earlier week was higher. The ${before.length} earlier weeks had an average of ${average}.`
        : `The highest week was ${name(best)}, with ${write(best.value)}.`,
    );
  } else if (before.length) parts.push("The data has one week before it.");
  else parts.push("It is the first week in the data.");
  const open = points[at + 1];
  if (open)
    parts.push(
      `${name(open).replace(/^t/, "T")} has ${write(open.value)} so far.`,
    );
  return parts.join(" ");
}

export function hoursClaim(
  hours: readonly number[],
  age: Age,
): Claim | undefined {
  const middle = median(hours);
  if (middle === undefined) return undefined;
  return [
    opening(
      age,
      "half of the issues merged within ",
      "Half of the issues merge within ",
    ),
    middle < 1
      ? `${Math.max(1, Math.round(middle * 60))} minutes`
      : duration(middle),
    "",
  ];
}
export function tokensClaim(
  tokens: readonly number[],
  age: Age,
): Claim | undefined {
  const middle = median(tokens);
  if (middle === undefined) return undefined;
  return [
    opening(
      age,
      "half of the merged issues used up to ",
      "Half of the merged issues use up to ",
    ),
    `${formatWords(middle)} tokens`,
    "",
  ];
}
/** What the long tail of the tokens shows. */
export function tokensComment(tokens: readonly number[]): string | undefined {
  if (!tokens.length) return undefined;
  const most = formatWords(Math.max(...tokens));
  if (tokens.length === 1) return "The data has one issue with a full count.";
  // Under ten issues, one of them is more than a tenth.
  return tokens.length < 10
    ? `The largest of the ${tokens.length} issues used ${most}.`
    : `One issue in ten used more than ${formatWords(quantile(tokens, 0.9)!)}, and the largest used ${most}.`;
}
export function roundsClaim(
  rounds: readonly number[],
  age: Age,
): Claim | undefined {
  const middle = median(rounds);
  if (middle === undefined) return undefined;
  return [
    opening(age, "a typical PR took ", "A typical PR takes "),
    plural(middle, "review round"),
    "",
  ];
}
export function modelsClaim(
  points: readonly Tally[],
  age: Age,
): Claim | undefined {
  const all = total(points);
  const lead = points.find(({ label }) => label !== unknownModel);
  if (!lead || !all) return undefined;
  return [
    opening(age, "", ""),
    lead.label,
    ` used ${percent((100 * lead.value) / all)} of ${formatWords(all)} tokens`,
  ];
}

/** A number of a chapter beside its charts. */
export interface SideNumber {
  name: string;
  value: string;
  note: string;
}
const seven = "over the last 7 days";
const none = "no data for the last 7 days";
/** The deploy frequency, and what the middle issue does not tell. */
export function speedNumbers(
  stats: Record<string, Stat>,
  hours: readonly number[],
  age: Age,
): { numbers: SideNumber[]; missing?: string } {
  const merges = stats.sevenDayMerges;
  const to = age.old ? `, ${toDay(age)}` : "";
  const share = (name: string, part: number): SideNumber[] =>
    // A share of a few issues says nothing.
    hours.length < 10
      ? []
      : [
          {
            name,
            value: shortTime(quantile(hours, part)!),
            note: `${age.old ? "merged" : "merge"} within this time${to}`,
          },
        ];
  const quick = share("One issue in four", 0.25);
  const slow = share("Nine issues in ten", 0.9);
  return merges
    ? {
        numbers: [
          {
            name: "Deploy frequency",
            value: formatShort(merges.value / 7),
            note: `issues merged a day, ${seven}`,
          },
          ...slow,
        ],
      }
    : {
        numbers: [...quick, ...slow],
        missing: `Deploy frequency: ${none}.`,
      };
}
/** The change failure rate and the time to restore. */
export function failureNumbers(stats: Record<string, Stat>): {
  numbers: SideNumber[];
  missing?: string;
} {
  const { changeFailureRate: rate, restoreHours: restore } = stats;
  const numbers = [
    ...(rate
      ? [
          {
            name: "Change failure rate",
            value: percent(rate.value),
            note: `of merged issues reverted, ${seven}`,
          },
        ]
      : []),
    ...(restore
      ? [
          {
            name: "Time to restore",
            value: shortTime(restore.value),
            note: `from a merge to its revert, ${seven}`,
          },
        ]
      : []),
  ];
  if (rate && restore) return { numbers };
  if (rate)
    return {
      numbers,
      missing: `Time to restore: ${rate.value ? none : "no merged issue needed a revert"}.`,
    };
  return {
    numbers,
    missing: restore
      ? `Change failure rate: ${none}.`
      : `Change failure rate and time to restore: ${none}.`,
  };
}

/** The dates of a series, for its source line: "2 Nov to 12 Dec 2026". */
export function period(from: string | undefined, { last }: Age) {
  if (!last) return undefined;
  const time = labelTime(from);
  if (Number.isNaN(time)) return `to ${formatDay(last)}`;
  const start = new Date(time).toISOString();
  return start.slice(0, 10) === last.slice(0, 10)
    ? formatDay(last)
    : `${formatDate(start)} to ${formatDay(last)}`;
}
