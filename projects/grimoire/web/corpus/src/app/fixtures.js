// Invented fixtures only. No production IDs, sessions, corpus reads or credentials.
// Ported from the hub's fixture preview, without its chat fixtures.
export const person = {
  id: "fixture-person",
  name: "Mira of the Lantern",
  entity_type: "npc",
  description: "Mira keeps the lantern lit beside the invented harbour.",
  image_chunk_id: "fixture-image",
};
export const place = {
  id: "fixture-place",
  name: "Paper Harbour",
  entity_type: "location",
  description: "A harbour drawn for this fixture.",
};
export const chunk = {
  id: "fixture-chunk",
  chunk_id: "fixture-chunk",
  book_id: "fixture-book",
  seq: 1,
  section_path: "Lantern / Harbour",
  content:
    "THE HARBOUR\nMira keeps a lantern at Paper Harbour.\n- Carry a map.\n- Watch the tide.",
  touched: [],
};
// The read response names an image by its gated chunk route.
export const image = {
  id: "fixture-image",
  seq: 2,
  section_path: "Lantern / Harbour",
  kind: "image",
  content: "A lantern drawn for this fixture.",
  image_url: "/api/grimoire/chunks/fixture-image/image",
  entities: [],
};
export const books = [
  {
    book_id: "fixture-book",
    display_name: "The Lantern Atlas",
    book_kind: "setting",
    chunk_count: 2,
    entity_count: 2,
    image_count: 1,
    cover_chunk_id: "fixture-image",
    copyrighted_content: false,
    latest_chunk_at: "2026-10-18T00:00:00Z",
  },
  {
    book_id: "fixture-locked",
    display_name: "The Closed Ledger",
    book_kind: "rulebook",
    chunk_count: 0,
    entity_count: 0,
    image_count: 0,
    copyrighted_content: true,
  },
];
export const sections = [
  {
    title: "Harbour",
    depth: 0,
    parent_path: null,
    section_path: "Lantern / Harbour",
    section_hierarchy: ["Lantern", "Harbour"],
    raw_section_paths: ["Lantern / Harbour"],
    first_chunk_id: "fixture-chunk",
    first_seq: 1,
    chunk_count: 1,
  },
];
export const adventure = {
  id: "fixture-adventure",
  name: "The Paper Tide",
  book_id: "fixture-book",
  book_display_name: "The Lantern Atlas",
  summary: "An invented expedition to the harbour.",
  level_range: "1-3",
  entity_count: 2,
  entities: [person, place],
};
export const graph = {
  nodes: [person, place],
  edges: [{ from: person.id, to: place.id, rel_type: "located_in" }],
  lens_counts: { world: 1, story: 1, quests: 0, rules: 0 },
};
// The states: "normal", "empty", "error", "missing", "rejected" (the
// challenge fails), "locked" (a copyrighted book) and "expired" (the service
// no longer accepts the admission cookie).
//
// All calls, including the real admission helper's POST, end here.
// Unexpected URLs fail closed instead of reaching a backend.
export function installNetwork(state = "normal", target = globalThis) {
  const requests = [];
  target.fetch = async (input, options = {}) => {
    const url = new URL(
      typeof input === "string" ? input : input.url,
      "http://fixture.local",
    );
    requests.push({ path: url.pathname, method: options.method ?? "GET" });
    const json = (body, status = 200) =>
      new Response(JSON.stringify(body), {
        status,
        headers: { "content-type": "application/json" },
      });
    if (url.pathname === "/api/grimoire/admission")
      return state === "rejected"
        ? json({ detail: "Challenge failed" }, 401)
        : new Response(null, { status: 204 });
    if (!url.pathname.startsWith("/api/grimoire/"))
      throw new Error(`Unexpected fixture request: ${url.pathname}`);
    const path = url.pathname.slice("/api/grimoire".length);
    if (state === "expired") return json({ detail: "Admission required" }, 401);
    if (state === "error") return json({ detail: "Fixture unavailable" }, 503);
    if (state === "missing") return json({ detail: "not found" }, 404);
    if (path === "/books") return json(state === "empty" ? [] : books);
    if (path.endsWith("/sections")) return json(sections);
    if (path.endsWith("/read"))
      return state === "locked"
        ? json({ detail: "book text is not public" }, 403)
        : json({
            items: state === "empty" ? [] : [chunk, image],
            next_cursor: null,
          });
    if (path === "/adventures" || path.endsWith("/adventures"))
      return json(state === "empty" ? [] : [adventure]);
    if (path.startsWith("/adventures/")) return json(adventure);
    if (path === "/entities")
      return json({
        items: state === "empty" ? [] : [person, place],
        total: state === "empty" ? 0 : 2,
        next_cursor: null,
      });
    if (path.endsWith("/relationships"))
      return json([
        { direction: "out", rel_type: "located_in", entity: place },
      ]);
    if (path.endsWith("/mentions"))
      return json([
        {
          book_id: "fixture-book",
          chunk_id: "fixture-chunk",
          section_path: chunk.section_path,
          preview: "An invented source for the lantern.",
        },
      ]);
    if (path.startsWith("/entities/"))
      return json(path.endsWith(place.id) ? place : person);
    if (path === "/explore/ego")
      return json(state === "empty" ? { nodes: [], edges: [] } : graph);
    if (path.startsWith("/chunks/")) return json(chunk);
    throw new Error(`Unexpected fixture request: ${url.pathname}`);
  };
  return requests;
}

// The vendor widget is simulated, while TurnstileGate and its admission helper
// are the production components. Clicking explicitly exercises the boundary.
// The shell's site key is the one the corpus service writes into index.html.
export function installChallenge(target = window) {
  let slot = document.querySelector('meta[name="turnstile-site-key"]');
  if (!slot) {
    slot = document.createElement("meta");
    slot.name = "turnstile-site-key";
    document.head.append(slot);
  }
  slot.content = "fixture-site";
  const button = document.createElement("button");
  button.textContent = "Solve fixture challenge";
  target.turnstile = {
    render(element, options) {
      // Like the vendor's widget, it solves again only after a reset.
      button.onclick = () => {
        button.disabled = true;
        options.callback("fixture-token");
      };
      element.append(button);
      return "fixture-widget";
    },
    reset(id) {
      if (id === "fixture-widget") button.disabled = false;
    },
    remove() {},
  };
}
