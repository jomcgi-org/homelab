import { afterEach, describe, it, expect, vi } from "vitest";
import { get } from "svelte/store";
import {
  admit,
  admitted,
  corpusFetch,
  expireAdmission,
  markAdmitted,
} from "./admission.js";

afterEach(() => {
  expireAdmission();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("admit", () => {
  it("POSTs the turnstile token to the same-origin admission route", async () => {
    const fetchImpl = vi.fn().mockResolvedValue({ ok: true, status: 204 });

    const result = await admit("tok-abc", fetchImpl);

    expect(result).toEqual({ ok: true, status: 204 });
    const [url, init] = fetchImpl.mock.calls[0];
    expect(url).toBe("/api/grimoire/admission");
    expect(init.method).toBe("POST");
    expect(JSON.parse(init.body)).toEqual({ token: "tok-abc" });
  });

  it("gives up on a service that does not answer", async () => {
    const limit = new AbortController();
    vi.spyOn(AbortSignal, "timeout").mockReturnValue(limit.signal);
    const fetchImpl = (_url, { signal }) =>
      new Promise((_resolve, reject) => {
        signal.addEventListener("abort", () => reject(signal.reason));
      });

    const waiting = admit("tok-abc", fetchImpl);
    limit.abort(new Error("15 seconds"));

    await expect(waiting).rejects.toThrow("15 seconds");
    expect(AbortSignal.timeout).toHaveBeenCalledWith(15_000);
  });

  it("relays a failed admission as ok:false with the upstream status", async () => {
    const fetchImpl = vi.fn().mockResolvedValue({ ok: false, status: 401 });

    const result = await admit("bad-token", fetchImpl);

    expect(result).toEqual({ ok: false, status: 401 });
  });
});

describe("corpusFetch", () => {
  it("keeps admission on a normal response", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ status: 403 }));
    markAdmitted();

    await corpusFetch("/api/grimoire/books");

    expect(get(admitted)).toBe(true);
  });

  it("drops admission when a corpus read returns 401", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ status: 401 }));
    markAdmitted();

    const res = await corpusFetch("/api/grimoire/books");

    expect(res.status).toBe(401);
    expect(get(admitted)).toBe(false);
  });
});
