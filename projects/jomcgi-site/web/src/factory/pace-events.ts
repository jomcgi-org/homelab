import {
  formatDate,
  formatDay,
  formatShort,
  labelTime,
  type Tally,
} from "./data";

// The v1 snapshot has no field for the change in how I work (HOME-2749).
export const transition = "2026-12-15";
const monday = Date.parse("2026-12-14");
const week = 7 * 86_400_000;
export const eras = [
  { name: "Factory v1", value: `14 Nov to ${formatDay(transition)}` },
  { name: "Transition", value: "Interactive T3 sessions" },
  { name: "Factory v2", value: "Launch date TBD" },
];

type Week = { label: string; value: number | null };

/** Use the days the data covers. An old snapshot can be republished later. */
export function spansTransition(points: readonly Week[], end?: string) {
  return (
    labelTime(points[0]?.label) <= monday &&
    labelTime(points.at(-1)?.label) >= monday &&
    Date.parse(end ?? "") >= Date.parse(transition)
  );
}

/** The week can be a gap. Find its slot after the chart fills in missing weeks. */
export function transitionMark(points: readonly Week[], end?: string) {
  if (!spansTransition(points, end)) return undefined;
  const index = points.findIndex(({ label }) => labelTime(label) === monday);
  return index < 0
    ? undefined
    : { index, text: `T3 from ${formatDate(transition)}` };
}

/** A comparison with a week that misses work would suggest a false drop. */
export function missedWork(points: readonly Week[], at: number, end: string) {
  if (!spansTransition(points, end)) return undefined;
  const time = labelTime(points[at]?.label);
  const cause = `I retired Factory v1 on ${formatDate(transition)}.`;
  if (time === monday) return `That week misses work. ${cause}`;
  if (time !== monday + week) return undefined;
  const count = points.find(({ label }) => labelTime(label) === monday);
  const counts =
    typeof count?.value === "number"
      ? `counts ${formatShort(count.value)} and `
      : "";
  return `The week before ${counts}misses work. ${cause}`;
}

/** Keep the gap visible after the headline moves on to later weeks. */
export function eventNotes(points: readonly Tally[], end: string): string[] {
  return spansTransition(points, end)
    ? [
        "The week of 14 Dec misses work because most pull requests did not name the issue they closed",
      ]
    : [];
}
