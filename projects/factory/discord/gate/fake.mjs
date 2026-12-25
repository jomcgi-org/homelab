// A child without a browser, for child.test.mjs. The page names what it does.
import { spawn } from "node:child_process";
import { existsSync, renameSync, writeFileSync } from "node:fs";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { STATES } from "./answer.mjs";

const { html, screens, png, pictures } = JSON.parse(await text(process.stdin));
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
const good = { faults: [], screens: [screen], omitted: 0 };
const withFault = (changes) =>
  line({ faults: [{ ...fault, ...changes }], screens: [], omitted: 0 });
const withScreens = (list, omitted = 0) =>
  line({ faults: [], screens: list, omitted });
/** As many pictures of a state as the call asked for. */
const windows = (state, data) =>
  Array.from({ length: screens }, (_, index) => ({
    ...state,
    index,
    of: 99,
    png: data,
  }));
const forever = () => new Promise(() => setInterval(() => {}, 1_000));
/** A process below this one, which holds its streams. */
const below = (options) =>
  spawn(process.execPath, ["-e", "setInterval(() => {}, 1_000)"], {
    stdio: "inherit",
    ...options,
  });

const ACTIONS = {
  good: () => line(good),
  // An answer has no other field, and a page cannot add one.
  added: () =>
    line({
      faults: [{ ...fault, more: "x" }],
      screens: [{ ...screen, more: "x" }],
      omitted: 0,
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
  many: () => write(`[${"{},".repeat(7e6)}{}]\n`),
  full: () =>
    line({
      faults: Array(202).fill({
        ...fault,
        element: ",".repeat(500),
        value: "[".repeat(500),
        limit: "{".repeat(500),
      }),
      screens: [],
      omitted: 0,
    }),
  // The most characters that pass, and each has two bytes in the parent.
  largest: () => {
    const each = Math.min(png, Math.floor(pictures / screens / STATES.length));
    return line({
      faults: Array(202).fill({
        ...fault,
        element: "…".repeat(500),
        value: "…".repeat(500),
        limit: "…".repeat(500),
      }),
      screens: STATES.flatMap((state) => windows(state, "A".repeat(each))),
      omitted: 0,
    });
  },
  deep: () => write(`${"[".repeat(1e7)}\n`),
  countText: () => withFault({ count: "9".repeat(1e6) }),
  countZero: () => withFault({ count: 0 }),
  countHalf: () => withFault({ count: 1.5 }),
  elementList: () => withFault({ element: [["a"], ["b"]] }),
  valueLong: () => withFault({ value: "x".repeat(501) }),
  checkOther: () => withFault({ check: "toString" }),
  stateOther: () => withFault({ state: { width: 391, theme: "light" } }),
  faultsMany: () =>
    line({ faults: Array(203).fill(fault), screens: [], omitted: 0 }),
  faultsObject: () => line({ faults: { length: 1 }, screens: [], omitted: 0 }),
  screensMany: () =>
    withScreens(
      Array.from({ length: 7 }, (_, index) => ({ ...screen, index, of: 9 })),
    ),
  pngLong: () => withScreens([{ ...screen, png: "A".repeat(png + 1) }]),
  pngList: () => withScreens([{ ...screen, png: ["A"] }]),
  // Each picture is under its limit, and all of them are over theirs.
  picturesLong: () =>
    withScreens(
      STATES.flatMap((state) =>
        windows(state, "A".repeat(pictures / 8 + 1)).slice(0, 2),
      ),
    ),
  omitted: () => withScreens([screen], 3),
  omittedText: () => withScreens([screen], "3"),
  omittedMany: () => withScreens([screen], 4 * screens),
  silent: () => {},
  code: async () => {
    below();
    process.exit(1);
  },
  late: async () => {
    await line(good);
    process.exit(1);
  },
  stays: async () => {
    below();
    await line(good);
    await forever();
  },
  // The process leaves the group, and its number is in the file.
  session: async () => {
    const { pid } = below({ detached: true });
    writeFileSync(`${more}.new`, String(pid));
    renameSync(`${more}.new`, more);
    await forever();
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
