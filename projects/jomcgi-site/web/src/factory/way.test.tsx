import { Page } from "@homelab/design-system-react";
import { render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type {
  Issue,
  TimelineEvent,
} from "../../../../factory-storyboard/schema/types";
import { formatClock } from "./data";
import { WayFigure } from "./OverviewFigures";
import { overviewSnapshot } from "./test-fixtures";
import { mostSteps, scaleOf, wayCandidates, wayOf, type Way } from "./way";

afterEach(() => void vi.useRealTimers());

const show = (way: Way) =>
  render(
    <Page motion="plotted">
      <WayFigure way={way} />
    </Page>,
  );
const at = (minutes: number) =>
  new Date(Date.UTC(2026, 11, 1, 9, minutes))
    .toISOString()
    .replace(".000Z", "Z");
const opened = (minutes = 0): TimelineEvent => ({
  ...{ kind: "opened", at: at(minutes), text: "Issue opened" },
});
const turn = (minutes: number, sessionId: string): TimelineEvent => ({
  ...{ kind: "session", at: at(minutes), text: "Session turn" },
  ...{ sessionId, turn: 1 },
});
const review = (minutes: number, round: number): TimelineEvent => ({
  ...{ kind: "review", at: at(minutes), text: "Review" },
  ...{ prNumber: 7, round, outcome: "Approved" },
});
const merged = (minutes: number): TimelineEvent => ({
  ...{ kind: "merged", at: at(minutes), text: "Merged", prNumber: 7 },
});
const issue = (timeline: TimelineEvent[]): Issue => ({
  ...{ version: 1, kind: "issue", key: "DEMO-7", goalId: "library" },
  ...{ title: "Keep a place", state: "Shipped", description: "", timeline },
});

it("follows the timeline of the issue, and nothing else", async () => {
  const { index, issues } = await overviewSnapshot("fresh", { count: 40 });
  const { issueKey } = wayCandidates(index)[0]!;
  const record = issues[issueKey]!;
  const way = wayOf(record)!;
  expect(way.key).toBe(issueKey);
  const sorted = record.timeline.map((event) => event.at).sort();
  expect([way.from, way.to]).toEqual([sorted[0], sorted.at(-1)]);

  // Each step starts and ends at an event of its own kind.
  const kinds = new Map(record.timeline.map((event) => [event.at, event.kind]));
  for (const step of way.steps.filter(({ kind }) => kind !== "more")) {
    expect(kinds.get(step.from)).toBe(step.kind);
    expect(kinds.get(step.to)).toBe(step.kind);
  }
  // No event is lost: each one is inside a step.
  for (const time of sorted)
    expect(
      way.steps.some(({ from, to }) => from <= time && time <= to),
      time,
    ).toBe(true);
  const sessions = new Set(
    record.timeline.flatMap((event) =>
      event.kind === "session" ? [event.sessionId] : [],
    ),
  );
  expect(way.sessions).toBe(sessions.size);
  expect(way.rounds).toBe(
    record.timeline.filter(({ kind }) => kind === "review").length,
  );

  show(way);
  const [, ...rows] = screen.getAllByRole("row");
  expect(rows).toHaveLength(way.steps.length);
  expect(rows[0]!.textContent).toBe(
    `Issue opened${formatClock(way.from).replace(" UTC", "")}`,
  );
  rows.forEach((row, i) =>
    expect(row.querySelector("time")!.getAttribute("datetime")).toBe(
      way.steps[i]!.from,
    ),
  );
  expect(
    screen.getByText(new RegExp(`^Each step of ${issueKey} `)),
  ).toBeDefined();
});

it("groups the turns of a session and names a session that comes back", () => {
  const way = wayOf(
    issue([
      opened(),
      ...[turn(5, "a"), turn(9, "a"), review(20, 1)],
      ...[turn(30, "b"), turn(40, "a"), review(50, 2), merged(60)],
    ]),
  )!;
  expect(way.steps.map(({ name, note }) => [name, note])).toEqual([
    ["Issue opened", undefined],
    ["Session 1", "2 turns"],
    ["Review 1", "approved"],
    ["Session 2", "1 turn"],
    ["Session 1", "1 turn"],
    ["Review 2", "approved"],
    ["Merged", undefined],
  ]);
  expect([way.sessions, way.rounds]).toEqual([2, 2]);
  show(way);
  expect(
    screen.getByText("It took 2 sessions and 2 review rounds."),
  ).toBeDefined();
});

it("draws an issue with three steps or more", () => {
  const steps = (events: TimelineEvent[]) => wayOf(issue(events))?.steps.length;
  expect(steps([opened(), turn(1, "a"), merged(3)])).toBe(3);
  expect(steps([opened(), merged(3)])).toBeUndefined();
  // Many turns of one session are one step.
  expect(steps([opened(), turn(1, "a"), turn(2, "a"), turn(3, "a")])).toBe(
    undefined,
  );
  // A pull request closed this one: it has no opening.
  expect(steps([review(1, 1), review(2, 2), merged(3)])).toBeUndefined();
  expect(
    wayOf(
      issue([opened(), turn(1, "a"), review(2, 1), turn(3, "a"), turn(4, "b")]),
    ),
  ).toBeUndefined();
});

it("folds the middle of a long way and says how much it holds", () => {
  const rounds = Array.from({ length: 10 }, (_, i) => [
    turn(10 + 20 * i, `s${i}`),
    review(20 + 20 * i, i + 1),
  ]).flat();
  const way = wayOf(issue([opened(), ...rounds, merged(400)]))!;
  expect(way.steps).toHaveLength(mostSteps);
  expect(way.steps.at(-1)!.name).toBe("Merged");
  const fold = way.steps.find(({ kind }) => kind === "more")!;
  // 22 steps, of which 10 stand beside the fold.
  expect(fold.name).toBe("12 more steps");
  expect([way.sessions, way.rounds]).toEqual([10, 10]);
});

it("offers the newest merge first, and only issues with a whole way", async () => {
  const { index } = await overviewSnapshot("mixed");
  const ways = wayCandidates(index);
  // The pull requests after 12 December have no opening on record.
  expect(ways.every(({ mergedAt }) => mergedAt! < "2026-12-13")).toBe(true);
  expect(ways.map(({ mergedAt }) => mergedAt)).toEqual(
    ways
      .map(({ mergedAt }) => mergedAt)
      .sort()
      .reverse(),
  );
});

it("gives the scale of a way two to four marks", () => {
  for (const minutes of [50, 200, 700, 2_000, 9_000, 40_000]) {
    const scale = scaleOf({ from: at(0), to: at(minutes) });
    expect(scale.length, `${minutes}`).toBeGreaterThanOrEqual(2);
    expect(scale.length, `${minutes}`).toBeLessThanOrEqual(4);
    expect(scale.at(-1)!.share).toBeLessThanOrEqual(1);
  }
  expect(
    scaleOf({ from: at(0), to: at(120) }).map(({ label }) => label),
  ).toEqual(["30 min", "1 h", "1.5 h", "2 h"]);
  expect(scaleOf({ from: at(0), to: at(0) })).toEqual([]);
});
