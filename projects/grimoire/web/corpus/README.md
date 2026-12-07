# Grimoire corpus views

The library, reader, world, entity and adventure views of the live gated
corpus. They are the SvelteKit routes of the hub at tag `hub-final`, which ran
with `ssr = false`. Here Vite builds them as one client-side Svelte bundle,
with no Node process. The corpus FastAPI app (`grimoire/corpus_web.py` in the
API package) serves the bundle and the `/api/grimoire` routes from one origin.
`projects/grimoire/ARCHITECTURE.md` records the migration plan.

```mermaid
flowchart LR
  browser -->|view path| shell[index.html shell]
  shell --> router[src/app router]
  router --> gate{admitted?}
  gate -->|no| turnstile[Turnstile gate]
  turnstile -->|POST /api/grimoire/admission| gate
  gate -->|yes| view[view]
  view -->|GET /api/grimoire/...| api[corpus API]
  api -->|401| gate
```

## Paths

The paths are those of the plan's "Page ownership" table, at the root of the
corpus host.

| Path                                                   | View                                                                            |
| ------------------------------------------------------ | ------------------------------------------------------------------------------- |
| `/library`                                             | Library                                                                         |
| `/book/[book]`, with `?from=<cursor>` and `#c-<chunk>` | Reader                                                                          |
| `/book/[book]/c/[chunk]`                               | Chunk permalink: replaces the location with the reader at that chunk            |
| `/world`                                               | World: search, graph and codex                                                  |
| `/entity/[id]`                                         | Entity detail                                                                   |
| `/adventure/[id]`                                      | Adventure detail                                                                |
| `/entities`, `/explore`                                | Replaced with `/world`; Explore's `focus`, `scope` and `lens` carry over        |
| `/`                                                    | Replaced with `/library`. The landing page is a static page of the public site. |

## Layout

| Path                      | Holds                                                                              |
| ------------------------- | ---------------------------------------------------------------------------------- |
| `src/lib/`, `src/routes/` | The hub sources, at the paths they had in the hub frontend                         |
| `src/app/`                | The router, the stand-ins for the SvelteKit modules, the fixtures and the DOM test |
| `design-system/`          | The token contract the hub's root layout imports                                   |
| `public/`                 | Files copied to the bundle root                                                    |

`vite.config.js` points `$lib`, `$app/state`, `$app/stores`,
`$app/navigation` and `@sveltejs/kit` at local modules, so the copied sources
keep their imports.

## Admission

Every view sits behind the Turnstile gate, because the corpus service refuses
every `/api/grimoire` read without the admission cookie. The cookie is
httpOnly. `src/lib/public/grimoire/admission.js` keeps a mark in
`localStorage` after a challenge passes, so a return visit mounts the views
without a new challenge. A 401 from any corpus read clears the mark and the
gate renders again.

The corpus service writes the public Turnstile site key (`TURNSTILE_SITE_KEY`)
into the `turnstile-site-key` meta element of the shell.

## Images

Image elements use `/api/grimoire/chunks/{chunk_id}/image`. The bundle holds
no hub `/img/` URL and no imgproxy signer; a test of the built bundle checks
this.

## Commands

```sh
pnpm test     # vitest: the ported unit tests and the DOM test
pnpm build    # production bundle in dist/
```

Dependencies are exact pins already in the workspace lockfile. A new
dependency needs a sentence of justification in its PR.
