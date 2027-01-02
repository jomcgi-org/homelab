// Invented snapshots of the three ages of the public story, for the tests of
// the console: Work, the issue sheet and the shell (HOME-2711).
//   old    all data ends 14 days before the clock.
//   mixed  the same, and issues of the last days that have two events only.
//   fresh  each issue has its events, and the newest is of the last hours.
import { createHash } from "node:crypto";

/** The clock of the reader. */
export const NOW = "2030-06-20T12:00:00Z";
const HOUR = 3_600_000;
const DAY = 24 * HOUR;
const at = (ms) => new Date(ms).toISOString().replace(".000Z", "Z");

const PROJECTS = [
  ["reading-list", "Return to the reading list"],
  ["quiet-shelf", "A shelf for later"],
];
const THINGS = [
  "Keep the place of a reader in a long chapter",
  "Show the date of the last change on each shelf",
  "Move a book between two shelves",
  "Read the list again after the phone wakes",
  "Say how many pages are left",
  "Let a reader hide the books that are done",
  "Sort a shelf by the day a book came to it, and keep that order after a reload",
  "Give each cover a name for a screen reader",
];

const id = (index) => `demo-session-${index}`;
/** An issue from its opening through its reviews, up to its state. */
function whole(index, state, end) {
  const number = 900_000 + index;
  const start = end - (20 + (index % 5) * 17) * HOUR;
  const step = (part) => at(start + part * (end - start));
  const timeline = [
    { kind: "opened", at: step(0), text: "Issue opened" },
    ...[1, 2, 3].map((turn) => ({
      kind: "session",
      at: step(0.1 + turn * 0.05),
      text: "Session turn",
      sessionId: id(index),
      turn,
    })),
  ];
  const pull = { prNumber: number };
  if (state !== "Working")
    timeline.push(
      {
        kind: "pullRequest",
        at: step(0.4),
        text: "Pull request opened",
        ...pull,
      },
      {
        kind: "review",
        at: step(0.5),
        text: "Changes requested",
        ...pull,
        round: 1,
        outcome: "Changes requested",
        findings:
          "1 blocking finding.\n\n### Blocking\n\n- **high** The place is lost (`reader.ts`): The list opens at its top after a reload.",
      },
    );
  if (state === "In merge queue" || state === "Shipped")
    timeline.push({
      kind: "review",
      at: step(0.8),
      text: "Review approved",
      ...pull,
      round: 2,
      outcome: "Approved",
    });
  if (state === "Shipped")
    timeline.push({
      kind: "merged",
      at: step(1),
      text: "Pull request merged",
      ...pull,
    });
  if (state === "Stopped")
    timeline.push({
      kind: "stopped",
      at: step(1),
      text: "The shelf that it changes is gone.",
    });
  return {
    description: `The reader stops in a chapter and comes back later.\n\n## Outcome\n\nThe list opens where the reader left it. It follows DEMO-${index > 3 ? index - 2 : index + 2}.\n\n- The place stays after a reload.\n- A test reads the place back.`,
    timeline,
    pullRequests:
      state === "Working"
        ? []
        : [{ number, title: `feat(list): ${title(index).toLowerCase()}` }],
  };
}
/** An issue that only its merged pull request made known. */
function short(index, end) {
  const pull = { prNumber: 900_000 + index };
  return {
    description: "",
    timeline: [
      {
        kind: "pullRequest",
        at: at(end - (index % 7) * HOUR - 0.6 * HOUR),
        text: "Pull request opened",
        ...pull,
      },
      { kind: "merged", at: at(end), text: "Pull request merged", ...pull },
    ],
    pullRequests: [
      { number: pull.prNumber, title: `fix(list): ${title(index)}` },
    ],
  };
}
const title = (index) => THINGS[index % THINGS.length];

/** The files of a snapshot by their path under /data/factory, and its keys. */
export function snapshotOf(age, project = "DEMO") {
  const now = Date.parse(NOW);
  const last = age === "old" || age === "mixed" ? now - 14 * DAY : now - HOUR;
  const issues = [];
  const add = (state, end, record) => {
    const index = issues.length + 1;
    const { description, timeline, pullRequests } = record(index, end);
    issues.push({
      version: 1,
      kind: "issue",
      key: `${project}-${index}`,
      goalId: PROJECTS[index % 9 ? 0 : 1][0],
      title: title(index),
      state,
      description,
      timeline,
      pullRequests,
    });
  };
  const full = (state) => (index, end) => whole(index, state, end);
  for (let i = 0; i < 80; i++)
    add("Shipped", last - (90 - i) * 9 * HOUR, full("Shipped"));
  for (const [state, count] of [
    ["Stopped", 6],
    ["Working", 22],
    ["In review", 14],
    ["In merge queue", 4],
  ])
    for (let i = 0; i < count; i++)
      add(state, last - (count - i) * HOUR, full(state));
  if (age !== "fresh") add("In review", last, full("In review"));
  if (age === "mixed")
    for (let i = 0; i < 30; i++)
      add("Shipped", now - (31 - i) * 3 * HOUR, short);
  if (age === "fresh") add("Shipped", last, full("Shipped"));

  const sessions = issues.flatMap(({ key, goalId, title, state, timeline }) => {
    const turns = timeline.filter(({ kind }) => kind === "session");
    if (!turns.length) return [];
    return [
      {
        version: 1,
        kind: "session",
        id: turns[0].sessionId,
        issueKey: key,
        goalId,
        title,
        state,
        turns: turns.map(({ turn, at }) => ({
          number: turn,
          at,
          role: turn === 1 ? "user" : "assistant",
          withheld: false,
          text:
            turn === 1
              ? "Read the brief. Make the change."
              : "The list keeps the place of the reader now, and the test reads it back.",
          toolCalls: [],
        })),
      },
    ];
  });

  const files = new Map();
  const put = (value) => {
    const text = JSON.stringify(value);
    const name = `objects/${createHash("sha256").update(text).digest("hex")}.json`;
    files.set(name, text);
    return name;
  };
  const inWork = (state) => !["Shipped", "Stopped"].includes(state);
  const summary = ({ key, goalId, title, state }) => ({
    issueKey: key,
    goalId,
    title,
    state,
  });
  const time = (issue, kind) =>
    issue.timeline.find((event) => event.kind === kind)?.at;
  const goals = PROJECTS.map(([goalId, title]) => {
    const own = issues.filter((issue) => issue.goalId === goalId);
    return {
      goalId,
      title,
      chapter: ["An invented project."],
      state: "Working",
      shipped: own.filter(({ state }) => state === "Shipped").length,
      total: own.length,
      own,
    };
  });
  const points = (value) => [
    { label: `Week of ${at(last - 7 * DAY).slice(0, 10)}`, value: value + 2 },
    { label: `Week of ${at(last).slice(0, 10)}`, value },
  ];
  const story = {
    version: 1,
    kind: "story",
    headline: "A reading list that keeps your place",
    notice:
      age === "fresh"
        ? ""
        : `The data of the ${age === "old" ? "story" : "review charts"} ends on 6 June 2030.`,
    narrative: ["An invented story."],
    stats: {
      active: {
        label: "In progress",
        value: issues.filter(({ state }) => inWork(state)).length,
        unit: "issues",
      },
    },
    goals: goals.map(({ own: _, ...goal }) => goal),
    workInProgress: issues
      .filter(({ state }) => inWork(state))
      .slice(-12)
      .map(summary),
    recentlyShipped: issues
      .filter(({ state }) => state === "Shipped")
      .slice(-8)
      .map(summary),
    issues: issues.map((issue) => ({
      ...summary(issue),
      ...(time(issue, "opened") ? { openedAt: time(issue, "opened") } : {}),
      ...(time(issue, "merged") ? { mergedAt: time(issue, "merged") } : {}),
      updatedAt: issue.timeline.at(-1).at,
    })),
    charts: {
      shippedPerWeek: points(12),
      issueToMergeHours: points(30),
      reviewRounds: points(2),
      firstPassReviewRate: points(40),
    },
  };
  const paths = (values, name) =>
    Object.fromEntries(values.map((value) => [value[name], put(value)]));
  files.set(
    "manifest.json",
    JSON.stringify({
      version: 1,
      generatedAt: at(now - HOUR / 2),
      story: put(story),
      goals: paths(
        goals.map(({ goalId, title, chapter, state, own }) => ({
          version: 1,
          kind: "goal",
          id: goalId,
          title,
          state,
          chapter,
          issueKeys: own.map(({ key }) => key),
          burnUp: [
            { date: at(last).slice(0, 10), shipped: 1, total: own.length },
          ],
        })),
        "id",
      ),
      issues: paths(issues, "key"),
      sessions: paths(sessions, "id"),
    }),
  );
  return { files, issues };
}
