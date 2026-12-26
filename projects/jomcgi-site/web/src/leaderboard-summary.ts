// Statements about the frozen snapshot that hold for models with different
// sets of tasks. Each one is calculated, so a new file gives a new line.
import { cellState, money } from "./leaderboard-model";
import type { Leaderboard, Model, Task } from "./leaderboard-model";

type Snapshot = Pick<Leaderboard, "models" | "tasks">;
// The file has the price of each result, and the shared contract omits it.
type Result = NonNullable<Model["tasks"]>[number] & {
  cost_usd?: number | null;
};

const hardIds = (tasks: Task[]) =>
  tasks.filter((t) => t.tier === "hard").map((t) => t.id);

// A task that ended in an error has a row in the file, and it has no result.
const hasResult = (model: Model, id: string) =>
  ["pass", "fail"].includes(cellState(model, id));

/** The number of hard tasks that the model has a result for. */
export const hardResults = (model: Model, tasks: Task[]) =>
  hardIds(tasks).filter((id) => hasResult(model, id)).length;

/** The largest set of hard tasks that more than half of the models have a
 * result for. Of two sets with one size, the one with more models. */
export function sharedHardTasks({ models, tasks }: Snapshot) {
  const hard = hardIds(tasks);
  let best: { ids: string[]; models: Model[] } = { ids: [], models: [] };
  // Each number is one subset: bit i is hard task i. Nine tasks give 511.
  for (let subset = 1; subset < 2 ** hard.length; subset++) {
    const ids = hard.filter((_, i) => subset & (1 << i));
    if (ids.length < best.ids.length) continue;
    const sharing = models.filter((m) => ids.every((id) => hasResult(m, id)));
    if (sharing.length * 2 <= models.length) continue;
    if (ids.length > best.ids.length || sharing.length > best.models.length)
      best = { ids, models: sharing };
  }
  return best;
}

/** The price of the tasks for the model, or null when one has no price. */
function costOf(model: Model, ids: string[]) {
  const results: Result[] = model.tasks ?? [];
  let sum = 0;
  for (const id of ids) {
    const cost = results.find((r) => r.id === id)?.cost_usd;
    if (cost == null) return null;
    sum += cost;
  }
  return sum;
}

/** The line under the head, or null when most models share no hard task. */
export function summaryLine(snapshot: Snapshot): string | null {
  const { ids, models } = sharedHardTasks(snapshot);
  if (!ids.length) return null;
  const tasks = ids.length === 1 ? "hard task" : `${ids.length} hard tasks`;
  const every = ids.length === 1 ? "it" : `all ${ids.length}`;
  const solvers = models.filter((m) =>
    ids.every((id) => cellState(m, id) === "pass"),
  );
  const costs = solvers
    .map((m) => costOf(m, ids))
    .filter((cost) => cost !== null)
    .sort((a, b) => a - b);
  // A range over some of the solvers would look like a range over all.
  const range =
    costs.length && costs.length === solvers.length
      ? [...new Set([costs[0]!, costs.at(-1)!].map(money))].join(" to ")
      : null;
  return (
    `${models.length} of the ${snapshot.models.length} models have a result for the same ${tasks}. ` +
    `${solvers.length || "None"} of these ${models.length} solved ${every}` +
    (range ? `, for a total of ${range} per model.` : ".")
  );
}
