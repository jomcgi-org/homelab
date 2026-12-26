// The servers around the memory viewer, with invented answers: the store, the
// list of channels, and the edge. Each server, channel, person and memory here
// is invented.
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

export const GARDEN = "111111111111111111";
export const ROWING = "222222222222222222";
/** A server with no bank, and with no list of open channels. */
export const ALLOTMENTS = "444444444444444444";

/** A server with more open channels than one read of a list can have. */
export const MARKET = "777777777777777777";

/** A server with each kind of a row of Days. */
export const KITCHEN = "666666666666666666";

export const EVENTS = "333333333333333301";
export const BEDS = "333333333333333302";
const TABLE = "333333333333333303";
/** Its only memory is row 201 of the list that a member gets. */
export const POND = "333333333333333304";
const COMMITTEE = "333333333333333399";
const BOATS = "555555555555555501";
const RECIPES = "555555555555555502";

const STALLS = Array.from({ length: 401 }, (_, n) =>
  String(888888888888888000n + BigInt(n)),
);

const PLACES = {
  [MARKET]: {
    name: "Long Lane Market",
    channels: Object.fromEntries(STALLS.map((id, n) => [id, `stall-${n + 1}`])),
    open: STALLS,
  },
  [GARDEN]: {
    name: "Bramble Garden Club",
    channels: {
      [EVENTS]: "events",
      [BEDS]: "garden",
      [TABLE]: "events / Seed swap table",
      [POND]: "pond",
      [COMMITTEE]: "committee",
    },
    open: [EVENTS, BEDS, TABLE, POND],
  },
  [ROWING]: {
    name: "Quiet Harbour Rowing",
    channels: { [BOATS]: "boats" },
    open: [BOATS],
  },
  [KITCHEN]: {
    name: "Hill Road Kitchen",
    channels: { [RECIPES]: "recipes" },
    open: [RECIPES],
  },
};

const day = (back) =>
  new Date(Date.UTC(2026, 11, 24) - back * 86_400_000)
    .toISOString()
    .slice(0, 10);

function memory(n, back, channel, text, more = {}) {
  const document_id = `discord:${channel}:${day(back)}`;
  return {
    id: `7c1e0000-0000-4000-8000-${String(n).padStart(12, "0")}`,
    text,
    fact_type: "world",
    document_id,
    tags: [`channel:${channel}`],
    date: `${day(back)}T18:20:00Z`,
    created_at: `${day(back)}T19:10:00Z`,
    context: "discord channel log",
    state: "active",
    entities: [],
    ...more,
  };
}

const saved = (channel) => ({
  document_id: `discord:${channel}:remembered:666666666666666601`,
  tags: [`channel:${channel}`, "kind:remembered"],
});

const FIRST = [
  [0, EVENTS, "The seed swap is on the first Saturday of March, in the hall."],
  [
    1,
    BEDS,
    "Ann wants the tomatoes at the south wall this year, because the bed at the gate gets no sun after three in the afternoon. The club agreed to move the bean poles to the gate in April.",
    { ...saved(BEDS), entities: ["Ann", "south wall"] },
  ],
  [
    2,
    TABLE,
    "Bosun gave Ravi the list of the seeds that nobody took last year.",
    { fact_type: "experience", entities: ["Ravi"] },
  ],
  [
    5,
    BEDS,
    "Two sorts of tomatoes did well in 2026: the small red one at the wall, and the yellow one in the greenhouse.",
    { fact_type: "observation" },
  ],
  [6, COMMITTEE, "The committee looks for a new treasurer.", {}],
];

const JOBS = ["got new compost", "needs water", "has slugs", "is free"];
const garden = FIRST.map(([back, channel, text, more], n) =>
  memory(n, back, channel, text, more),
);
while (garden.length < 240) {
  const n = garden.length;
  // A member does not get the memory of the committee.
  if (n === 201) {
    garden.push(memory(n, 57, POND, "The pond has a leak at the north side."));
    continue;
  }
  garden.push(
    memory(
      n,
      7 + Math.floor(n / 4),
      n % 3 ? BEDS : EVENTS,
      `Bed ${1 + (n % 40)} ${JOBS[n % JOBS.length]}.`,
      { fact_type: ["world", "experience", "world", "observation"][n % 4] },
    ),
  );
}

// The list of names does not have this name.
for (const n of [3, 220]) garden[n].entities = ["greenhouse"];
garden[220].text = "The greenhouse needs a new door.";

/** About 600 letters: the title of a row has each word of a memory. */
const LONG =
  "The blue boat has a new seat. Mara found the old one in two pieces on Monday, and the club has no spare part for it. She asked the yard for a price, and the yard wants two weeks for a seat of oak. Then Ravi brought a seat from the red boat, which nobody uses before spring. It fits after a small cut on the left side. The screws are of steel, so somebody must look at them each month. The club agreed on three points: the seat stays until April, the red boat gets the new seat of oak, and each crew writes a fault in the book on the same day. Mara keeps the pieces of the old seat in the shed, behind the oars.";

const BANKS = {
  [MARKET]: [
    memory(950, 2, STALLS[0], "The first stall sells bread."),
    memory(951, 3, STALLS[400], "The last stall sells lanterns."),
  ],
  [GARDEN]: garden,
  [ROWING]: [
    memory(900, 3, BOATS, LONG),
    memory(901, 4, BOATS, "Training starts at seven on Tuesday."),
  ],
  [KITCHEN]: [
    memory(800, 1, RECIPES, "The soup needs more lemon."),
    memory(801, 1, RECIPES, "Omar brings the big pot."),
    // The same day from the channel history.
    memory(802, 1, RECIPES, "The oven is slow at the back.", {
      document_id: `discord:${RECIPES}:${day(1)}:history`,
    }),
    memory(803, 2, RECIPES, "The key is under the blue pot.", saved(RECIPES)),
    // The address refuses the id of this document.
    memory(804, 3, RECIPES, "The old menu had six soups.", {
      document_id: `discord:${RECIPES}:menu`,
    }),
  ],
};
const NAMES = [
  {
    canonical_name: "Ann",
    type: "Person",
    mention_count: 41,
    last_seen: "2026-12-23T18:20:00Z",
  },
  { canonical_name: "Ravi", type: "Person", mention_count: 17 },
  {
    canonical_name: "south wall",
    type: "Place",
    mention_count: 9,
    description: "The warm wall behind the shed",
    last_seen: "2026-12-23T18:20:00Z",
  },
].map((name, n) => ({ id: `name-${n}`, ...name }));

function documentsOf(memories) {
  const documents = new Map();
  for (const { document_id: id, tags, created_at } of memories) {
    if (!documents.has(id))
      documents.set(id, {
        ...{ id, tags, created_at, updated_at: created_at },
        memory_unit_count: 0,
      });
    documents.get(id).memory_unit_count += 1;
  }
  return [...documents.values()];
}

/** The answer of the store: the status and the value. */
function answer(path, query, body) {
  if (path === "/places") return [200, { guilds: PLACES }];
  const [, bank, list] =
    /^\/v1\/default\/banks\/discord-(\d+)\/(.+)$/.exec(path) ?? [];
  if (!BANKS[bank]) return [404, { detail: "not found" }];
  const tags = body?.tags ?? query.getAll("tags");
  const shown = BANKS[bank].filter(
    (m) => !tags.length || m.tags.some((tag) => tags.includes(tag)),
  );
  const page = (items) => {
    const offset = Number(query.get("offset"));
    const end = offset + Number(query.get("limit"));
    return [200, { items: items.slice(offset, end), total: items.length }];
  };
  const has = (m, text) => m.text.toLowerCase().includes(text.toLowerCase());
  if (list === "stats") {
    const kinds = Map.groupBy(shown, (m) => m.fact_type);
    return [
      200,
      {
        total_nodes: shown.length,
        total_documents: documentsOf(shown).length,
        total_entities: NAMES.length,
        nodes_by_fact_type: Object.fromEntries(
          [...kinds].map(([kind, all]) => [kind, all.length]),
        ),
        last_memory_write_at: "2026-12-24T19:10:00.123456+00:00",
      },
    ];
  }
  if (list === "memories/list") {
    const type = query.get("type");
    const id = query.get("document_id");
    const name = NAMES.find((n) => n.id === query.get("entity_id"));
    return page(
      shown.filter(
        (m) =>
          (!type || m.fact_type === type) &&
          (!id || m.document_id === id) &&
          (!name || m.entities.includes(name.canonical_name)) &&
          has(m, query.get("q") ?? ""),
      ),
    );
  }
  if (list === "documents") return page(documentsOf(shown));
  if (list === "entities") return page(NAMES);
  if (list === "memories/recall") {
    const words = body.query.toLowerCase().match(/\w{5,}/g) ?? [];
    const found = shown.filter((m) => words.some((word) => has(m, word)));
    return [
      200,
      {
        results: found
          .slice(0, 5)
          .map((m, n) => ({ ...m, score: 0.91 - n / 10 })),
      },
    ];
  }
  return [404, { detail: "not found" }];
}

async function listen(server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return server.address().port;
}

/**
 * Starts the real viewer between an invented store and an invented edge.
 *
 * `faults` changes the answers while a page is open:
 * - `store(path)` returns true for a request that fails, and "hang" for one
 *   that gets no answer.
 * - `signedOut` makes the edge send a request of the script to the sign-in.
 *
 * `questions` is the limit of questions in one minute.
 */
export async function startViewer(program, questions = 6000) {
  const faults = { store: () => false, signedOut: false };
  const servers = [];
  const serve = async (handler) => {
    const server = createServer(handler);
    servers.push(server);
    return listen(server);
  };

  const store = await serve(async (req, res) => {
    const { pathname, searchParams } = new URL(req.url, "http://store");
    const chunks = await Array.fromAsync(req);
    const fault = faults.store(pathname);
    if (fault === "hang") return;
    const [status, value] = fault
      ? [500, {}]
      : answer(
          pathname,
          searchParams,
          chunks.length ? JSON.parse(Buffer.concat(chunks)) : null,
        );
    res.writeHead(status, { "content-type": "application/json" });
    res.end(JSON.stringify(value));
  });

  // A free port for the viewer, which takes no port 0 that a caller can read.
  const probe = createServer();
  const port = await listen(probe);
  await new Promise((done) => probe.close(done));

  const folder = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "key-"));
  writeFileSync(join(folder, "key"), "invented");
  const viewer = spawn(program, {
    env: {
      ADDR: `127.0.0.1:${port}`,
      HINDSIGHT_URL: `http://127.0.0.1:${store}`,
      HINDSIGHT_KEY_FILE: join(folder, "key"),
      HINDSIGHT_SERVERS: `${GARDEN},${ROWING},${MARKET},${KITCHEN},${ALLOTMENTS}=Moss Street Allotments`,
      PLACES_URL: `http://127.0.0.1:${store}/places`,
      RECALL_RPM: String(questions),
    },
    stdio: ["ignore", "ignore", "inherit"],
  });
  const ended = once(viewer, "exit");
  for (let tries = 0; ; tries++) {
    const up = await fetch(`http://127.0.0.1:${port}/healthz`).catch(() => {});
    if (up?.ok) break;
    if (tries > 100 || viewer.exitCode !== null)
      throw new Error("the viewer did not start");
    await sleep(100);
  }

  /** The edge, for a person who is in these groups. */
  const edge = async (groups) => {
    const at = await serve((req, res) => {
      if (faults.signedOut && req.url.includes("/api/")) {
        res.writeHead(302, { location: "https://sign-in.invalid/authorize" });
        return res.end();
      }
      const headers = { ...req.headers, "x-hindsight-groups": groups };
      const to = request({ port, path: req.url, headers }, (from) => {
        res.writeHead(from.statusCode, from.headers);
        from.pipe(res);
      });
      to.on("error", () => res.destroy());
      res.on("close", () => to.destroy());
      to.end();
    });
    return `http://127.0.0.1:${at}`;
  };

  return {
    faults,
    member: await edge(`discord-${GARDEN},discord-${ROWING}`),
    market: await edge(`discord-${MARKET}`),
    kitchen: await edge(`discord-${KITCHEN}`),
    five: await edge(
      [GARDEN, ROWING, MARKET, KITCHEN, ALLOTMENTS]
        .map((id) => `discord-${id}`)
        .join(),
    ),
    admin: await edge("authentik Admins"),
    nobody: await edge("discord-999999999999999999"),
    async close() {
      viewer.kill();
      await ended;
      for (const server of servers) {
        server.closeAllConnections();
        server.close();
      }
      rmSync(folder, { recursive: true });
    },
  };
}
