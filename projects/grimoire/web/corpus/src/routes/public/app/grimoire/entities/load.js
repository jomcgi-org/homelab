// The old Entities index merged into World (routes/public/world).
// Permanently redirect there. Entities' search (?q=) and type filter don't map
// onto a URL param World reads (World's search is a live typeahead, not a URL
// state), so this is a plain redirect to the World landing rather than a
// param-mapped one.
//
// The router runs this in the browser before any page mounts.
import { redirect } from "@sveltejs/kit";

export function load() {
  throw redirect(301, "/world");
}
