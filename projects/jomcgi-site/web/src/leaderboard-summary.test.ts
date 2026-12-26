import { expect, it } from "vitest";
import { leaderboard } from "./leaderboard-data";
import {
  hardResults,
  sharedHardTasks,
  summaryLine,
} from "./leaderboard-summary";
import type { Leaderboard } from "./leaderboard-model";

it("summarises the committed file", () => {
  expect(summaryLine(leaderboard)).toBe(
    "22 of the 27 models have a result for the same 7 hard tasks. 9 of these 22 solved all 7, for a total of $0.044 to $6.01 per model.",
  );
});

it("names no model", () => {
  const line = summaryLine(leaderboard)!;
  for (const m of leaderboard.models) expect(line).not.toContain(m.name);
});

it("gives another line for other data", () => {
  // One of the shared tasks ends in an error for a model that solved all 7.
  const { ids, models } = sharedHardTasks(leaderboard);
  const dearest = "anthropic/claude-opus-4.8";
  expect(models.map((m) => m.id)).toContain(dearest);
  const changed = {
    ...leaderboard,
    models: leaderboard.models.map((m) =>
      m.id === dearest ? { ...m, errored_tasks: [ids[0]!] } : m,
    ),
  };
  expect(summaryLine(changed)).toBe(
    "21 of the 27 models have a result for the same 7 hard tasks. 8 of these 21 solved all 7, for a total of $0.044 to $5.93 per model.",
  );
});

type Row = [passed: boolean | "error", cost: number | null];
/** One model for each list. Its rows are the hard tasks a, b and c in order. */
const board = (...models: Row[][]): Pick<Leaderboard, "models" | "tasks"> => ({
  tasks: ["a", "b", "c", "easy"].map((id) => ({
    id,
    tier: id === "easy" ? "easy" : "hard",
    real_test: true,
    blurb: "",
    passed: 0,
    n: 0,
  })),
  models: models.map((rows, i) => {
    const tasks = rows.map(([passed, cost_usd], t) => ({
      id: "abc"[t]!,
      passed: passed === true,
      cost_usd,
    }));
    return {
      id: `m${i}`,
      hard_pass: 0,
      hard_n: 0,
      floor_pass: 0,
      floor_n: 0,
      errored_tasks: tasks
        .filter((_, t) => rows[t]![0] === "error")
        .map((t) => t.id),
      tasks: [...tasks, { id: "easy", passed: true, cost_usd: 9 }],
    };
  }),
});

it("needs more than half of the models for a set, and leaves out easy tasks and errors", () => {
  const half = board(
    [
      [true, 1],
      [true, 1],
      [true, 1],
    ],
    [
      [true, 2],
      [true, 2],
      ["error", 2],
    ],
  );
  expect(sharedHardTasks(half).ids).toEqual(["a", "b"]);
  expect(half.models.map((m) => hardResults(m, half.tasks))).toEqual([3, 2]);
  expect(summaryLine(half)).toBe(
    "2 of the 2 models have a result for the same 2 hard tasks. 2 of these 2 solved all 2, for a total of $2.00 to $4.00 per model.",
  );
});

it("takes the set with more models when two sets have one size", () => {
  const { ids, models } = sharedHardTasks(
    board(
      [
        [true, 1],
        ["error", 1],
      ],
      [
        [true, 1],
        [true, 1],
      ],
      [
        ["error", 1],
        [true, 1],
      ],
      [
        ["error", 1],
        [true, 1],
      ],
      [
        [true, 1],
        [true, 1],
      ],
    ),
  );
  expect(ids).toEqual(["b"]);
  expect(models).toHaveLength(4);
});

it("says when no model solved the set, and gives no range that a price is missing from", () => {
  expect(summaryLine(board([[false, 1]], [[false, 1]]))).toBe(
    "2 of the 2 models have a result for the same hard task. None of these 2 solved it.",
  );
  expect(summaryLine(board([[true, 1]], [[true, null]]))).toBe(
    "2 of the 2 models have a result for the same hard task. 2 of these 2 solved it.",
  );
  expect(summaryLine(board([[true, 1]], [[false, 3]]))).toBe(
    "2 of the 2 models have a result for the same hard task. 1 of these 2 solved it, for a total of $1.00 per model.",
  );
});

it("gives no line when most models share no hard task", () => {
  expect(summaryLine(board([["error", 1]], [[true, 1]]))).toBeNull();
  expect(summaryLine({ models: [], tasks: [] })).toBeNull();
});
