import { beforeEach, expect, it, vi } from "vitest";
import { fetchDataFile, withLimit } from "./data-file";

const path = "/data/hikes/v/walks-012345abcdef.json";
const fetch = vi.fn<typeof globalThis.fetch>();
const status = (code: number) => new Response("", { status: code });
/** A request that no server answers. It ends only with its signal. */
const hang = (_path: unknown, init?: RequestInit) =>
  new Promise<Response>((_resolve, reject) => {
    const signal = init!.signal!;
    const end = () => reject(signal.reason);
    if (signal.aborted) end();
    else signal.addEventListener("abort", end);
  });

beforeEach(() => {
  fetch.mockReset();
  vi.stubGlobal("fetch", fetch);
});

it("reads past a stored 404 from an edge server that a deploy had not reached", async () => {
  fetch.mockResolvedValueOnce(status(404)).mockResolvedValueOnce(status(200));
  expect((await fetchDataFile(path)).status).toBe(200);
  expect(fetch.mock.calls.map(([url, init]) => [url, init?.cache])).toEqual([
    [path, undefined],
    [path, "reload"],
  ]);
});

it.each([
  [404, 2],
  [200, 1],
  [503, 1],
])("returns a %i after %i reads", async (code, reads) => {
  fetch.mockImplementation(async () => status(code));
  expect((await fetchDataFile(path)).status).toBe(code);
  expect(fetch).toHaveBeenCalledTimes(reads);
});

it.each([
  ["limit", false],
  ["limit", true],
  ["page", true],
] as const)(
  "ends with its %s, in the first and in the second read",
  async (end, hasPage) => {
    for (const stored of [0, 1]) {
      const by = { limit: new AbortController(), page: new AbortController() };
      const timeout = vi.spyOn(AbortSignal, "timeout");
      timeout.mockReset().mockReturnValue(by.limit.signal);
      fetch.mockReset().mockImplementation(hang);
      if (stored) fetch.mockResolvedValueOnce(status(404));
      const read = fetchDataFile(path, hasPage ? by.page.signal : undefined);
      await vi.waitFor(() => expect(fetch).toHaveBeenCalledTimes(stored + 1));
      by[end].abort(new Error(`the ${end}`));
      await expect(read).rejects.toThrow(`the ${end}`);
      // Both reads share one limit.
      expect(timeout.mock.calls).toEqual([[120_000]]);
    }
  },
);

it("starts no read for a page that has gone", () => {
  const signal = withLimit(1000, AbortSignal.abort(new Error("the page")));
  expect(() => signal.throwIfAborted()).toThrow("the page");
});
