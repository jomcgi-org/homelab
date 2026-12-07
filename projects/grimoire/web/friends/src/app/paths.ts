/**
 * Every in-app destination. Paths are relative to the router's basename, so
 * moving the app (GRIMOIRE_BASE) changes nothing here.
 */
export const paths = {
  lobby: "/",
  sheets: (characterId?: string | null) =>
    characterId ? `/sheets#character-${characterId}` : "/sheets",
  session: (campaignId: string) => `/campaigns/${campaignId}/session`,
  notes: (campaignId: string) => `/campaigns/${campaignId}/notes`,
  journal: (campaignId: string) => `/campaigns/${campaignId}/journal`,
  grants: (campaignId: string) => `/campaigns/${campaignId}/grants`,
  prep: (campaignId: string) => `/campaigns/${campaignId}/prep`,
  joinAccept: "/join/accept",
  platform: "/platform",
  profile: "/platform/profile",
  feedback: "/feedback",
  roadmap: "/roadmap",
  entity: (campaignId: string, entityId: string) =>
    `/campaigns/${campaignId}/entities/${entityId}`,
  /** The corpus graph; each option is kept in the query string. */
  explore: (
    options: { scope?: string; lens?: string; focus?: string } = {},
  ) => {
    const query = new URLSearchParams(
      Object.entries(options).filter(
        (entry): entry is [string, string] => !!entry[1],
      ),
    ).toString();
    return query ? `/explore?${query}` : "/explore";
  },
  corpusBooks: "/explore/books",
  corpusBook: (bookId: string) =>
    `/explore/books/${encodeURIComponent(bookId)}`,
  corpusAdventure: (adventureId: string) =>
    `/explore/adventures/${encodeURIComponent(adventureId)}`,
  corpusEntity: (entityId: string) =>
    `/explore/entities/${encodeURIComponent(entityId)}`,
  corpusChunk: (chunkId: string) =>
    `/explore/chunks/${encodeURIComponent(chunkId)}`,
};

/** The gateway serves these itself; they are full page navigations. */
export const gateway = {
  signOut: "/oauth2/logout",
  /** The anonymous landing a single-use link opens; served by the backend. */
  joinLanding: "/join",
};

/** The router basename: Vite's base without its trailing slash. */
export const basename = import.meta.env.BASE_URL.replace(/\/$/, "");
