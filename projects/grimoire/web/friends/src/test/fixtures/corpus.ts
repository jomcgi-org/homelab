/** An invented corpus and the explorer routes that serve it. */
import type {
  CorpusAdventureDetail,
  CorpusBook,
  CorpusChunk,
  CorpusEntity,
  CorpusGraph,
} from "../../api/schema";
import type { Routes } from "../backend";

export const corpusIds = {
  book: "tomb-of-the-heron",
  adventure: "a1111111-1111-4111-8111-111111111111",
  heron: "e1111111-1111-4111-8111-111111111111",
  tomb: "e2222222-2222-4222-8222-222222222222",
  marsh: "e3333333-3333-4333-8333-333333333333",
  chunk: "c1111111-1111-4111-8111-111111111111",
  scan: "c2222222-2222-4222-8222-222222222222",
};

export const corpusBooks: CorpusBook[] = [
  {
    book_id: corpusIds.book,
    display_name: "Tomb of the Heron",
    chunk_count: 2,
    image_count: 1,
    entity_count: 3,
    cover_chunk_id: corpusIds.scan,
  },
];

const nodes = [
  { id: corpusIds.heron, name: "The Grey Heron", entity_type: "npc" },
  { id: corpusIds.tomb, name: "Sunken Tomb", entity_type: "location" },
  { id: corpusIds.marsh, name: "Reedmarsh", entity_type: "location" },
];

export const corpusGraph: CorpusGraph = {
  nodes: nodes.map((node) => ({ ...node, category: "lore" })),
  edges: [
    { from: corpusIds.heron, to: corpusIds.tomb, rel_type: "guards" },
    { from: corpusIds.tomb, to: corpusIds.marsh, rel_type: "located_in" },
  ],
  total: 12,
};

export const corpusEntity: CorpusEntity = {
  id: corpusIds.heron,
  name: "The Grey Heron",
  entity_type: "npc",
  source_type: "extracted",
  source_book: corpusIds.book,
  image_chunk_id: null,
  details: {
    race: "Heron-folk",
    description: "An old spirit who guards the sunken tomb in the marsh.",
    disposition: null,
  },
};

export const corpusAdventure: CorpusAdventureDetail = {
  id: corpusIds.adventure,
  book_id: corpusIds.book,
  book_display_name: "Tomb of the Heron",
  name: "Beneath the Reeds",
  seq: 0,
  summary: "The party wades into the marsh to find a lost tomb.",
  level_range: "1-3",
  entity_count: 3,
  entities: nodes.map((node) => ({ ...node, category: "lore" })),
};

export const corpusChunk: CorpusChunk = {
  id: corpusIds.chunk,
  book_id: corpusIds.book,
  content: "The **Grey Heron** stands in the reeds and watches the tomb.",
  section_path: "Chapter 1: The Marsh",
  seq: 0,
  chunk_count: 2,
  image_url: null,
  prev_id: null,
  next_id: corpusIds.scan,
  entities: [
    {
      id: corpusIds.heron,
      name: "The Grey Heron",
      entity_type: "npc",
      mention_text: "The Grey Heron stands in the reeds",
    },
  ],
};

export const corpusRoutes: Routes = {
  "GET /corpus/books": corpusBooks,
  "GET /corpus/books/{book_id}": {
    book: corpusBooks[0]!,
    sections: [
      {
        section_path: "Chapter 1: The Marsh",
        title: "Chapter 1: The Marsh",
        depth: 0,
        parent_path: null,
        chunk_count: 2,
        first_chunk_id: corpusIds.chunk,
      },
    ],
    adventures: [corpusAdventure],
  },
  "GET /corpus/adventures": [corpusAdventure],
  "GET /corpus/adventures/{adventure_id}": corpusAdventure,
  "GET /corpus/graph": corpusGraph,
  "GET /corpus/graph/ego": (call) => ({
    ...corpusGraph,
    nodes: corpusGraph.nodes.filter(
      (node) => node.id !== corpusIds.marsh || call.query.get("id") === node.id,
    ),
    edges: corpusGraph.edges.slice(0, 1),
    total: 2,
  }),
  "GET /corpus/entities/{entity_id}": corpusEntity,
  "GET /corpus/entities/{entity_id}/relationships": [
    {
      direction: "out",
      rel_type: "guards",
      entity: nodes[1]!,
    },
  ],
  "GET /corpus/entities/{entity_id}/mentions": [
    {
      chunk_id: corpusIds.chunk,
      book_id: corpusIds.book,
      section_path: "Chapter 1: The Marsh",
      mention_text: "The Grey Heron stands in the reeds",
      preview: "The Grey Heron stands in the reeds and watches the tomb.",
    },
  ],
  "GET /corpus/search": {
    entities: [nodes[0]!],
    lore: [
      {
        chunk_id: corpusIds.chunk,
        book_id: corpusIds.book,
        display_name: "Tomb of the Heron",
        section_path: "Chapter 1: The Marsh",
        preview: "The Grey Heron stands in the reeds and watches the tomb.",
      },
    ],
  },
  "GET /corpus/chunks/{chunk_id}": corpusChunk,
};
