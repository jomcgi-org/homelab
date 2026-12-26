import { everyWeek, formatShort, labelTime, type Tally } from "./data";

/* What happened to the pace that its counts cannot show. The words are fixed
 * and checked by hand, because the public data has no field for them. */

interface PaceEvent {
  /** The Monday that the week starts on. */
  week: string;
  /** Why the week misses work, as the end of a sentence. */
  cause: string;
  /** The note at the end of the caption of a chart with this week. */
  note: string;
}
const events: readonly PaceEvent[] = [
  {
    week: "2026-12-14",
    cause: "Factory v2 replaced the first version on 15 Dec",
    note: "The week of 14 Dec misses work: most of its pull requests did not name the issue that they close",
  },
];

const week = 7 * 86_400_000;
const eventAt = (time: number) =>
  events.find((event) => Date.parse(event.week) === time);

/** The line under a claim about the week at `at`, when that week or the one
 * before it has an event. A claim with this line makes no comparison. */
export function missedWork(
  points: readonly { label: string; value: number | null }[],
  at: number,
): string | undefined {
  const time = labelTime(points[at]?.label);
  const own = eventAt(time);
  if (own) return `That week misses work: ${own.cause}.`;
  const before = eventAt(time - week);
  if (!before) return undefined;
  const count = points.find(({ label }) => labelTime(label) === time - week);
  // A week with no point has no count.
  const counts =
    typeof count?.value === "number"
      ? `counts ${formatShort(count.value)} and `
      : "";
  return `The week before ${counts}misses work: ${before.cause}.`;
}

/** The notes for the caption of a chart of merges by week. */
export function eventNotes(points: readonly Tally[]): string[] {
  const shown = everyWeek(points).map(({ label }) => labelTime(label));
  return events
    .filter((event) => shown.includes(Date.parse(event.week)))
    .map(({ note }) => note);
}
