import type {
  Issue,
  TimelineEvent,
} from "../../../../factory-storyboard/schema/types";
import { natural, type Entry } from "./data";

/* The way of one issue, from its opening to its merge. Each step comes from the
 * timeline of the issue, and from nothing else. */

/** A way with fewer steps is too thin for a figure. */
const enough = 3;
/** A figure with more steps than this folds the ones in the middle. */
export const mostSteps = 11;
const head = 5;

export type StepKind = TimelineEvent["kind"] | "more";
export interface Step {
  kind: StepKind;
  name: string;
  /** What the step says after its time, such as "3 turns". */
  note?: string;
  /** The first and the last event of the step. */
  from: string;
  to: string;
}
export interface Way {
  key: string;
  title: string;
  from: string;
  to: string;
  steps: Step[];
  sessions: number;
  rounds: number;
}

const count = (value: number, noun: string) =>
  `${value} ${noun}${value === 1 ? "" : "s"}`;

/** The shipped issues that can have a whole way, the newest merge first. An
 * issue that a pull request closed has no opening event, so it is not here. */
export const wayCandidates = (index: readonly Entry[]): Entry[] =>
  index
    .filter((entry) => entry.state === "Shipped" && entry.openedAt)
    .filter((entry) => entry.mergedAt)
    .sort(
      (a, b) =>
        Date.parse(b.mergedAt!) - Date.parse(a.mergedAt!) ||
        natural.compare(b.issueKey, a.issueKey),
    );

/** The steps of an issue, or nothing when there are too few of them. Events of
 * one kind in a row are one step. */
export function wayOf(issue: Issue): Way | undefined {
  const sorted = [...issue.timeline].sort(
    (a, b) => Date.parse(a.at) - Date.parse(b.at),
  );
  const first = sorted.findIndex(({ kind }) => kind === "opened");
  const last = sorted.findLastIndex(({ kind }) => kind === "merged");
  if (first < 0 || last <= first) return undefined;
  const events = sorted.slice(first, last + 1);

  const names: string[] = [];
  const rounds = new Set<string>();
  const steps: Step[] = [];
  let before: TimelineEvent | undefined;
  let turns = 0;
  for (const event of events) {
    const isSame =
      before?.kind === event.kind &&
      (event.kind === "session"
        ? before.kind === "session" && before.sessionId === event.sessionId
        : event.kind === "check" || event.kind === "mergeQueue");
    before = event;
    turns = isSame ? turns + 1 : 1;
    const step = isSame
      ? steps.at(-1)!
      : { kind: event.kind, name: "", from: event.at, to: event.at };
    if (!isSame) steps.push(step);
    step.to = event.at;
    switch (event.kind) {
      case "opened":
        step.name = "Issue opened";
        break;
      case "stopped":
        step.name = "Work stopped";
        break;
      case "session":
        if (!names.includes(event.sessionId)) names.push(event.sessionId);
        step.name = `Session ${names.indexOf(event.sessionId) + 1}`;
        step.note = count(turns, "turn");
        break;
      case "pullRequest":
        step.name = "Pull request";
        break;
      case "check":
        step.name = "Checks";
        step.note = event.result.toLowerCase();
        break;
      case "review":
        rounds.add(`${event.prNumber} ${event.round}`);
        step.name = `Review ${event.round}`;
        step.note = event.outcome.toLowerCase();
        break;
      case "mergeQueue":
        step.name = "Merge queue";
        break;
      case "merged":
        step.name = "Merged";
    }
  }
  if (steps.length < enough) return undefined;
  return {
    ...{ key: issue.key, title: issue.title, steps: fold(steps) },
    ...{ from: events[0]!.at, to: events.at(-1)!.at },
    ...{ sessions: names.length, rounds: rounds.size },
  };
}

/** One step stands for the middle of a long way, and says how many it holds. */
function fold(steps: Step[]): Step[] {
  if (steps.length <= mostSteps) return steps;
  const tail = mostSteps - head - 1;
  const middle = steps.slice(head, -tail);
  return [
    ...steps.slice(0, head),
    {
      ...{ kind: "more", name: count(middle.length, "more step") },
      ...{ from: middle[0]!.from, to: middle.at(-1)!.to },
    },
    ...steps.slice(-tail),
  ];
}

const hour = 3_600_000;
/** The distances between two marks of the scale, in hours. */
const paces = [0.25, 0.5, 1, 2, 3, 6, 12, 24, 48, 96, 168, 336, 672];
/** At most four marks of time after the start, with their share of the way. Their
 * words have room on a phone. */
export function scaleOf({ from, to }: Pick<Way, "from" | "to">) {
  const span = (Date.parse(to) - Date.parse(from)) / hour;
  if (!(span > 0)) return [];
  const pace = paces.find((each) => span / each <= 4) ?? span / 4;
  return Array.from({ length: Math.floor(span / pace) }, (_, i) => {
    const hours = (i + 1) * pace;
    const label =
      hours < 1
        ? `${hours * 60} min`
        : pace < 24
          ? `${hours} h`
          : `${Math.round(hours / 24)} d`;
    return { label, share: hours / span };
  });
}
