import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { apiFetch, listEntities } from "./api.js";

// The time limit of a read, ended by hand.
let limit;

beforeEach(() => {
  limit = new AbortController();
  vi.spyOn(AbortSignal, "timeout").mockReturnValue(limit.signal);
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const answers = (body, status = 200) =>
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(body, { status })),
  );

/** A service that answers nothing: only the signal of the read ends it. */
const answersNothing = () =>
  vi.stubGlobal(
    "fetch",
    vi.fn(
      (_input, { signal }) =>
        new Promise((_resolve, reject) => {
          signal.addEventListener("abort", () => reject(signal.reason));
        }),
    ),
  );

describe("apiFetch", () => {
  it("returns the answer", async () => {
    answers('{"items":[]}');
    expect(await apiFetch("/entities")).toEqual({ items: [] });
    expect(fetch.mock.calls[0][0]).toBe("/api/grimoire/entities");
  });

  it.each(["", '{"items":[', "<html>Bad gateway</html>"])(
    "does not take %j for an empty answer",
    async (body) => {
      answers(body);
      await expect(apiFetch("/entities")).rejects.toThrow();
    },
  );

  it("says why a read was refused", async () => {
    answers('{"detail":"book text is not public"}', 403);
    await expect(apiFetch("/books")).rejects.toThrow("book text is not public");
    answers("<html>Bad gateway</html>", 502);
    await expect(apiFetch("/books")).rejects.toThrow("request failed (502)");
  });

  it("ends a read that takes too long", async () => {
    answersNothing();
    const read = apiFetch("/books");
    limit.abort(new Error("15 seconds"));
    await expect(read).rejects.toThrow("15 seconds");
    expect(AbortSignal.timeout).toHaveBeenCalledWith(15_000);
  });

  it("ends a search that takes too long, or that nobody waits for", async () => {
    answersNothing();
    const typed = new AbortController();
    const stopped = listEntities({ q: "mira", signal: typed.signal });
    typed.abort(new Error("typed on"));
    await expect(stopped).rejects.toThrow("typed on");

    const waiting = new AbortController();
    const slow = listEntities({ q: "mira", signal: waiting.signal });
    limit.abort(new Error("15 seconds"));
    await expect(slow).rejects.toThrow("15 seconds");
  });
});
