// A child without a browser, for child.test.mjs. The page names what it does.
import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { STATES } from "./answer.mjs";

const { html } = JSON.parse(await text(process.stdin));
const [, name, more] = /<b>(\w+) ?([^<]*)<\/b>/.exec(html) ?? [];

const write = (data) =>
  new Promise((resolve) => process.stdout.write(data, resolve));
const line = (value) => write(`${JSON.stringify(value)}\n`);
const fault = {
  check: "console",
  state: STATES[0],
  element: "html",
  value: "Words",
  limit: "no error",
  count: 1,
};
const screen = { ...STATES[0], index: 0, of: 1, png: "AAAA" };
const good = { faults: [], screens: [screen] };
const withFault = (changes) =>
  line({ faults: [{ ...fault, ...changes }], screens: [] });
const forever = () => new Promise(() => setInterval(() => {}, 1_000));
/** A process below this one, which holds its streams. */
const below = () =>
  spawn(process.execPath, ["-e", "setInterval(() => {}, 1_000)"], {
    stdio: "inherit",
  });

const ACTIONS = {
  good: () => line(good),
  // An answer has no other field, and a page cannot add one.
  added: () =>
    line({
      faults: [{ ...fault, more: "x" }],
      screens: [{ ...screen, more: "x" }],
      more: "x",
    }),
  value: () => withFault({ value: more }),
  hold: async () => {
    while (!existsSync(more)) await sleep(20);
    await line(good);
  },
  huge: async () => {
    const part = Buffer.alloc(1024 * 1024, "x");
    for (let i = 0; i < 100; i++) await write(part);
    await write("\n");
  },
  states: async () => {
    for (let i = 0; i < 1_000; i++) await line({ state: STATES[0] });
    await line(good);
  },
  json: () => write('{"faults": [}\n'),
  half: () => write(JSON.stringify(good)),
  second: () => write(`${JSON.stringify(good)}\n${JSON.stringify(good)}\n`),
  empty: () => write("null\n"),
  many: () => write(`[${"{},".repeat(1e7)}{}]\n`),
  full: () =>
    line({
      faults: Array(202).fill({
        ...fault,
        element: ",".repeat(500),
        value: "[".repeat(500),
        limit: "{".repeat(500),
      }),
      screens: [],
    }),
  deep: () => write(`${"[".repeat(1e7)}\n`),
  countText: () => withFault({ count: "9".repeat(1e6) }),
  countZero: () => withFault({ count: 0 }),
  countHalf: () => withFault({ count: 1.5 }),
  elementList: () => withFault({ element: [["a"], ["b"]] }),
  valueLong: () => withFault({ value: "x".repeat(501) }),
  checkOther: () => withFault({ check: "toString" }),
  stateOther: () => withFault({ state: { width: 391, theme: "light" } }),
  faultsMany: () => line({ faults: Array(203).fill(fault), screens: [] }),
  faultsObject: () => line({ faults: { length: 1 }, screens: [] }),
  screensMany: () =>
    line({
      faults: [],
      screens: Array.from({ length: 7 }, (_, index) => ({
        ...screen,
        index,
        of: 9,
      })),
    }),
  pngLong: () =>
    line({
      faults: [],
      screens: [{ ...screen, png: "A".repeat(4 * 1024 * 1024 + 1) }],
    }),
  pngList: () => line({ faults: [], screens: [{ ...screen, png: ["A"] }] }),
  silent: () => {},
  code: async () => {
    below();
    await line(good);
    process.exit(1);
  },
  killed: () => process.kill(process.pid, "SIGKILL"),
  endless: async () => {
    below();
    await line({ state: STATES[0] });
    await line({ state: STATES[1] });
    await forever();
  },
  stubborn: async () => {
    process.on("SIGTERM", () => {});
    below();
    await forever();
  },
  memory: async () => {
    const kept = [];
    for (;;) {
      kept.push(Buffer.alloc(20 * 1024 * 1024, 1));
      await sleep(10);
    }
  },
  stderr: async () => {
    const part = Buffer.alloc(1024 * 1024, "Private");
    for (let i = 0; i < 10; i++)
      await new Promise((resolve) => process.stderr.write(part, resolve));
    await line(good);
  },
};

await ACTIONS[name ?? "good"]();
process.exit(0);
