import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { paths } from "../../app/paths";
import { openApp } from "../../test/app";
import { corpusIds } from "../../test/fixtures/corpus";
import { world } from "../../test/world";

const graphNode = (id: string) =>
  document.querySelector(`.corpus-graph-node[data-id="${id}"]`)!;

describe("Explore", () => {
  it("is linked from the lobby", async () => {
    openApp(world, paths.lobby);
    const link = await screen.findByRole("link", { name: "Explore the books" });
    expect(link.getAttribute("href")).toMatch(/\/explore$/);
  });

  it("draws the scope graph and lists its entities as links", async () => {
    const { backend } = openApp(world, paths.explore());
    expect(
      await screen.findByRole("img", { name: "Graph of 3 entities" }),
    ).toBeTruthy();
    const list = within(
      screen.getByRole("list", { name: "Entities in the graph" }),
    );
    expect(
      list.getByRole("link", { name: /The Grey Heron/ }).getAttribute("href"),
    ).toMatch(new RegExp(`/explore/entities/${corpusIds.heron}$`));
    expect(
      screen.getByText(/Showing the 3 best-connected of 12 entities/),
    ).toBeTruthy();
    const [call] = backend.callsTo("GET /corpus/graph");
    expect(call!.query.get("scope")).toBe("everything");
    expect(call!.query.get("lens")).toBe("world");
  });

  it("re-centres on a selected node and keeps it in the address", async () => {
    const { user, backend } = openApp(world, paths.explore({ lens: "rules" }));
    await screen.findByRole("img", { name: "Graph of 3 entities" });
    await user.click(graphNode(corpusIds.heron));
    expect(
      await screen.findByRole("img", {
        name: "Graph of The Grey Heron and 1 connected entities",
      }),
    ).toBeTruthy();
    const [ego] = backend.callsTo("GET /corpus/graph/ego");
    expect(ego!.query.get("id")).toBe(corpusIds.heron);
    expect(ego!.query.get("lens")).toBe("rules");
    expect(
      screen.getByRole("link", { name: "Open entry" }).getAttribute("href"),
    ).toMatch(new RegExp(`/explore/entities/${corpusIds.heron}$`));
    await user.click(screen.getByRole("button", { name: "Show the scope" }));
    expect(
      await screen.findByRole("img", { name: "Graph of 3 entities" }),
    ).toBeTruthy();
  });

  it("asks for a lens with the segmented control", async () => {
    const { user, backend } = openApp(world, paths.explore());
    await screen.findByRole("img", { name: "Graph of 3 entities" });
    await user.click(screen.getByRole("radio", { name: "Quests" }));
    await waitFor(() =>
      expect(
        backend
          .callsTo("GET /corpus/graph")
          .some((call) => call.query.get("lens") === "quests"),
      ).toBe(true),
    );
  });

  it("searches names and text", async () => {
    const { user } = openApp(world, paths.explore());
    await user.type(
      await screen.findByRole("searchbox", { name: "Search the books" }),
      "heron",
    );
    const entities = within(
      await screen.findByRole("list", { name: "Entities" }),
    );
    expect(entities.getByRole("link", { name: /The Grey Heron/ })).toBeTruthy();
    const text = within(screen.getByRole("list", { name: "In the text" }));
    expect(
      text.getByRole("link", { name: /Chapter 1/ }).getAttribute("href"),
    ).toMatch(new RegExp(`/explore/chunks/${corpusIds.chunk}$`));
  });
});

describe("Corpus entity", () => {
  it("shows the book's prose, connections and pages", async () => {
    openApp(world, paths.corpusEntity(corpusIds.heron));
    expect(
      await screen.findByRole("heading", { level: 1, name: "The Grey Heron" }),
    ).toBeTruthy();
    expect(
      await screen.findByText(/An old spirit who guards the sunken tomb/),
    ).toBeTruthy();
    expect(
      (await screen.findByRole("link", { name: /Sunken Tomb/ })).getAttribute(
        "href",
      ),
    ).toMatch(new RegExp(`/explore/entities/${corpusIds.tomb}$`));
    expect(
      (
        await screen.findByRole("link", { name: /Tomb of the Heron/ })
      ).getAttribute("href"),
    ).toMatch(new RegExp(`/explore/chunks/${corpusIds.chunk}$`));
  });
});

describe("Books, adventures and pages", () => {
  it("lists a book's adventures and contents", async () => {
    openApp(world, paths.corpusBook(corpusIds.book));
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "Tomb of the Heron",
      }),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: /Beneath the Reeds/ })
        .getAttribute("href"),
    ).toMatch(new RegExp(`/explore/adventures/${corpusIds.adventure}$`));
    expect(
      screen
        .getByRole("link", { name: "Chapter 1: The Marsh" })
        .getAttribute("href"),
    ).toMatch(new RegExp(`/explore/chunks/${corpusIds.chunk}$`));
  });

  it("groups an adventure's entities by type", async () => {
    openApp(world, paths.corpusAdventure(corpusIds.adventure));
    expect(
      await screen.findByRole("heading", { level: 2, name: "NPC" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("heading", { level: 2, name: "Location" }),
    ).toBeTruthy();
    expect(screen.getByRole("link", { name: "Reedmarsh" })).toBeTruthy();
  });

  it("reads one page with the entities it names", async () => {
    openApp(world, paths.corpusChunk(corpusIds.chunk));
    expect(await screen.findByText("Grey Heron")).toBeTruthy();
    expect(screen.getByText("Page 1 of 2")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Next page" }).getAttribute("href"),
    ).toMatch(new RegExp(`/explore/chunks/${corpusIds.scan}$`));
    expect(
      screen.getByRole("link", { name: /The Grey Heron/ }).getAttribute("href"),
    ).toMatch(new RegExp(`/explore/entities/${corpusIds.heron}$`));
  });

  it("keeps chunk text visible alongside an illustration", async () => {
    openApp(
      {
        ...world,
        "GET /corpus/chunks/{chunk_id}": {
          id: corpusIds.scan,
          book_id: corpusIds.book,
          content: "A **weathered map** of the marsh.",
          section_path: "Map",
          seq: 1,
          chunk_count: 2,
          image_url: "/api/grimoire/corpus/chunks/scan/image",
          prev_id: corpusIds.chunk,
          next_id: null,
          entities: [],
        },
      },
      paths.corpusChunk(corpusIds.scan),
    );
    expect(await screen.findByText("weathered map")).toBeTruthy();
    expect(screen.getByRole("img")).toBeTruthy();
  });

  it("formats incoming entity relationships cleanly", async () => {
    openApp(
      {
        ...world,
        "GET /corpus/entities/{entity_id}/relationships": [
          {
            direction: "in",
            rel_type: "guards",
            entity: {
              id: corpusIds.heron,
              name: "The Grey Heron",
              entity_type: "npc",
            },
          },
        ],
      },
      paths.corpusEntity(corpusIds.tomb),
    );
    expect(await screen.findByText("guards this · NPC")).toBeTruthy();
  });
});
