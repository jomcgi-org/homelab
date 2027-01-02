import { describe, expect, test } from "vitest";
import { scaleFor, ticksTo } from "../components/ScatterPlot";
import {
  dayName,
  daysUntil,
  duration,
  money,
  nextSaturday,
  parsePounds,
} from "../format";
import { planWork } from "../planner";
import { costOf, effortOf } from "../views/Prioritize";
import { quickFilters } from "../views/Tasks";
import { task } from "./fixtures";

describe("money and time", () => {
  test("pounds", () => {
    expect(money(0)).toBe("£0");
    expect(money(1250)).toBe("£12.50");
    expect(money(123_400)).toBe("£1,234");
    expect(parsePounds(" £1,234.5 ")).toBe(123_450);
    expect(parsePounds("19.99")).toBe(1999);
    expect(parsePounds("")).toBeNull();
    for (const bad of ["ten", "-5", "1.234", "1e3"])
      expect(() => parsePounds(bad)).toThrow("not an amount");
  });
  test("time", () => {
    expect([45, 60, 150].map(duration)).toEqual([
      "45 min",
      "1 h",
      "2 h 30 min",
    ]);
  });
  test("days", () => {
    const friday = new Date("2027-01-01T22:00:00");
    expect(dayName("2027-01-01", friday)).toBe("today");
    expect(dayName("2027-01-02", friday)).toBe("tomorrow");
    expect(dayName("2027-01-05", friday)).toBe("Tuesday");
    expect(dayName("2026-12-20", friday)).toBe("20 Dec 2026");
    expect(daysUntil("2026-12-30", friday)).toBe(-2);
    expect(nextSaturday(friday)).toBe("2027-01-02");
    expect(nextSaturday(new Date("2027-01-02T09:00:00"))).toBe("2027-01-09");
    // The clock change does not move a day.
    expect(daysUntil("2027-03-29", new Date("2027-03-27T23:30:00"))).toBe(2);
  });
});

describe("axis ticks", () => {
  test("start at zero, have even steps and cover the data", () => {
    for (const max of [0.5, 1, 3, 7, 100, 1000, 8400, 12_345]) {
      const ticks = ticksTo(max, 7);
      expect(ticks[0]).toBe(0);
      expect(ticks.at(-1)).toBeGreaterThanOrEqual(max);
      expect(ticks.length).toBeLessThanOrEqual(8);
      const step = ticks[1]!;
      ticks.forEach((t, i) => expect(t).toBeCloseTo(i * step));
    }
  });
});

test("one large job does not set the scale", () => {
  const costs = (...pounds: number[]) =>
    pounds.map((p) => task({ costMaxPence: p * 100 }));
  const scales = [100, 1000];
  expect(scaleFor(costs(10, 20, 30, 40, 9000), "cost", scales)).toBe(100);
  expect(scaleFor(costs(10, 200, 300, 9000, 9000), "cost", scales)).toBeNull();
  expect(scaleFor(costs(10, 200), "cost", scales)).toBe(1000);
});

describe("planner", () => {
  const ready = (
    title: string,
    effortMinutes: number | null,
    pounds: number | null,
    priorityScore: number,
  ) =>
    task({
      title,
      effortMinutes,
      costMaxPence: pounds === null ? null : pounds * 100,
      priorityScore,
    });
  const names = (plan: { picks: { title: string }[] }) =>
    plan.picks.map((p) => p.title);

  test("takes the best sum, not the best first task", () => {
    const tasks = [
      ready("big", 180, 0, 60),
      ready("a", 90, 0, 40),
      ready("b", 90, 0, 35),
    ];
    const plan = planWork(tasks, { minutes: 180, pence: null });
    expect(names(plan)).toEqual(["a", "b"]);
    expect(plan.minutes).toBe(180);
  });
  test("holds both limits, at the highest cost", () => {
    const tasks = [
      { ...ready("range", 30, 60, 90), costMinPence: 10_00 },
      ready("free", 30, 0, 20),
      ready("fits", 30, 50, 30),
    ];
    const plan = planWork(tasks, { minutes: 60, pence: 50_00 });
    expect(names(plan)).toEqual(["fits", "free"]);
    expect(plan.pence).toBe(50_00);
    expect(names(planWork(tasks, { minutes: null, pence: 0 }))).toEqual([
      "free",
    ]);
  });
  test("is never over a limit", () => {
    const tasks = Array.from({ length: 60 }, (_, i) =>
      ready(`t${i}`, (i * 37) % 200, (i * 53) % 400, (i * 17) % 100),
    );
    for (const minutes of [60, 180, 720])
      for (const pence of [0, 50_00, 1000_00]) {
        const plan = planWork(tasks, { minutes, pence });
        expect(plan.minutes).toBeLessThanOrEqual(minutes);
        expect(plan.pence).toBeLessThanOrEqual(pence);
      }
  });
  test("counts whole minutes and pence, with no rounding", () => {
    const minutes = [ready("a", 31, 0, 40), ready("b", 29, 0, 40)];
    const byTime = planWork(minutes, { minutes: 60, pence: null });
    expect(names(byTime)).toEqual(["a", "b"]);
    expect(byTime.minutes).toBe(60);
    expect(names(planWork(minutes, { minutes: 59, pence: null }))).toHaveLength(
      1,
    );
    const pence = [ready("c", 31, 25.01, 40), ready("d", 29, 24.99, 40)];
    const byBoth = planWork(pence, { minutes: 60, pence: 50_00 });
    expect(names(byBoth)).toEqual(["c", "d"]);
    expect(byBoth.pence).toBe(50_00);
    expect(names(planWork(pence, { minutes: 60, pence: 49_99 }))).toHaveLength(
      1,
    );
  });
  // A small generator with a fixed seed, so a failure repeats.
  const dice = (seed: number) => (below: number) => {
    seed = (Math.imul(seed, 1_103_515_245) + 12_345) >>> 0;
    return (seed >>> 8) % below;
  };
  test("finds the same value as a search of every mix", () => {
    const roll = dice(7);
    for (let round = 0; round < 150; round++) {
      const tasks = Array.from({ length: 10 }, (_, i) =>
        ready(`t${i}`, roll(120), roll(20_000) / 100, 1 + roll(100)),
      );
      const limits = {
        minutes: round % 3 === 0 ? null : 30 + roll(300),
        pence: round % 3 === 1 ? null : roll(60_000),
      };
      let best = 0;
      for (let mix = 0; mix < 1 << tasks.length; mix++) {
        const chosen = tasks.filter((_, i) => mix & (1 << i));
        const sum = (of: (t: (typeof tasks)[number]) => number) =>
          chosen.reduce((total, t) => total + of(t), 0);
        if (
          sum((t) => t.effortMinutes!) <= (limits.minutes ?? Infinity) &&
          sum((t) => t.costMaxPence!) <= (limits.pence ?? Infinity)
        )
          best = Math.max(
            best,
            sum((t) => t.priorityScore),
          );
      }
      const plan = planWork(tasks, limits);
      expect(plan.exact).toBe(true);
      expect(plan.picks.reduce((total, t) => total + t.priorityScore, 0)).toBe(
        best,
      );
    }
  });
  test("is exact for a long household list, and says so when it is not", () => {
    const roll = dice(3);
    const mixed = Array.from({ length: 80 }, (_, i) =>
      ready(`t${i}`, 5 + roll(300), roll(40_000) / 100, 20 + roll(80)),
    );
    const alike = Array.from({ length: 80 }, (_, i) =>
      ready(`t${i}`, 50, 7, 40),
    );
    for (const tasks of [mixed, alike])
      for (const minutes of [60, 180, 360, 720])
        for (const pence of [50_00, 200_00, 1000_00])
          expect(planWork(tasks, { minutes, pence }).exact).toBe(true);
    const capped = planWork(mixed, { minutes: 720, pence: 1000_00 }, 1);
    expect(capped.exact).toBe(false);
    expect(capped.picks.length).toBeGreaterThan(0);
    expect(capped.minutes).toBeLessThanOrEqual(720);
    expect(capped.pence).toBeLessThanOrEqual(1000_00);
  });
  test("tells an estimate of zero from no estimate", () => {
    const words = (...tasks: ReturnType<typeof ready>[]) => {
      const plan = planWork(tasks, { minutes: null, pence: null });
      return [effortOf(plan), costOf(plan)];
    };
    const blank = ready("blank", null, null, 10);
    expect(words(blank, blank)).toEqual([
      "no time estimates",
      "no cost estimates",
    ]);
    expect(words(ready("a", 120, 120, 10), blank, blank)).toEqual([
      "2 h (+ 2 unestimated)",
      "up to £120 (+ 2 unquoted)",
    ]);
    expect(words(ready("free", 30, 0, 10))).toEqual(["30 min", "up to £0"]);
  });
  test("leaves out work that cannot start, and names what has no estimate", () => {
    const tasks = [
      { ...ready("blocked", 10, 0, 50), blocked: true },
      { ...ready("waiting", 10, 0, 50), status: "waiting" as const },
      {
        ...ready("contractor", 10, 0, 50),
        executionMode: "contractor" as const,
      },
      { ...ready("done", 10, 0, 50), status: "done" as const },
      ready("no cost", 10, null, 50),
      ready("ok", 10, 0, 50),
    ];
    const plan = planWork(tasks, { minutes: 60, pence: 50_00 });
    expect(names(plan)).toEqual(["ok"]);
    expect(plan.unknown.map((t) => t.title)).toEqual(["no cost"]);
    expect(names(planWork(tasks, { minutes: 60, pence: null }))).toHaveLength(
      2,
    );
    expect(names(planWork(tasks, { minutes: null, pence: null }))).toHaveLength(
      2,
    );
  });
});

test("quick filters need a known value", () => {
  expect(quickFilters.quick.test(task())).toBe(false);
  expect(quickFilters.quick.test(task({ effortMinutes: 60 }))).toBe(true);
  expect(quickFilters.cheap.test(task())).toBe(false);
  expect(quickFilters.cheap.test(task({ costMaxPence: 100_00 }))).toBe(false);
  expect(quickFilters.cheap.test(task({ costMinPence: 99_99 }))).toBe(true);
});
