import type { Task } from "./api";
import { costRange, isOpen } from "./format";

export interface Limits {
  /** null: no limit. */
  minutes: number | null;
  pence: number | null;
}

export interface Plan {
  picks: Task[];
  /** The sums of the picks that have an estimate. */
  minutes: number;
  pence: number;
  /** Picks without an estimate. The sums do not have them. */
  unestimatedEffortCount: number;
  unestimatedCostCount: number;
  /** Ready tasks that have no estimate for a limit that applies. */
  unknown: Task[];
  /** false: the list was too long to prove that no better plan exists. */
  exact: boolean;
}

/** A task that Joe and Anna can start now, without a tradesperson. */
export const isReady = (task: Task) =>
  isOpen(task) &&
  !task.blocked &&
  task.status !== "waiting" &&
  task.executionMode !== "contractor";

interface Item {
  task: Task;
  /** 0 when the limit does not apply. */
  minutes: number;
  pence: number;
  value: number;
}

/** A set of picked items, as a list that shares its tail with other sets. */
interface Pick {
  minutes: number;
  pence: number;
  value: number;
  item: Item | null;
  rest: Pick | null;
}

/**
 * Picks the tasks with the highest sum of priority scores that fit in both
 * limits, in whole minutes and pence. It counts the highest cost of each
 * estimate.
 */
export function planWork(tasks: Task[], limits: Limits, maxSets = 5_000): Plan {
  const ready = tasks.filter(isReady);
  const known = (task: Task) =>
    (limits.minutes === null || task.effortMinutes !== null) &&
    (limits.pence === null || costRange(task) !== null);
  const room = { minutes: limits.minutes ?? 0, pence: limits.pence ?? 0 };
  const items = ready
    .filter(known)
    .map((task) => ({
      task,
      minutes: limits.minutes === null ? 0 : (task.effortMinutes ?? 0),
      pence: limits.pence === null ? 0 : (costRange(task)?.[1] ?? 0),
      value: Math.max(1, task.priorityScore),
    }))
    .filter((i) => i.minutes <= room.minutes && i.pence <= room.pence);

  const { best, exact } = bestSet(items, room, maxSets);
  const chosen = new Set<Task>();
  for (let set: Pick | null = best; set?.item; set = set.rest)
    chosen.add(set.item.task);
  const picks = ready
    .filter((task) => chosen.has(task))
    .sort((a, b) => b.priorityScore - a.priorityScore);
  return {
    picks,
    minutes: picks.reduce((sum, p) => sum + (p.effortMinutes ?? 0), 0),
    pence: picks.reduce((sum, p) => sum + (costRange(p)?.[1] ?? 0), 0),
    unestimatedEffortCount: picks.filter((p) => p.effortMinutes === null)
      .length,
    unestimatedCostCount: picks.filter((p) => costRange(p) === null).length,
    unknown: ready.filter((task) => !known(task)),
    exact,
  };
}

type Room = { minutes: number; pence: number };

const add = (set: Pick, item: Item): Pick => ({
  minutes: set.minutes + item.minutes,
  pence: set.pence + item.pence,
  value: set.value + item.value,
  item,
  rest: set,
});

/**
 * Goes through the items and keeps each set that can still win. A set drops out
 * when another one has as much value for no more time and money, or when even
 * the most that it can reach is no better than a plan that is already found.
 */
function bestSet(
  items: Item[],
  room: Room,
  maxSets: number,
): { best: Pick; exact: boolean } {
  const price = pricesOf(items, room);
  const gain = (i: Item) =>
    i.value - price.minutes * i.minutes - price.pence * i.pence;
  // The clear cases go first, so few sets are alive until the close ones.
  const order = [...items].sort(
    (a, b) => Math.abs(gain(b)) - Math.abs(gain(a)),
  );
  const byGain = [...items].sort((a, b) => gain(b) - gain(a));
  const fits = (set: Pick, i: Item) =>
    set.minutes + i.minutes <= room.minutes &&
    set.pence + i.pence <= room.pence;

  const none: Pick = { minutes: 0, pence: 0, value: 0, item: null, rest: null };
  let best = byGain.reduce(
    (set, i) => (fits(set, i) ? add(set, i) : set),
    none,
  );
  let left = items.reduce((sum, i) => sum + Math.max(0, gain(i)), 0);
  // At any price, the room that is left and the gains that are left sell for at
  // least the value that a set can still add.
  const reach = (set: Pick) =>
    set.value +
    price.minutes * (room.minutes - set.minutes) +
    price.pence * (room.pence - set.pence) +
    left;

  let exact = true;
  let sets = [none];
  for (const item of order) {
    left -= Math.max(0, gain(item));
    const grown = sets
      .filter((set) => fits(set, item))
      .map((set) => add(set, item));
    for (const set of grown) if (set.value > best.value) best = set;
    // Values are whole numbers, so a better plan is better by 1 or more.
    const target = best.value + 1 - 1e-6;
    sets = undominated(
      [...sets, ...grown].filter((set) => reach(set) >= target),
    );
    if (sets.length > maxSets) {
      exact = false;
      sets = sets.sort((a, b) => reach(b) - reach(a)).slice(0, maxSets);
    }
  }
  return { best, exact };
}

/** The sets that no other set beats or equals in time, money and value. */
function undominated(sets: Pick[]): Pick[] {
  sets.sort(
    (a, b) => a.minutes - b.minutes || a.pence - b.pence || b.value - a.value,
  );
  // The value that the sets so far reach for some money: both lists go up.
  const pence: number[] = [];
  const value: number[] = [];
  return sets.filter((set) => {
    let low = 0;
    let high = pence.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (pence[middle]! <= set.pence) low = middle + 1;
      else high = middle;
    }
    if (low > 0 && value[low - 1]! >= set.value) return false;
    if (low > 0 && pence[low - 1] === set.pence) low--;
    let end = low;
    while (end < value.length && value[end]! <= set.value) end++;
    pence.splice(low, end - low, set.pence);
    value.splice(low, end - low, set.value);
    return true;
  });
}

/**
 * A price for a minute and for a penny, in points of value. Any prices give a
 * correct plan. Prices close to the real trade-off make the search short, so
 * this looks for the ones with the lowest limit on the total value.
 */
function pricesOf(items: Item[], room: Room): Room {
  const total = items.reduce((sum, i) => sum + i.value, 0);
  const share = (n: number, of: number) => (of > 0 ? n / of : 0);
  let time = 0;
  let money = 0;
  let found = { limit: Infinity, time, money };
  for (let round = 1; round <= 300; round++) {
    let limit = time + money;
    let spareTime = 1;
    let spareMoney = 1;
    for (const i of items) {
      const minutes = share(i.minutes, room.minutes);
      const pence = share(i.pence, room.pence);
      const gain = i.value - time * minutes - money * pence;
      if (gain <= 0) continue;
      limit += gain;
      spareTime -= minutes;
      spareMoney -= pence;
    }
    if (limit < found.limit) found = { limit, time, money };
    const step = total / round / (Math.hypot(spareTime, spareMoney) || 1);
    time = Math.max(0, time - step * spareTime);
    money = Math.max(0, money - step * spareMoney);
  }
  return {
    minutes: share(found.time, room.minutes),
    pence: share(found.money, room.pence),
  };
}
