import type { Issue } from "../../../../factory-storyboard/schema/types";
import { stateWord } from "./states";

/* The way of an issue from its opening to its merge, from its timeline. The
 * snapshot has events and no list of states, so a step starts only at an event
 * that says so. A step with no such event is not here. */

/** One step: its name, the event that starts it and the event that ends it. */
export type Step = { name: string; from?: string; to?: string };

/** The steps of an issue, in order. The last one has no end: it is the merge,
 * the stop or the state of today. */
export function routeOf({ state, timeline }: Issue): Step[] {
  const events = [...timeline].sort(
    (a, b) => Date.parse(a.at) - Date.parse(b.at),
  );
  const last = (kind: "merged" | "stopped") =>
    events.findLast((event) => event.kind === kind)?.at;
  const end =
    state === "Shipped"
      ? last("merged")
      : state === "Stopped"
        ? last("stopped")
        : undefined;
  const until = Date.parse(end ?? "");
  const past = events.filter(({ at }) => !(Date.parse(at) > until));
  const first = (kind: "opened" | "session" | "pullRequest") =>
    past.find((event) => event.kind === kind)?.at;
  const pull = first("pullRequest");
  // A session after the pull request is a repair and not the start.
  const session = first("session");
  const started =
    session && !(pull && Date.parse(pull) < Date.parse(session))
      ? session
      : undefined;
  const reviews = past.filter((event) => event.kind === "review");
  // Work goes back to the coder after a verdict that asks for changes.
  const verdict = reviews.at(-1);
  const returned =
    verdict?.outcome === "Changes requested" ? verdict.at : undefined;
  const entered = past.findLast((event) => event.kind === "mergeQueue");
  const landing =
    verdict?.outcome === "Approved"
      ? verdict.at
      : entered?.state === "Entered"
        ? entered.at
        : undefined;

  const steps: Step[] = [];
  const start = (name: string, from?: string) => {
    const before = steps.at(-1);
    if (!from) return;
    // Two sources write the events, and their clocks can differ.
    if (before?.from && Date.parse(from) < Date.parse(before.from)) return;
    if (before) before.to = from;
    steps.push({ name, from });
  };
  // Without a session, nothing says how long the issue waited.
  start(started ? "Queued" : pull ? "Before PR" : "Opened", first("opened"));
  start("Running", started);
  start(
    reviews.length || state === "In review" ? "In review" : "Pull request",
    pull,
  );
  if (state === "Shipped" || state === "In merge queue")
    start("Merging", landing);
  if (state === "Working" && pull) start("Running", returned);
  const name = state === "Shipped" && end ? "Merged" : stateWord(state);
  start(name, end);
  // The board says where the issue is, also when no event does.
  if (steps.at(-1)?.name !== name) steps.push({ name });
  // One step is no way: the head of the issue says it.
  return steps.length > 1 ? steps : [];
}

/** The time of a step, short enough for one row of steps on a phone. */
export function spanText(from: string, to: string): string {
  const minutes = (Date.parse(to) - Date.parse(from)) / 60_000;
  if (minutes < 1) return "<1 min";
  if (minutes < 59.5) return `${Math.round(minutes)} min`;
  const hours = Math.round(minutes / 6) / 10;
  if (hours < 48) return `${hours} h`;
  return `${Math.round(hours / 2.4) / 10} days`;
}
