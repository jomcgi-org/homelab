// Loads the first page of the continuous reader for one book. At the hub
// this was the route's server load, which also signed image keys into
// imgproxy URLs. Here it runs in the browser against the corpus service,
// whose read response already names each image by its gated chunk route.
import { error } from "@sveltejs/kit";
import { API } from "$lib/public/grimoire/api.js";

export async function load({ params, url, fetch }) {
  const bookId = decodeURIComponent(params.book);
  const cursor = url.searchParams.get("from");
  const qs = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
  const res = await fetch(
    `${API}/books/${encodeURIComponent(bookId)}/read${qs}`,
    { signal: AbortSignal.timeout(15_000) },
  );
  // 403 = a copyrighted book: the Reader is locked, not broken. Return a locked
  // marker so the page renders the "full text isn't public" notice instead of a
  // generic error. The Library already renders these rows non-clickable; this
  // covers direct URLs and entity-mention deep links.
  if (res.status === 403) {
    return { bookId, locked: true, items: [], nextCursor: null };
  }
  if (!res.ok) {
    // 403 is already handled above (locked marker); anything else is a real
    // failure. 404 stays a 404; the rest surface as a 503.
    throw error(res.status === 404 ? 404 : 503, "grimoire unavailable");
  }
  const page = await res.json();
  return {
    bookId,
    locked: false,
    items: page?.items ?? [],
    nextCursor: page?.next_cursor ?? null,
  };
}
