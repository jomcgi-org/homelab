import {
  act,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MAYBE_SAVED } from "../api/client";
import type { RollRequest, SessionEventView } from "../api/schema";
import { findToast, openApp } from "../test/app";
import { loseAnswer, type Call } from "../test/backend";
import { characters, ids, lobby } from "../test/fixtures";
import { event, sessionRoutes } from "../test/fixtures/session";

/** Hold the first write after the fixture has accepted it. */
function holdWrite() {
  const fetch = globalThis.fetch;
  let release!: () => void;
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  globalThis.fetch = async (input, init) => {
    const response = await fetch(input, init);
    if (init?.method === "POST") await held;
    return response;
  };
  return release;
}

describe("pending keyboard actions", () => {
  it("creates one campaign when Enter repeats before the response arrives", async () => {
    const { user, backend } = openApp({
      "GET /lobby": lobby({ campaigns: [], invitations: [] }),
      "POST /campaigns": {
        id: ids.owned,
        name: "One table",
        dm_name: null,
        created_at: "2026-11-14T00:00:00Z",
      },
    });
    const release = holdWrite();
    try {
      const name = await screen.findByLabelText("Campaign name");
      await user.type(name, "One table");
      fireEvent.keyDown(name, { key: "Enter" });
      fireEvent.keyDown(name, { key: "Enter" });
      await waitFor(() =>
        expect(backend.callsTo("POST /campaigns").length).toBeGreaterThan(0),
      );
      expect(backend.callsTo("POST /campaigns")).toHaveLength(1);
    } finally {
      await act(async () => {
        release();
      });
    }
  });

  it("rolls once for repeated Enter and allows a later intentional roll", async () => {
    const { user, backend } = openApp(
      {
        "GET /lobby": lobby(),
        "GET /campaigns/{campaign_id}/characters": characters,
        ...sessionRoutes,
        "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls": event({
          kind: "roll",
          body: { formula: "d20", total: 12, rolls: [12], kept: [12] },
        }),
      },
      `/campaigns/${ids.owned}/session`,
    );
    await user.click(await screen.findByRole("button", { name: "Roll dice" }));
    const formula = await screen.findByLabelText("Dice formula");
    const release = holdWrite();
    const operation =
      "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls";
    try {
      fireEvent.keyDown(formula, { key: "Enter" });
      fireEvent.keyDown(formula, { key: "Enter" });
      await waitFor(() =>
        expect(backend.callsTo(operation).length).toBeGreaterThan(0),
      );
      expect(backend.callsTo(operation)).toHaveLength(1);
    } finally {
      await act(async () => {
        release();
      });
    }
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Roll" }).hasAttribute("disabled"),
      ).toBe(false),
    );
    await user.click(screen.getByRole("button", { name: "Roll" }));
    expect(backend.callsTo(operation)).toHaveLength(2);
  });

  const ROLL = "POST /campaigns/{campaign_id}/sessions/{session_id}/rolls";

  /**
   * A d20 click whose answer is lost, over a backend that rolls once for each
   * request id. The feed holds the roll or, like a slow poll, does not yet.
   */
  async function loseRoll({ feedHasRoll }: { feedHasRoll: boolean }) {
    const rolls = new Map<unknown, SessionEventView>();
    const app = openApp(
      {
        "GET /lobby": lobby(),
        "GET /campaigns/{campaign_id}/characters": characters,
        ...sessionRoutes,
        "GET /campaigns/{campaign_id}/sessions/{session_id}/events": (
          call: Call,
        ) =>
          [...rolls.values()].filter(
            (row) =>
              feedHasRoll && row.seq > Number(call.query.get("after") ?? 0),
          ),
        [ROLL]: (call: Call) => {
          const id = (call.body as RollRequest).request_id;
          const known = rolls.get(id);
          if (known) return known;
          const total = rolls.size + 11;
          const rolled = event({
            kind: "roll",
            body: { formula: "1d20", total, rolls: [total], kept: [total] },
          });
          rolls.set(id, rolled);
          return rolls.size === 1 ? loseAnswer() : rolled;
        },
      },
      `/campaigns/${ids.owned}/session`,
    );
    await app.user.click(
      await screen.findByRole("button", { name: "Roll dice" }),
    );
    const d20 = await screen.findByRole("button", { name: "d20" });
    await app.user.click(d20);
    await findToast(MAYBE_SAVED);
    return {
      user: app.user,
      d20,
      requestIds: () =>
        app.backend
          .callsTo(ROLL)
          .map((call) => (call.body as RollRequest).request_id),
    };
  }
  const latestRoll = () => screen.findByRole("status", { name: "Latest roll" });

  it("keeps the dice of a roll whose answer was lost", async () => {
    const { user, d20, requestIds } = await loseRoll({ feedHasRoll: false });
    await user.click(d20);
    expect(within(await latestRoll()).getByText("11")).toBeTruthy();
    const [first, again] = requestIds();
    expect(first).toMatch(/^[0-9a-f-]{36}$/);
    expect(again).toBe(first);

    await user.click(d20);
    expect(await within(await latestRoll()).findByText("12")).toBeTruthy();
    expect(requestIds()).toHaveLength(3);
    expect(requestIds()[2]).not.toBe(first);
  });

  it("keeps the lost roll's request while other dice are rolled", async () => {
    const { user, d20, requestIds } = await loseRoll({ feedHasRoll: false });
    await user.click(screen.getByRole("button", { name: "d6" }));
    expect(await within(await latestRoll()).findByText("12")).toBeTruthy();
    await user.click(d20);
    expect(await within(await latestRoll()).findByText("11")).toBeTruthy();
    const [first, other, again] = requestIds();
    expect(other).not.toBe(first);
    expect(again).toBe(first);
  });

  it("rolls new dice when the feed already showed the lost answer", async () => {
    const { user, d20, requestIds } = await loseRoll({ feedHasRoll: true });
    await screen.findByText("11");
    await user.click(d20);
    expect(within(await latestRoll()).getByText("12")).toBeTruthy();
    const [first, again, fresh] = requestIds();
    expect(again).toBe(first);
    expect(fresh).not.toBe(first);
  });

  it("says that a write without an answer may have been saved, and reads again", async () => {
    const { user, backend } = openApp({
      "GET /lobby": lobby({ campaigns: [], invitations: [] }),
      "POST /campaigns": loseAnswer,
    });
    await user.type(
      await screen.findByLabelText("Campaign name"),
      "Lost table",
    );
    const reads = backend.callsTo("GET /lobby").length;
    await user.keyboard("{Enter}");
    await findToast(
      "The connection failed. This may have been saved, so check before you try again.",
    );
    expect(screen.queryByText(/Nothing was lost/)).toBeNull();
    // Well before the lobby's own read, which comes every 15 seconds.
    await waitFor(
      () => expect(backend.callsTo("GET /lobby").length).toBeGreaterThan(reads),
      { timeout: 5_000 },
    );
  });

  it("allows retry after a refused campaign creation", async () => {
    const { user, backend } = openApp({
      "GET /lobby": lobby({ campaigns: [], invitations: [] }),
      "POST /campaigns": { status: 503, detail: "Creation is unavailable." },
    });
    const name = await screen.findByLabelText("Campaign name");
    await user.type(name, "Retry table");
    const reads = backend.callsTo("GET /lobby").length;
    await user.keyboard("{Enter}");
    await findToast("Creation is unavailable.");
    expect(backend.callsTo("GET /lobby")).toHaveLength(reads);
    await user.click(name);
    await user.keyboard("{Enter}");
    expect(backend.callsTo("POST /campaigns")).toHaveLength(2);
  });
});
