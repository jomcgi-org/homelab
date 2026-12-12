# Grimoire isolation and retrieval audit

Reviewed main at `e9241b4dd23b78086727b710edad26fb042f83a2` on 12 December 2026. The findings describe source behavior. Runtime frequency and production impact remain unmeasured.

## Who can read campaign data

The API resolves membership for the requested campaign using the session user ID or email. A missing membership returns 404. Adventure preparation requires the DM role. The API derives the player view from the member's character and checks that character against the campaign. See _get_member_or_404, _require_dm, _viewer_for_member and get_campaign_adventure. [projects/grimoire/api/grimoire/router.py, lines 325–369](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/router.py#L325-L369) [projects/grimoire/api/grimoire/router.py, lines 530–537](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/router.py#L530-L537)

visible_entities_query includes global entities, campaign grants and session-created entities for the DM. The player join keys on both campaign and character. Adventure content has an additional visibility condition. A regression test should give one account different roles in two campaigns and compare the returned entity IDs. [projects/grimoire/api/grimoire/visibility.py, lines 87–159](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/visibility.py#L87-L159)

search_knowledge applies the play audience predicate before the vector limit. knn_embeddings sorts by cosine distance and filters by model when supplied. _resolve_knowledge_hits reads current source rows before returning results. For example, it checks the current note campaign and audience. Preserve both checks when tuning retrieval. [projects/grimoire/api/grimoire/search.py, lines 87–97](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/search.py#L87-L97) [projects/grimoire/api/grimoire/search.py, lines 172–211](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/search.py#L172-L211) [projects/grimoire/api/grimoire/search.py, lines 517–540](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/search.py#L517-L540)

## Browser sessions and public reads

On the friends site, signInExpired recognizes a 401 or an opaque redirect. expiryCheck requires a second signal after two seconds. keepDraft saves the user ID and role with the text. takeDraft passes the saved draft and current viewer to restoreDraft. [projects/grimoire/web/friends/src/lib/session-expiry.js, lines 25–67](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/web/friends/src/lib/session-expiry.js#L25-L67) [projects/grimoire/web/friends/src/lib/session-expiry.js, lines 80–94](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/web/friends/src/lib/session-expiry.js#L80-L94)

On the corpus site, admit exchanges the challenge token at the same origin. The browser remembers admission locally. corpusFetch clears that hint on a 401. The public API checks book rights separately in read_book, get_chunk and chunk_image. [projects/grimoire/web/corpus/src/lib/public/grimoire/admission.js, lines 9–44](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/web/corpus/src/lib/public/grimoire/admission.js#L9-L44) [projects/grimoire/web/corpus/src/lib/public/grimoire/admission.js, lines 56–76](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/web/corpus/src/lib/public/grimoire/admission.js#L56-L76) [projects/grimoire/api/grimoire/router_public.py, lines 40–58](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/router_public.py#L40-L58) [projects/grimoire/api/grimoire/router_public.py, lines 94–108](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/router_public.py#L94-L108) [projects/grimoire/api/grimoire/router_public.py, lines 208–228](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/router_public.py#L208-L228)

## Ranked remediation backlog

### High priority: persistent extraction failures can stop a queue

_select_pending_chunks selects the oldest unmarked rows for a model and prompt version. extract_chunks skips a failed response or invalid result shape before writing its completion marker. Successful groups commit independently. If persistent failures fill the batch limit, later chunks never enter the batch. [projects/grimoire/api/grimoire/extract.py, lines 1777–1803](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/extract.py#L1777-L1803) [projects/grimoire/api/grimoire/extract.py, lines 2037–2043](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/extract.py#L2037-L2043) [projects/grimoire/api/grimoire/extract.py, lines 2090–2117](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/extract.py#L2090-L2117) [projects/grimoire/api/grimoire/extract.py, lines 2139–2162](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/extract.py#L2139-L2162)

Record a next retry time per chunk, model and prompt version. Select eligible chunks and preserve successful markers. Test with a limit of one and two ordered chunks. Make the first return malformed output. Run again before its retry time and assert that the second gets a completion marker.

### Medium priority: an exact corpus name can miss the first page

search_public filters global entities by substring, sorts by name and takes 20. Twenty earlier matching names can displace the requested entity. Lore results have a separate cap ordered by book and sequence. [projects/grimoire/api/grimoire/public.py, lines 594–612](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/public.py#L594-L612)

Rank an exact case-insensitive name first, then prefixes and other substrings. Break ties by name and ID. Seed a global entity named Wolf and 20 names starting with Arctic Wolf. Assert that a query for wolf returns Wolf first and still excludes campaign-only entities.

### Medium priority: older visible events disappear from lexical search

When embeddings are unconfigured, search_knowledge uses _lexical_search_knowledge. That function limits visible events to the newest 500 before matching the projected text. A query whose only match is event 501 returns no event. [projects/grimoire/api/grimoire/search.py, lines 418–447](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/search.py#L418-L447) [projects/grimoire/api/grimoire/search.py, lines 517–527](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/api/grimoire/search.py#L517-L527)

Page through eligible events until the search fills its result limit or exhausts the rows. Keep audience filtering and player-specific projection before text matching. Seed 500 recent nonmatches and one older match. Assert the authorized viewer finds it and a viewer outside its audience receives no hit.

### Low priority: malformed browser drafts survive recovery

takeDraft parses the stored value before removing it. Invalid JSON takes the catch path, leaving the same value for later restores in that tab. [projects/grimoire/web/friends/src/lib/session-expiry.js, lines 84–94](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/grimoire/web/friends/src/lib/session-expiry.js#L84-L94)

Read and remove the entry before parsing. Seed malformed JSON and assert recovery returns null and clears the campaign key. Keep the viewer check for valid drafts.
