/**
 * The book corpus explorer: books, adventures, entities, the graph and the
 * chunk reader. Every read is of the shared corpus, the same for every
 * signed-in friend, so the data changes only when the books are re-extracted.
 */
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, apiUrl } from "./client";

const STALE_MS = 10 * 60_000;

export const LENSES = [
  { value: "world", label: "World" },
  { value: "story", label: "Story" },
  { value: "quests", label: "Quests" },
  { value: "rules", label: "Rules" },
  { value: "everything", label: "Everything" },
] as const;
export type Lens = (typeof LENSES)[number]["value"];

export const isLens = (value: string | null): value is Lens =>
  LENSES.some((lens) => lens.value === value);

const keys = {
  books: ["corpus", "books"] as const,
  book: (id: string) => ["corpus", "book", id] as const,
  adventures: ["corpus", "adventures"] as const,
  adventure: (id: string) => ["corpus", "adventure", id] as const,
  entities: (q: string) => ["corpus", "entities", q] as const,
  entity: (id: string) => ["corpus", "entity", id] as const,
  mentions: (id: string) => ["corpus", "entity", id, "mentions"] as const,
  relationships: (id: string) =>
    ["corpus", "entity", id, "relationships"] as const,
  graph: (scope: string, lens: string) =>
    ["corpus", "graph", scope, lens] as const,
  ego: (id: string, scope: string, lens: string) =>
    ["corpus", "ego", id, scope, lens] as const,
  search: (q: string) => ["corpus", "search", q] as const,
  chunk: (id: string) => ["corpus", "chunk", id] as const,
};

export const useCorpusBooks = () =>
  useQuery({
    queryKey: keys.books,
    queryFn: () => api("GET /corpus/books"),
    staleTime: STALE_MS,
  });

export const useCorpusBook = (bookId: string) =>
  useQuery({
    queryKey: keys.book(bookId),
    queryFn: () =>
      api("GET /corpus/books/{book_id}", { params: { book_id: bookId } }),
    staleTime: STALE_MS,
  });

export const useCorpusAdventures = () =>
  useQuery({
    queryKey: keys.adventures,
    queryFn: () => api("GET /corpus/adventures"),
    staleTime: STALE_MS,
  });

export const useCorpusAdventure = (adventureId: string | null) =>
  useQuery({
    queryKey: keys.adventure(adventureId ?? ""),
    queryFn: () =>
      api("GET /corpus/adventures/{adventure_id}", {
        params: { adventure_id: adventureId! },
      }),
    enabled: adventureId !== null,
    staleTime: STALE_MS,
  });

/** The best-connected entities, or those whose name contains `q`. */
export const useCorpusEntities = (q: string) =>
  useQuery({
    queryKey: keys.entities(q),
    queryFn: () =>
      api("GET /corpus/entities", {
        query: q ? { q, limit: 50 } : { limit: 50 },
      }),
    placeholderData: keepPreviousData,
    staleTime: STALE_MS,
  });

export const useCorpusEntity = (entityId: string) =>
  useQuery({
    queryKey: keys.entity(entityId),
    queryFn: () =>
      api("GET /corpus/entities/{entity_id}", {
        params: { entity_id: entityId },
      }),
    staleTime: STALE_MS,
  });

export const useEntityMentions = (entityId: string) =>
  useQuery({
    queryKey: keys.mentions(entityId),
    queryFn: () =>
      api("GET /corpus/entities/{entity_id}/mentions", {
        params: { entity_id: entityId },
      }),
    staleTime: STALE_MS,
  });

export const useEntityRelationships = (entityId: string) =>
  useQuery({
    queryKey: keys.relationships(entityId),
    queryFn: () =>
      api("GET /corpus/entities/{entity_id}/relationships", {
        params: { entity_id: entityId },
      }),
    staleTime: STALE_MS,
  });

/** The best-connected entities of a scope and lens, with their edges. */
export const useScopeGraph = (scope: string, lens: Lens, enabled = true) =>
  useQuery({
    queryKey: keys.graph(scope, lens),
    queryFn: () => api("GET /corpus/graph", { query: { scope, lens } }),
    placeholderData: keepPreviousData,
    enabled,
    staleTime: STALE_MS,
  });

/** An entity and its neighbours in a scope and lens. */
export const useEgoGraph = (
  entityId: string | null,
  scope: string,
  lens: Lens,
) =>
  useQuery({
    queryKey: keys.ego(entityId ?? "", scope, lens),
    queryFn: () =>
      api("GET /corpus/graph/ego", {
        query: { id: entityId!, scope, lens },
      }),
    placeholderData: keepPreviousData,
    enabled: entityId !== null,
    staleTime: STALE_MS,
  });

export const useCorpusSearch = (q: string) =>
  useQuery({
    queryKey: keys.search(q),
    queryFn: () => api("GET /corpus/search", { query: { q } }),
    enabled: q.length > 0,
    placeholderData: keepPreviousData,
    staleTime: STALE_MS,
  });

export const useCorpusChunk = (chunkId: string) =>
  useQuery({
    queryKey: keys.chunk(chunkId),
    queryFn: () =>
      api("GET /corpus/chunks/{chunk_id}", { params: { chunk_id: chunkId } }),
    staleTime: STALE_MS,
  });

/** The URL of a chunk's scan, for `<img src>`. */
export const chunkImageUrl = (chunkId: string) =>
  apiUrl("GET /corpus/chunks/{chunk_id}/image", {
    params: { chunk_id: chunkId },
  });

/** "npc" -> "NPC", "magic_item" -> "Magic item". */
export function typeLabel(entityType: string): string {
  if (entityType === "npc") return "NPC";
  const words = entityType.replaceAll("_", " ");
  return words.charAt(0).toUpperCase() + words.slice(1);
}
