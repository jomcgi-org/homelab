import { render, screen } from "@testing-library/react";
import { expect, it } from "vitest";
import type {
  Issue,
  TimelineEvent,
} from "../../../../factory-storyboard/schema/types";
import { snapshotOf } from "../../factory-ages.mjs";
import { Pages } from "./Pages";
import { routeOf, spanText } from "./route";
import { fixtureSnapshot } from "./test-fixtures";

const at = (hour: number) =>
  new Date(Date.UTC(2030, 0, 1) + hour * 3_600_000).toISOString();
const pull = { prNumber: 1, text: "" };
const opened = { kind: "opened", at: at(0), text: "" } as const;
const session = (hour: number) =>
  ({
    kind: "session",
    at: at(hour),
    text: "",
    sessionId: "a",
    turn: 1,
  }) as const;
const requested = (hour: number) =>
  ({ kind: "pullRequest", at: at(hour), ...pull }) as const;
const review = (hour: number, outcome: "Approved" | "Changes requested") =>
  ({ kind: "review", at: at(hour), ...pull, round: 1, outcome }) as const;
const merged = (hour: number) =>
  ({ kind: "merged", at: at(hour), ...pull }) as const;
const issueOf = (state: Issue["state"], ...timeline: TimelineEvent[]) =>
  ({
    version: 1,
    kind: "issue",
    key: "DEMO-1",
    goalId: "reading-list",
    title: "One",
    state,
    description: "",
    timeline,
  }) satisfies Issue;
/** Each step in short: its name, then its start and its end as hours. */
const short = (issue: Issue) =>
  routeOf(issue).map(({ name, from, to }) =>
    [name, from, to]
      .filter(Boolean)
      .map((part, index) =>
        index ? (Date.parse(part!) - Date.parse(at(0))) / 3_600_000 : part,
      )
      .join(" "),
  );

it.each<[string, Issue, string[]]>([
  [
    "a whole way, with its events in no order",
    issueOf(
      "Shipped",
      merged(30),
      review(12, "Changes requested"),
      opened,
      review(26, "Approved"),
      session(2),
      requested(10),
      session(14),
    ),
    [
      "Queued 0 2",
      "Running 2 10",
      "In review 10 26",
      "Merging 26 30",
      "Merged 30",
    ],
  ],
  [
    "two events",
    issueOf("Shipped", requested(3), merged(4)),
    ["Pull request 3 4", "Merged 4"],
  ],
  ["one event", issueOf("Shipped", merged(4)), []],
  ["no event", issueOf("Working"), []],
  [
    "no session",
    issueOf("Shipped", opened, requested(3), merged(4)),
    ["Before PR 0 3", "Pull request 3 4", "Merged 4"],
  ],
  [
    "a merge that the snapshot does not have",
    issueOf("Shipped", opened, session(1)),
    ["Queued 0 1", "Running 1", "Shipped"],
  ],
  [
    "work that goes on",
    issueOf("Working", opened, session(1)),
    ["Queued 0 1", "Running 1"],
  ],
  [
    "work that came back from a review",
    issueOf(
      "Working",
      opened,
      session(1),
      requested(5),
      review(7, "Changes requested"),
      session(8),
    ),
    ["Queued 0 1", "Running 1 5", "In review 5 7", "Running 7"],
  ],
  [
    "a state that no event starts",
    issueOf("Working", opened, session(1), requested(5)),
    ["Queued 0 1", "Running 1 5", "Pull request 5", "Running"],
  ],
  [
    "a review that goes on",
    issueOf("In review", opened, session(1), requested(5)),
    ["Queued 0 1", "Running 1 5", "In review 5"],
  ],
  [
    "a place in the merge queue",
    issueOf("In merge queue", requested(5), {
      kind: "mergeQueue",
      state: "Entered",
      at: at(6),
      text: "",
    }),
    ["Pull request 5 6", "Merging 6"],
  ],
  [
    "a stop",
    issueOf("Stopped", opened, session(1), {
      kind: "stopped",
      at: at(9),
      text: "",
    }),
    ["Queued 0 1", "Running 1 9", "Stopped 9"],
  ],
])("gives the way of an issue with %s", (_, issue, steps) => {
  expect(short(issue)).toEqual(steps);
});

it("agrees with the timeline of each issue of the three ages", () => {
  for (const age of ["old", "mixed", "fresh"] as const)
    for (const issue of snapshotOf(age).issues as Issue[]) {
      const steps = routeOf(issue);
      expect(steps.length, issue.key).toBeGreaterThan(1);
      const times = new Set(issue.timeline.map((event) => event.at));
      steps.forEach(({ from, to }, index) => {
        // Each step starts at an event, where the step before it ends.
        expect(times, issue.key).toContain(from);
        expect(to, issue.key).toBe(steps[index + 1]?.from);
      });
      const first = issue.timeline[0]!.at;
      expect(steps[0]!.from, issue.key).toBe(first);
      if (issue.state === "Shipped")
        expect(steps.at(-1), issue.key).toEqual({
          name: "Merged",
          from: issue.timeline.at(-1)!.at,
        });
    }
});

it("writes a time in a form that fits one row of steps", () => {
  const span = (minutes: number) => spanText(at(0), at(minutes / 60));
  expect([0.5, 1, 59, 59.8, 90, 47 * 60, 48 * 60, 100 * 60].map(span)).toEqual([
    "<1 min",
    "1 min",
    "59 min",
    "1 h",
    "1.5 h",
    "47 h",
    "2 days",
    "4.2 days",
  ]);
});

it("shows the way of an issue, and no heading over an empty part", async () => {
  const snapshot = await fixtureSnapshot();
  const show = (issue: Issue) => {
    const { unmount } = render(
      <Pages
        snapshot={{ ...snapshot, issues: { "DEMO-104": issue } }}
        path="/factory/issues/DEMO-104"
      />,
    );
    const steps = screen
      .queryAllByRole("listitem")
      .filter((item) => item.closest(".way"))
      .map((item) => item.textContent);
    const heads = screen
      .queryAllByRole("heading", { level: 2 })
      .map((head) => head.textContent);
    const page = document.querySelector(".record-page")!.textContent!;
    unmount();
    return { steps, heads, page };
  };
  const two = show(issueOf("Shipped", requested(3), merged(7.5)));
  expect(two.steps).toEqual(["Pull request 4.5 h", "Merged 1 Jan"]);
  expect(two.heads).toEqual(["History"]);
  // The snapshot does not say who opened the pull request.
  expect(two.page).not.toMatch(/factory (opened|has)|session|\bturns?\b/i);
  const none = show(issueOf("Shipped"));
  expect([none.steps, none.heads]).toEqual([[], []]);
  expect(none.page).toContain("No events published yet.");
  const open = show({
    ...issueOf("In review", opened, session(1), requested(5)),
    description: "A brief.",
  });
  expect(open.steps).toEqual([
    "Queued 1 h",
    "Running 4 h",
    "In review since 1 Jan",
  ]);
  expect(open.heads).toEqual(["Brief", "History"]);
  expect(open.page).not.toMatch(/\bnow\b/i);
});
